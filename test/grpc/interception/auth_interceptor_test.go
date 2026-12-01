package test

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"user_service/config"
	"user_service/domain"
	user_service_grpc "user_service/grpc/middleware"
	"user_service/infrastructure/reporedis/custerr"
	"user_service/infrastructure/tokens"
	"uuid"

	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/mock"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
)

// TokenUtilMock — mock для tokens.TokenUtil, используется в тестах CheckAuth
type TokenUtilMock struct {
	tokenData *tokens.AccessToken
	err       error
}

func (m *TokenUtilMock) ValidAccessToken(token string) (*tokens.AccessToken, error) {
	return m.tokenData, m.err
}

// signAccessToken подписывает access token тем же секретом, что использует TokenUtil,
// чтобы получить токены с нестандартными claims (дата в будущем, отсутствие обязательных полей).
func signAccessToken(t *testing.T, secret []byte, claims *tokens.AccessToken) string {
	t.Helper()
	signed, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString(secret)
	if err != nil {
		t.Fatalf("fail не удалось подписать access token: %v", err)
	}
	return signed
}

// ============================================================================
// SPEC SetOperationContext
// Что это и что делает? — interceptor AuthInterceptor.SetOperationContext из auth_interceptor.go,
// который извлекает из gRPC metadata входящего контекста три поля:
// x-real-ip (Ip), x-user-agent (Agent), x-device-id (DeviceId).
// Извлекает traceId из контекста (ключ domain.TraceKey, fallback = "").
// Создаёт OperationContext с извлечёнными полями и записывает его в новый контекст
// под ключом domain.OperCtxKey.
// Если metadata отсутствуют или любое из трёх полей пустое — возвращает ErrDontHaveMetadata.
// После заполнения OperationContext вызывает handler(newCtx, req) с новым контекстом.
//
// Tests:
//
//	operation_context_from_metadata              — все три поля metadata присутствуют (x-real-ip, x-user-agent, x-device-id);
//	                                                OperationContext создан с корректными значениями, handler вызван с новым контекстом
//	operation_context_missing_ip                 — x-real-ip отсутствует в metadata; возвращается ErrDontHaveMetadata, handler не вызван
//	operation_context_missing_agent              — x-user-agent отсутствует в metadata; возвращается ErrDontHaveMetadata, handler не вызан
//	operation_context_missing_device_id          — x-device-id отсутствует в metadata; возвращается ErrDontHaveMetadata, handler не вызан
//	operation_context_no_metadata                — контекст без metadata; возвращается ErrDontHaveMetadata
//	operation_context_trace_id_from_context      — traceId извлечён из контекста и сохранён в OperationContext.TraceId
//	operation_context_trace_id_missing           — traceId отсутствует в контексте; OperationContext.TraceId = ""
//	operation_context_stored_in_context          — OperationContext сохранён в новом контексте под ключом domain.OperCtxKey
//	operation_context_handler_receives_new_ctx   — handler вызывается с новым контекстом, содержащим OperationContext
//	operation_context_empty_string_fields        — пустая строка в любом из трёх полей рассматривается как отсутствие и возвращает ErrDontHaveMetadata
func TestSetOperationContext(t *testing.T) {
	auditService := domain.GetMockAuditService()
	interceptor := user_service_grpc.NewAuthInterceptor(auditService, nil, nil)

	// capturedCtx — сюда handler захватывает контекст, переданный ему interceptor'ом
	type handlerCapture struct {
		ctx    context.Context
		req    any
		called bool
	}

	table := []struct {
		name         string
		comm         string
		md           metadata.MD                             // входящие metadata (nil = нет metadata)
		ctxValue     map[string]any                          // значения для контекста (traceId)
		wantErr      bool                                    // ожидается ли ошибка
		wantHandler  bool                                    // ожидается ли вызов handler
		wantIp       string                                  // ожидаемое Ip в OperationContext
		wantAgent    string                                  // ожидаемый Agent в OperationContext
		wantDeviceId string                                  // ожидаемый DeviceId в OperationContext
		wantTraceId  string                                  // ожидаемый TraceId в OperationContext
		ctxCheck     func(t *testing.T, ctx context.Context) // доп. проверки контекста
		handlerCheck func(t *testing.T, ctx context.Context) // проверки handler'а
	}{
		{
			name:         "operation_context_from_metadata",
			comm:         "все три поля metadata присутствуют (x-real-ip, x-user-agent, x-device-id); OperationContext создан с корректными значениями, handler вызван",
			md:           metadata.New(map[string]string{"x-real-ip": "192.168.1.1", "x-user-agent": "Mozilla/5.0", "x-device-id": "device-123"}),
			ctxValue:     map[string]any{domain.TraceKey: "trace-abc-123"},
			wantErr:      false,
			wantHandler:  true,
			wantIp:       "192.168.1.1",
			wantAgent:    "Mozilla/5.0",
			wantDeviceId: "device-123",
			wantTraceId:  "trace-abc-123",
			handlerCheck: func(t *testing.T, ctx context.Context) {
				oc, ok := ctx.Value(domain.OperCtxKey).(*domain.OperationContext)
				if !ok {
					t.Fatalf("fail OperationContext не найден в контексте")
				}
				if oc.Ip != "192.168.1.1" {
					t.Errorf("fail Ip = %q, want %q", oc.Ip, "192.168.1.1")
				}
				if oc.Agent != "Mozilla/5.0" {
					t.Errorf("fail Agent = %q, want %q", oc.Agent, "Mozilla/5.0")
				}
				if oc.DeviceId != "device-123" {
					t.Errorf("fail DeviceId = %q, want %q", oc.DeviceId, "device-123")
				}
				if oc.TraceId != "trace-abc-123" {
					t.Errorf("fail TraceId = %q, want %q", oc.TraceId, "trace-abc-123")
				}
			},
		},
		{
			name:        "operation_context_missing_ip",
			comm:        "x-real-ip отсутствует в metadata; возвращается ErrDontHaveMetadata, handler не вызван",
			md:          metadata.New(map[string]string{"x-user-agent": "Mozilla/5.0", "x-device-id": "device-123"}),
			ctxValue:    map[string]any{domain.TraceKey: "trace-abc-123"},
			wantErr:     true,
			wantHandler: false,
		},
		{
			name:        "operation_context_missing_agent",
			comm:        "x-user-agent отсутствует в metadata; возвращается ErrDontHaveMetadata, handler не вызван",
			md:          metadata.New(map[string]string{"x-real-ip": "192.168.1.1", "x-device-id": "device-123"}),
			ctxValue:    map[string]any{domain.TraceKey: "trace-abc-123"},
			wantErr:     true,
			wantHandler: false,
		},
		{
			name:        "operation_context_missing_device_id",
			comm:        "x-device-id отсутствует в metadata; возвращается ErrDontHaveMetadata, handler не вызван",
			md:          metadata.New(map[string]string{"x-real-ip": "192.168.1.1", "x-user-agent": "Mozilla/5.0"}),
			ctxValue:    map[string]any{domain.TraceKey: "trace-abc-123"},
			wantErr:     true,
			wantHandler: false,
		},
		{
			name:        "operation_context_no_metadata",
			comm:        "контекст без metadata; возвращается ErrDontHaveMetadata",
			md:          nil,
			ctxValue:    map[string]any{domain.TraceKey: "trace-abc-123"},
			wantErr:     true,
			wantHandler: false,
		},
		{
			name:         "operation_context_trace_id_from_context",
			comm:         "traceId извлечён из контекста и сохранён в OperationContext.TraceId",
			md:           metadata.New(map[string]string{"x-real-ip": "10.0.0.1", "x-user-agent": "Chrome/120", "x-device-id": "dev-456"}),
			ctxValue:     map[string]any{domain.TraceKey: "trace-from-context-789"},
			wantErr:      false,
			wantHandler:  true,
			wantIp:       "10.0.0.1",
			wantAgent:    "Chrome/120",
			wantDeviceId: "dev-456",
			wantTraceId:  "trace-from-context-789",
			handlerCheck: func(t *testing.T, ctx context.Context) {
				oc, ok := ctx.Value(domain.OperCtxKey).(*domain.OperationContext)
				if !ok {
					t.Fatalf("fail OperationContext не найден в контексте")
				}
				if oc.TraceId != "trace-from-context-789" {
					t.Errorf("fail TraceId = %q, want %q", oc.TraceId, "trace-from-context-789")
				}
			},
		},
		{
			name:         "operation_context_trace_id_missing",
			comm:         "traceId отсутствует в контексте; OperationContext.TraceId = \"\"",
			md:           metadata.New(map[string]string{"x-real-ip": "10.0.0.1", "x-user-agent": "Chrome/120", "x-device-id": "dev-456"}),
			ctxValue:     map[string]any{},
			wantErr:      false,
			wantHandler:  true,
			wantIp:       "10.0.0.1",
			wantAgent:    "Chrome/120",
			wantDeviceId: "dev-456",
			wantTraceId:  "",
			handlerCheck: func(t *testing.T, ctx context.Context) {
				oc, ok := ctx.Value(domain.OperCtxKey).(*domain.OperationContext)
				if !ok {
					t.Fatalf("fail OperationContext не найден в контексте")
				}
				if oc.TraceId != "" {
					t.Errorf("fail TraceId = %q, want empty string", oc.TraceId)
				}
			},
		},
		{
			name:        "operation_context_stored_in_context",
			comm:        "OperationContext сохранён в новом контексте под ключом domain.OperCtxKey",
			md:          metadata.New(map[string]string{"x-real-ip": "172.16.0.1", "x-user-agent": "Firefox/115", "x-device-id": "dev-789"}),
			ctxValue:    map[string]any{domain.TraceKey: "trace-store-test"},
			wantErr:     false,
			wantHandler: true,
			ctxCheck: func(t *testing.T, ctx context.Context) {
				val := ctx.Value(domain.OperCtxKey)
				if val == nil {
					t.Fatalf("fail ctx.Value(domain.OperCtxKey) вернул nil")
				}
				oc, ok := val.(*domain.OperationContext)
				if !ok {
					t.Fatalf("fail ctx.Value(domain.OperCtxKey) вернул не *OperationContext, got %T", val)
				}
				_ = oc
			},
		},
		{
			name:        "operation_context_handler_receives_new_ctx",
			comm:        "handler вызывается с новым контекстом, содержащим OperationContext",
			md:          metadata.New(map[string]string{"x-real-ip": "10.10.10.10", "x-user-agent": "Safari/17", "x-device-id": "dev-safari"}),
			ctxValue:    map[string]any{domain.TraceKey: "trace-handler-new-ctx"},
			wantErr:     false,
			wantHandler: true,
			handlerCheck: func(t *testing.T, ctx context.Context) {
				if ctx == nil {
					t.Fatalf("fail handler получил nil контекст")
				}
				oc, ok := ctx.Value(domain.OperCtxKey).(*domain.OperationContext)
				if !ok {
					t.Fatalf("fail handler получил контекст без OperationContext")
				}
				if oc == nil {
					t.Fatalf("fail OperationContext в контексте nil")
				}
				if oc.Ip != "10.10.10.10" {
					t.Errorf("fail Ip = %q, want %q", oc.Ip, "10.10.10.10")
				}
				if oc.Agent != "Safari/17" {
					t.Errorf("fail Agent = %q, want %q", oc.Agent, "Safari/17")
				}
				if oc.DeviceId != "dev-safari" {
					t.Errorf("fail DeviceId = %q, want %q", oc.DeviceId, "dev-safari")
				}
			},
		},
		{
			name:        "operation_context_empty_string_fields",
			comm:        "пустая строка в любом из трёх полей рассматривается как отсутствие и возвращает ErrDontHaveMetadata",
			md:          metadata.New(map[string]string{"x-real-ip": "", "x-user-agent": "Mozilla/5.0", "x-device-id": "device-123"}),
			ctxValue:    map[string]any{domain.TraceKey: "trace-empty-test"},
			wantErr:     true,
			wantHandler: false,
		},
	}

	for _, tt := range table {
		t.Run(tt.name, func(t *testing.T) {
			capture := &handlerCapture{}

			// Мок handler — захватывает контекст для проверок
			mockHandler := func(ctx context.Context, req any) (any, error) {
				capture.ctx = ctx
				capture.req = req
				capture.called = true
				return nil, nil
			}

			// Подготовка контекста
			ctx := context.Background()
			if tt.ctxValue != nil {
				for k, v := range tt.ctxValue {
					ctx = context.WithValue(ctx, k, v)
				}
			}

			// Добавляем metadata в контекст
			if tt.md != nil {
				ctx = metadata.NewIncomingContext(ctx, tt.md)
			}

			// Вызов interceptor'а
			_, err := interceptor.SetOperationContext(ctx, nil, &grpc.UnaryServerInfo{}, mockHandler)

			// Проверка наличия/отсутствия ошибки
			if tt.wantErr {
				if err == nil {
					t.Errorf("fail ожидалась ошибка, но её не было")
					return
				}
				return
			}
			if err != nil && !tt.wantErr {
				t.Errorf("fail не ожидалась ошибка, но она была: %v", err)
				return
			}

			// Проверка вызова handler
			if tt.wantHandler && !capture.called {
				t.Errorf("fail handler не был вызван, но ожидался")
				return
			}
			if !tt.wantHandler && capture.called {
				t.Errorf("fail handler был вызван, но не ожидался")
				return
			}

			// Дополнительные проверки контекста
			if tt.ctxCheck != nil && capture.ctx != nil {
				tt.ctxCheck(t, capture.ctx)
			}

			// Проверки handler'а
			if tt.handlerCheck != nil && capture.ctx != nil {
				tt.handlerCheck(t, capture.ctx)
			}
		})
	}
}

// SPEC CheckAuth
// Что это и что делает? — interceptor AuthInterceptor.CheckAuth из auth_interceptor.go,
// который выполняет полную проверку авторизации gRPC запроса:
// 1. Извлекает OperationContext из контекста (ключ domain.OperCtxKey).
// 2. Извлекает metadata из входящего контекста.
// 3. Получает access token из metadata (ключ constants.Access = "access").
// 4. Парсит Bearer токен через domain.GetBearerData.
// 5. Валидирует access token через tokenUtil.ValidAccessToken.
//   - Если токен истёк (ErrExpToken) → возвращает ErrTokenExpiredHandler.
//   - Если токен с датой в будущем (ErrFutureDateToken) → отзывает сессию через
//     sessionStore.DeleteByRefresh, логирует в audit, возвращает ErrTokenReuseDetected.
//   - Если другая ошибка валидации → возвращает ErrTokenInvalidMsg.
//
// 6. Проверяет, что tokenData содержит UserId, FamilyId, Agent, DeviceId (не nil/не пустые).
// 7. Получает сессию через sessionStore.GetSessionByFamilyId.
//   - Если сессия не найдена (ErrNotFound) → возвращает ErrSessionInvalid.
//   - Если другая ошибка store → возвращает ErrInternalServerError.
//   - Если сессия nil → возвращает ErrSessionInvalid.
//     8. Проверяет, что поля oc.Ip, oc.DeviceId, oc.Agent и userId/familyId не пустые.
//     9. Сравнивает сессию с claims токена (session.UserId, session.Agent, session.DeviceId).
//     При несовпадении — отзывает сессию, логирует, возвращает ErrTokenReuseDetected.
//     10. Сравнивает сессию с полями из запроса (session.Agent, session.DeviceId vs oc.Agent, oc.DeviceId).
//     При несовпадении — отзывает сессию, логирует, возвращает ErrSessionContextMismatch.
//     11. Если IP сессии отличается от oc.Ip — обновляет IP через sessionStore.UpdateIpAdress.
//     12. Записывает UserId, Hexid, FamilyId в OperationContext.
//     13. Вызывает handler(ctx, req) с исходным контекстом.
//
// Tests:
//
//	check_auth_missing_operation_context       — нет OperationContext в контексте; возвращается ErrDontHaveMetadata
//	check_auth_missing_metadata                — нет metadata в контексте; возвращается ErrDontHaveMetadata
//	check_auth_missing_access_token            — отсутствует "access" в metadata; возвращается ErrTokenInvalidMsg
//	check_auth_invalid_bearer_format           — access токен не имеет формата "Bearer ..."; возвращается ErrTokenInvalidMsg
//	check_auth_empty_token_after_bearer        — access токен "Bearer " (пустое значение после Bearer); возвращается ErrTokenInvalidMsg
//	check_auth_token_expired                   — токен истёк; возвращается ErrTokenExpiredHandler
//	check_auth_token_future_date               — токен с датой в будущем; отзывается сессия, логируется, возвращается ErrTokenReuseDetected
//	check_auth_token_invalid                   — токен не прошёл валидацию (другая ошибка); возвращается ErrTokenInvalidMsg
//	check_auth_token_missing_claims            — в tokenData отсутствуют UserId/FamilyId/Agent/DeviceId; возвращается ErrTokenInvalidMsg
//	check_auth_session_not_found               — сессия не найдена в store (ErrNotFound); возвращается ErrSessionInvalid
//	check_auth_session_store_error             — ошибка при получении сессии из store; возвращается ErrInternalServerError
//	check_auth_session_nil                     — сессия вернулась nil; возвращается ErrSessionInvalid
//	check_auth_operation_context_empty_fields  — поля oc.Ip/oc.DeviceId/oc.Agent пустые; возвращается ErrTokenInvalidMsg
//	check_auth_session_mismatch_with_token     — сессия не совпадает с claims токена (UserId/Agent/DeviceId); отзывается сессия, логируется, возвращается ErrTokenReuseDetected
//	check_auth_session_mismatch_with_request   — сессия не совпадает с полями запроса (Agent/DeviceId); отзывается сессия, логируется, возвращается ErrSessionContextMismatch
//	check_auth_ip_update_on_change             — IP сессии отличается от oc.Ip; вызывается sessionStore.UpdateIpAdress
//	check_auth_ip_update_error_logged          — ошибка при обновлении IP логируется в audit (но авторизация проходит)
//	check_auth_success                         — все проверки прошли; handler вызван с исходным контекстом
//	check_auth_context_populated               — в OperationContext записаны UserId, Hexid, FamilyId
func TestCheckAuth(t *testing.T) {
	// Реальный TokenUtil с тестовым конфигом — NewAuthInterceptor принимает *tokens.TokenUtil.
	t.Setenv("TK_ACCESS", base64.StdEncoding.EncodeToString([]byte("test-access-secret")))
	t.Setenv("TK_REFRESH", base64.StdEncoding.EncodeToString([]byte("test-refresh-secret")))
	t.Setenv("TK_ACCESS_LIFE_TIME", "15")
	t.Setenv("TK_REFRESH_LIFE_TIME", "10080")

	cm := config.NewConfigManager()
	cm.Init(context.Background(), filepath.Join(t.TempDir(), "config.yaml"))
	tokenUtil := tokens.NewTokenUtil(cm)

	// Секрет берём из конфига, чтобы подписанные вручную токены совпадали с TokenUtil.
	accessSecret := cm.Get().TokenConf.AccessBt

	userID := uuid.MustParse("11111111-1111-1111-1111-111111111111")
	familyID := uuid.MustParse("22222222-2222-2222-2222-222222222222")

	const (
		validIp     = "192.168.1.1"
		validAgent  = "Mozilla/5.0"
		validDevice = "dev-123"
	)

	validAccess, _, err := tokenUtil.GeneratePairToken(userID, familyID, validDevice, validAgent, "")
	if err != nil {
		t.Fatalf("fail не удалось сгенерировать валидный access token: %v", err)
	}

	expiredAccess, err := tokenUtil.GenerateExpiredAccessToken(userID, familyID, validDevice, validAgent)
	if err != nil {
		t.Fatalf("fail не удалось сгенерировать истёкший access token: %v", err)
	}

	futureAccess := signAccessToken(t, accessSecret, &tokens.AccessToken{
		UserId:    userID,
		FamilyId:  familyID,
		DeviceId:  validDevice,
		Agent:     validAgent,
		TokenType: tokens.AccessTokenType,
		Version:   tokens.FirstVersion,
		RegisteredClaims: jwt.RegisteredClaims{
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(2 * time.Hour)),
			IssuedAt:  jwt.NewNumericDate(time.Now().Add(time.Hour)),
			Issuer:    tokens.Issuer,
			Subject:   userID.String(),
			ID:        uuid.New().String(),
		},
	})

	missingClaimsAccess := signAccessToken(t, accessSecret, &tokens.AccessToken{
		TokenType: tokens.AccessTokenType,
		Version:   tokens.FirstVersion,
		RegisteredClaims: jwt.RegisteredClaims{
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
			IssuedAt:  jwt.NewNumericDate(time.Now()),
			Issuer:    tokens.Issuer,
			ID:        uuid.New().String(),
		},
	})

	newOC := func() *domain.OperationContext {
		return &domain.OperationContext{
			Ctx:      context.Background(),
			TraceId:  "trace-check-auth",
			Ip:       validIp,
			Agent:    validAgent,
			DeviceId: validDevice,
		}
	}

	newSession := func() *domain.Session {
		return &domain.Session{
			UserId:   userID,
			Agent:    validAgent,
			DeviceId: validDevice,
			Ip:       validIp,
		}
	}

	bearer := func(token string) metadata.MD {
		return metadata.New(map[string]string{"access": "Bearer " + token})
	}

	type handlerCapture struct {
		ctx    context.Context
		req    any
		called bool
	}

	table := []struct {
		name string
		comm string
		oc   *domain.OperationContext // OperationContext в контексте (nil = нет OC)
		md   metadata.MD              // входящие metadata (nil = нет metadata)
		// sessionStoreMock — настройки возвращаемых значений
		session    *domain.Session // возвращаемая сессия (nil = не задавать)
		sessionErr error           // ошибка GetSessionByFamilyId
		deleteErr  error           // ошибка DeleteByRefresh
		updateErr  error           // ошибка UpdateIpAdress
		// ожидания
		wantDeleteByRefresh bool // ожидается ли вызов DeleteByRefresh
		wantUpdateIp        bool // ожидается ли вызов UpdateIpAdress
		wantUpdateIpValue   string
		wantAudit           bool // ожидается ли запись в audit
		wantErr             bool
		wantHandler         bool
		errContains         string // подстрока в ошибке, если wantErr
		handlerCheck        func(t *testing.T, ctx context.Context)
	}{
		{
			name:        "check_auth_missing_operation_context",
			comm:        "нет OperationContext в контексте; возвращается ErrDontHaveMetadata",
			oc:          nil,
			md:          bearer(validAccess),
			wantErr:     true,
			wantHandler: false,
			errContains: "metadata don't have access token",
		},
		{
			name:        "check_auth_missing_metadata",
			comm:        "нет metadata в контексте; возвращается ErrDontHaveMetadata",
			oc:          newOC(),
			md:          nil,
			wantErr:     true,
			wantHandler: false,
			errContains: "metadata don't have access token",
		},
		{
			name:        "check_auth_missing_access_token",
			comm:        "отсутствует \"access\" в metadata; возвращается ErrTokenInvalidMsg",
			oc:          newOC(),
			md:          metadata.New(map[string]string{"x-real-ip": validIp}),
			wantErr:     true,
			wantHandler: false,
			errContains: "The token is invalid or malformed",
		},
		{
			name:        "check_auth_invalid_bearer_format",
			comm:        "access токен не имеет формата \"Bearer ...\"; возвращается ErrTokenInvalidMsg",
			oc:          newOC(),
			md:          metadata.New(map[string]string{"access": "not-a-bearer-token", "x-real-ip": validIp}),
			wantErr:     true,
			wantHandler: false,
			errContains: "The token is invalid or malformed",
		},
		{
			name:        "check_auth_empty_token_after_bearer",
			comm:        "access токен \"Bearer \" (пустое значение после Bearer); возвращается ErrTokenInvalidMsg",
			oc:          newOC(),
			md:          metadata.New(map[string]string{"access": "Bearer ", "x-real-ip": validIp}),
			wantErr:     true,
			wantHandler: false,
			errContains: "The token is invalid or malformed",
		},
		{
			name:        "check_auth_token_expired",
			comm:        "токен истёк; возвращается ErrTokenExpiredHandler",
			oc:          newOC(),
			md:          bearer(expiredAccess),
			wantErr:     true,
			wantHandler: false,
			errContains: "The access token has expired",
		},
		{
			name:                "check_auth_token_future_date",
			comm:                "токен с датой в будущем; отзывается сессия, возвращается ErrTokenReuseDetected",
			oc:                  newOC(),
			md:                  bearer(futureAccess),
			wantDeleteByRefresh: true,
			wantErr:             true,
			wantHandler:         false,
			errContains:         "Token reuse detected",
		},
		{
			name:        "check_auth_token_invalid",
			comm:        "токен не прошёл валидацию (другая ошибка); возвращается ErrTokenInvalidMsg",
			oc:          newOC(),
			md:          bearer("garbage-token"),
			wantErr:     true,
			wantHandler: false,
			errContains: "The token is invalid or malformed",
		},
		{
			name:        "check_auth_token_missing_claims",
			comm:        "в tokenData отсутствуют UserId/FamilyId/Agent/DeviceId; возвращается ErrTokenInvalidMsg",
			oc:          newOC(),
			md:          bearer(missingClaimsAccess),
			wantErr:     true,
			wantHandler: false,
			errContains: "The token is invalid or malformed",
		},
		{
			name:        "check_auth_session_not_found",
			comm:        "сессия не найдена в store (ErrNotFound); возвращается ErrSessionInvalid",
			oc:          newOC(),
			md:          bearer(validAccess),
			session:     nil,
			sessionErr:  custerr.ErrNotFound,
			wantErr:     true,
			wantHandler: false,
			errContains: "The session is invalid or has been revoked",
		},
		{
			name:        "check_auth_session_store_error",
			comm:        "ошибка при получении сессии из store; возвращается ErrInternalServerError",
			oc:          newOC(),
			md:          bearer(validAccess),
			session:     nil,
			sessionErr:  custerr.ErrBadData,
			wantErr:     true,
			wantHandler: false,
			errContains: "Authentication service is temporarily unavailable",
		},
		{
			name:        "check_auth_session_nil",
			comm:        "сессия вернулась nil; возвращается ErrSessionInvalid",
			oc:          newOC(),
			md:          bearer(validAccess),
			session:     nil,
			sessionErr:  nil,
			wantErr:     true,
			wantHandler: false,
			errContains: "The session is invalid or has been revoked",
		},
		{
			name: "check_auth_operation_context_empty_fields",
			comm: "поля oc.Ip/oc.DeviceId/oc.Agent пустые; возвращается ErrTokenInvalidMsg",
			oc: &domain.OperationContext{
				Ctx:      context.Background(),
				TraceId:  "trace-check-auth",
				Ip:       "",
				Agent:    validAgent,
				DeviceId: validDevice,
			},
			md:          bearer(validAccess),
			session:     newSession(),
			wantErr:     true,
			wantHandler: false,
			errContains: "The token is invalid or malformed",
		},
		{
			name: "check_auth_session_mismatch_with_token",
			comm: "сессия не совпадает с claims токена (DeviceId); отзывается сессия, возвращается ErrTokenReuseDetected",
			oc:   newOC(),
			md:   bearer(validAccess),
			session: &domain.Session{
				UserId:   userID,
				Agent:    validAgent,
				DeviceId: "other-device",
				Ip:       validIp,
			},
			wantDeleteByRefresh: true,
			wantErr:             true,
			wantHandler:         false,
			errContains:         "Token reuse detected",
		},
		{
			name: "check_auth_session_mismatch_with_request",
			comm: "сессия не совпадает с полями запроса (Agent); отзывается сессия, возвращается ErrSessionContextMismatch",
			oc: &domain.OperationContext{
				Ctx:      context.Background(),
				TraceId:  "trace-check-auth",
				Ip:       validIp,
				Agent:    "OtherAgent/1.0",
				DeviceId: validDevice,
			},
			md:                  bearer(validAccess),
			session:             newSession(),
			wantDeleteByRefresh: true,
			wantErr:             true,
			wantHandler:         false,
			errContains:         "Session context mismatch",
		},
		{
			name: "check_auth_ip_update_on_change",
			comm: "IP сессии отличается от oc.Ip; вызывается sessionStore.UpdateIpAdress",
			oc: &domain.OperationContext{
				Ctx:      context.Background(),
				TraceId:  "trace-check-auth",
				Ip:       "10.0.0.9",
				Agent:    validAgent,
				DeviceId: validDevice,
			},
			md:                bearer(validAccess),
			session:           newSession(),
			wantUpdateIp:      true,
			wantUpdateIpValue: "10.0.0.9",
			wantHandler:       true,
		},
		{
			name: "check_auth_ip_update_error_logged",
			comm: "ошибка при обновлении IP логируется в audit (но авторизация проходит)",
			oc: &domain.OperationContext{
				Ctx:      context.Background(),
				TraceId:  "trace-check-auth",
				Ip:       "10.0.0.9",
				Agent:    validAgent,
				DeviceId: validDevice,
			},
			md:                bearer(validAccess),
			session:           newSession(),
			updateErr:         custerr.ErrBadData,
			wantUpdateIp:      true,
			wantUpdateIpValue: "10.0.0.9",
			wantAudit:         true,
			wantHandler:       true,
		},
		{
			name:        "check_auth_success",
			comm:        "все проверки прошли; handler вызван с исходным контекстом",
			oc:          newOC(),
			md:          bearer(validAccess),
			session:     newSession(),
			wantHandler: true,
		},
		{
			name:        "check_auth_context_populated",
			comm:        "в OperationContext записаны UserId, Hexid, FamilyId",
			oc:          newOC(),
			md:          bearer(validAccess),
			session:     newSession(),
			wantHandler: true,
			handlerCheck: func(t *testing.T, ctx context.Context) {
				oc, ok := ctx.Value(domain.OperCtxKey).(*domain.OperationContext)
				if !ok || oc == nil {
					t.Fatalf("fail OperationContext не найден в контексте")
				}
				if oc.UserId != userID {
					t.Errorf("fail oc.UserId = %v, want %v", oc.UserId, userID)
				}
				if oc.FamilyId != familyID {
					t.Errorf("fail oc.FamilyId = %v, want %v", oc.FamilyId, familyID)
				}
				wantHex := hex.EncodeToString(userID[:])
				if oc.Hexid != wantHex {
					t.Errorf("fail oc.Hexid = %q, want %q", oc.Hexid, wantHex)
				}
			},
		},
	}

	for _, tt := range table {
		t.Run(tt.name, func(t *testing.T) {
			auditService := domain.GetMockAuditService()
			mockAudit := auditService.(*domain.MockAuditService)

			sessMock := domain.NewSessionStoreMock(t)
			sessMock.On("GetSessionByFamilyId", mock.Anything, mock.Anything, mock.Anything).
				Return(tt.session, tt.sessionErr).Maybe()
			sessMock.On("DeleteByRefresh", mock.Anything, mock.Anything, mock.Anything).
				Return(tt.deleteErr).Maybe()
			sessMock.On("UpdateIpAdress", mock.Anything, mock.Anything, mock.Anything, mock.Anything).
				Return(tt.updateErr).Maybe()

			interceptor := user_service_grpc.NewAuthInterceptor(auditService, sessMock, tokenUtil)

			capture := &handlerCapture{}

			mockHandler := func(ctx context.Context, req any) (any, error) {
				capture.ctx = ctx
				capture.req = req
				capture.called = true
				return nil, nil
			}

			ctx := context.Background()
			if tt.oc != nil {
				ctx = context.WithValue(ctx, domain.OperCtxKey, tt.oc)
			}
			if tt.md != nil {
				ctx = metadata.NewIncomingContext(ctx, tt.md)
			}

			_, err := interceptor.CheckAuth(ctx, nil, &grpc.UnaryServerInfo{}, mockHandler)

			if tt.wantErr {
				if err == nil {
					t.Fatalf("fail ожидалась ошибка, но её не было")
				}
				if tt.errContains != "" && !strings.Contains(err.Error(), tt.errContains) {
					t.Errorf("fail ошибка %q не содержит подстроку %q", err.Error(), tt.errContains)
				}
			} else if err != nil {
				t.Fatalf("fail не ожидалась ошибка, но она была: %v", err)
			}

			if tt.wantHandler && !capture.called {
				t.Errorf("fail handler не был вызван, но ожидался")
			}
			if !tt.wantHandler && capture.called {
				t.Errorf("fail handler был вызван, но не ожидался")
			}
			if capture.called && capture.ctx != ctx {
				t.Errorf("fail handler получил не исходный контекст")
			}

			wantDeleteCalls := 0
			if tt.wantDeleteByRefresh {
				wantDeleteCalls = 1
			}
			sessMock.AssertNumberOfCalls(t, "DeleteByRefresh", wantDeleteCalls)

			wantUpdateCalls := 0
			if tt.wantUpdateIp {
				wantUpdateCalls = 1
			}
			sessMock.AssertNumberOfCalls(t, "UpdateIpAdress", wantUpdateCalls)
			if tt.wantUpdateIp && tt.wantUpdateIpValue != "" {
				sessMock.AssertCalled(t, "UpdateIpAdress", mock.Anything, mock.Anything, mock.Anything, tt.wantUpdateIpValue)
			}

			if tt.wantAudit && len(mockAudit.TableResult) == 0 {
				t.Errorf("fail ожидалась запись в audit, но событий нет")
			}

			if tt.handlerCheck != nil && capture.ctx != nil {
				tt.handlerCheck(t, capture.ctx)
			}
		})
	}
}
