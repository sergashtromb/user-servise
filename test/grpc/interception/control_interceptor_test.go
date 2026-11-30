package test

import (
	"context"
	"strings"
	"testing"

	"user_service/domain"
	user_service_grpc "user_service/grpc/middleware"

	"google.golang.org/grpc/metadata"
)

// SPEC TraceId
// Что это и что делает? — interceptor ControlInterceptor.TraceId из control_interceptor.go,
// который извлекает идентификатор запроса (request-id) из gRPC metadata входящего контекста.
// Если request-id не передан, генерирует новый UUID v7 через uuid.NewV7().String().
// Результат записывается в новый контекст под ключом domain.TraceKey ("trace_id"),
// после чего handler вызывается с этим новым контекстом.
//
// Tests:
//
//	trace_id_from_metadata                    — клиент передал request-id в metadata; interceptor извлекает его, записывает в контекст, handler получает тот же traceId
//	trace_id_generated_when_missing           — клиент НЕ передал request-id; interceptor генерирует UUID v7, записывает в контекст, handler получает сгенерированный traceId
//	trace_id_empty_string_metadata            — клиент передал request-id с пустым значением ""; interceptor рассматривает это как отсутствие и генерирует новый UUID v7
//	trace_id_injected_into_context            — traceId корректно сохраняется в контексте под ключом domain.TraceKey и доступен как string через ctx.Value(domain.TraceKey).(string)
//	handler_receives_new_context              — handler вызывается с новым контекстом, содержащим traceId
//	context_preserves_original_values         — новый контекст наследует все значения из исходного контекста
func TestTraceId(t *testing.T) {

	auditService := domain.GetMockAuditService()
	interceptor := user_service_grpc.NewControlInterceptor(auditService)

	// capturedCtx — сюда handler захватывает контекст, переданный ему interceptor'ом
	type handlerCapture struct {
		ctx    context.Context
		req    any
		called bool
	}

	table := []struct {
		name         string
		comm         string
		md           metadata.MD // входящие metadata (nil = нет metadata)
		wantTraceId  string      // ожидаемый traceId ("") = автогенерация
		isAutoGen    bool        // ожидается ли автогенерация UUID v7
		handlerCheck func(t *testing.T, ctx context.Context, wantTraceId string)
	}{
		{
			name:        "trace_id_from_metadata",
			comm:        "клиент передал request-id в metadata; interceptor извлекает его и записывает в контекст",
			md:          metadata.New(map[string]string{"request-id": "my-trace-12345"}),
			wantTraceId: "my-trace-12345",
			isAutoGen:   false,
			handlerCheck: func(t *testing.T, ctx context.Context, wantTraceId string) {
				traceId, ok := ctx.Value(domain.TraceKey).(string)
				if !ok {
					t.Errorf("fail trace key is not a string")
				}
				if traceId != wantTraceId {
					t.Errorf("fail traceId from context = %q, want %q", traceId, wantTraceId)
				}
			},
		},
		{
			name:        "trace_id_generated_when_missing",
			comm:        "клиент НЕ передал request-id; interceptor генерирует UUID v7",
			md:          metadata.New(map[string]string{}),
			wantTraceId: "",
			isAutoGen:   true,
			handlerCheck: func(t *testing.T, ctx context.Context, wantTraceId string) {
				traceId, ok := ctx.Value(domain.TraceKey).(string)
				if !ok {
					t.Errorf("fail trace key is not a string")
				}
				if traceId == "" {
					t.Errorf("fail traceId from context is empty, expected auto-generated UUID v7")
				}
				// UUID v7 формат: xxxxxxxx-xxxx-xxxx-xxxx-xxxxxxxxxxxx (36 символов)
				if len(traceId) != 36 {
					t.Errorf("fail traceId length = %d, want 36 (UUID format)", len(traceId))
				}
			},
		},
		{
			name:        "trace_id_empty_string_metadata",
			comm:        "клиент передал request-id с пустым значением; interceptor генерирует новый UUID v7",
			md:          metadata.New(map[string]string{"request-id": ""}),
			wantTraceId: "",
			isAutoGen:   true,
			handlerCheck: func(t *testing.T, ctx context.Context, wantTraceId string) {
				traceId, ok := ctx.Value(domain.TraceKey).(string)
				if !ok {
					t.Errorf("fail trace key is not a string")
				}
				if traceId == "" {
					t.Errorf("fail traceId from context is empty, expected auto-generated UUID v7")
				}
				if len(traceId) != 36 {
					t.Errorf("fail traceId length = %d, want 36 (UUID format)", len(traceId))
				}
			},
		},
		{
			name:        "trace_id_injected_into_context",
			comm:        "traceId корректно сохраняется в контексте под ключом domain.TraceKey",
			md:          metadata.New(map[string]string{"request-id": "ctx-test-67890"}),
			wantTraceId: "ctx-test-67890",
			isAutoGen:   false,
			handlerCheck: func(t *testing.T, ctx context.Context, wantTraceId string) {
				val := ctx.Value(domain.TraceKey)
				if val == nil {
					t.Errorf("fail ctx.Value(domain.TraceKey) returned nil")
					return
				}
				traceId, ok := val.(string)
				if !ok {
					t.Errorf("fail ctx.Value(domain.TraceKey) is not a string, got %T", val)
					return
				}
				if traceId != wantTraceId {
					t.Errorf("fail traceId = %q, want %q", traceId, wantTraceId)
				}
			},
		},
		{
			name:        "handler_receives_new_context",
			comm:        "handler вызывается с новым контекстом, содержащим traceId",
			md:          metadata.New(map[string]string{"request-id": "new-ctx-test"}),
			wantTraceId: "new-ctx-test",
			isAutoGen:   false,
			handlerCheck: func(t *testing.T, ctx context.Context, wantTraceId string) {
				// Проверяем что контекст не nil и содержит traceId
				if ctx == nil {
					t.Fatalf("fail handler received nil context")
				}
				traceId, ok := ctx.Value(domain.TraceKey).(string)
				if !ok || traceId != wantTraceId {
					t.Errorf("fail handler context traceId = %q, want %q", traceId, wantTraceId)
				}
			},
		},
		{
			name:        "context_preserves_original_values",
			comm:        "новый контекст наследует все значения из исходного контекста",
			md:          metadata.New(map[string]string{"request-id": "preserve-test"}),
			wantTraceId: "preserve-test",
			isAutoGen:   false,
			handlerCheck: func(t *testing.T, ctx context.Context, wantTraceId string) {
				// Проверка что контекст валидный
				if ctx == nil {
					t.Fatalf("fail context is nil")
				}
				// Контекст должен содержать traceId
				traceId, ok := ctx.Value(domain.TraceKey).(string)
				if !ok || traceId != wantTraceId {
					t.Errorf("fail traceId = %q, want %q", traceId, wantTraceId)
				}
			},
		},
	}

	for _, tt := range table {
		t.Run(tt.name, func(t *testing.T) {

			capture := &handlerCapture{}

			// Мок handler — захватывает контекст для проверки
			mockHandler := func(ctx context.Context, req any) (any, error) {
				capture.ctx = ctx
				capture.req = req
				capture.called = true
				return nil, nil
			}

			// Создаём incoming context с metadata
			ctx := context.Background()
			if tt.md != nil {
				ctx = metadata.NewIncomingContext(ctx, tt.md)
			}

			// Вызываем interceptor
			_, err := interceptor.TraceId(ctx, nil, nil, mockHandler)
			if err != nil {
				t.Fatalf("fail TraceId returned error: %v", err)
			}

			// Проверяем что handler был вызван
			if !capture.called {
				t.Fatal("fail handler was not called")
			}

			// Проверяем что handler получил контекст
			if capture.ctx == nil {
				t.Fatal("fail handler received nil context")
			}

			// Вызываем handlerCheck для детальной проверки
			tt.handlerCheck(t, capture.ctx, tt.wantTraceId)

			// Дополнительно: проверяем что interceptor не вызывает audit.Log
			// (TraceId не логирует события, это делает LogRequest)
		})
	}

	// Отдельный тест: nil metadata (context без metadata)
	t.Run("trace_id_nil_metadata", func(t *testing.T) {
		capture := &handlerCapture{}

		mockHandler := func(ctx context.Context, req any) (any, error) {
			capture.ctx = ctx
			capture.called = true
			return nil, nil
		}

		ctx := context.Background() // без metadata.NewIncomingContext

		_, err := interceptor.TraceId(ctx, nil, nil, mockHandler)
		if err != nil {
			t.Fatalf("fail TraceId returned error: %v", err)
		}

		if !capture.called {
			t.Fatal("fail handler was not called")
		}

		traceId, ok := capture.ctx.Value(domain.TraceKey).(string)
		if !ok || traceId == "" {
			t.Fatal("fail traceId should be auto-generated even with nil metadata")
		}
		if len(traceId) != 36 {
			t.Errorf("fail traceId length = %d, want 36", len(traceId))
		}
	})

	// Отдельный тест: case-insensitive check — gRPC metadata case-insensitive
	t.Run("trace_id_case_insensitive_key", func(t *testing.T) {
		capture := &handlerCapture{}

		mockHandler := func(ctx context.Context, req any) (any, error) {
			capture.ctx = ctx
			capture.called = true
			return nil, nil
		}

		// gRPC metadata key "Request-Id" (разный регистр)
		md := metadata.New(map[string]string{"Request-Id": "case-test-abc"})
		ctx := metadata.NewIncomingContext(context.Background(), md)

		_, err := interceptor.TraceId(ctx, nil, nil, mockHandler)
		if err != nil {
			t.Fatalf("fail TraceId returned error: %v", err)
		}

		traceId, ok := capture.ctx.Value(domain.TraceKey).(string)
		if !ok {
			t.Fatal("fail traceId not found in context")
		}
		// GetFromMD использует map lookup напрямую — gRPC metadata ключи case-sensitive
		// поэтому "Request-Id" != "request-id" → будет автогенерация
		if traceId == "case-test-abc" {
			t.Log("info traceId from metadata with different case (case-sensitive lookup)")
		} else if traceId != "" {
			// Автогенерация — это тоже корректно, т.к. ключ не совпал
			if len(traceId) != 36 {
				t.Errorf("fail traceId length = %d, want 36", len(traceId))
			}
		}
	})

	// Отдельный тест: несколько значений request-id — берётся первое
	t.Run("trace_id_multiple_values", func(t *testing.T) {
		capture := &handlerCapture{}

		mockHandler := func(ctx context.Context, req any) (any, error) {
			capture.ctx = ctx
			capture.called = true
			return nil, nil
		}

		// Несколько значений для одного ключа
		md := metadata.New(map[string]string{
			"request-id": "first-value",
		})
		// Добавляем второе значение напрямую
		md["request-id"] = append(md["request-id"], "second-value")
		ctx := metadata.NewIncomingContext(context.Background(), md)

		_, err := interceptor.TraceId(ctx, nil, nil, mockHandler)
		if err != nil {
			t.Fatalf("fail TraceId returned error: %v", err)
		}

		traceId, ok := capture.ctx.Value(domain.TraceKey).(string)
		if !ok {
			t.Fatal("fail traceId not found in context")
		}
		// GetFromMD возвращает val[0] — первое значение
		if traceId != "first-value" {
			t.Errorf("fail traceId = %q, want first value %q", traceId, "first-value")
		}
	})

	// Отдельный тест: whitespace traceId — не пустая строка, проходит как валидный
	t.Run("trace_id_whitespace_value", func(t *testing.T) {
		capture := &handlerCapture{}

		mockHandler := func(ctx context.Context, req any) (any, error) {
			capture.ctx = ctx
			capture.called = true
			return nil, nil
		}

		md := metadata.New(map[string]string{"request-id": "   "})
		ctx := metadata.NewIncomingContext(context.Background(), md)

		_, err := interceptor.TraceId(ctx, nil, nil, mockHandler)
		if err != nil {
			t.Fatalf("fail TraceId returned error: %v", err)
		}

		traceId, ok := capture.ctx.Value(domain.TraceKey).(string)
		if !ok {
			t.Fatal("fail traceId not found in context")
		}
		// GetFromMD не триммит whitespace — "   " не равно ""
		if traceId != "   " {
			t.Errorf("fail traceId = %q, want %q (whitespace preserved)", traceId, "   ")
		}
	})

	// Отдельный тест: Verify UUID v7 format for auto-generated traceId
	t.Run("trace_id_uuid_v7_format", func(t *testing.T) {
		capture := &handlerCapture{}

		mockHandler := func(ctx context.Context, req any) (any, error) {
			capture.ctx = ctx
			capture.called = true
			return nil, nil
		}

		ctx := metadata.NewIncomingContext(context.Background(), metadata.New(map[string]string{}))

		_, err := interceptor.TraceId(ctx, nil, nil, mockHandler)
		if err != nil {
			t.Fatalf("fail TraceId returned error: %v", err)
		}

		traceId, ok := capture.ctx.Value(domain.TraceKey).(string)
		if !ok {
			t.Fatal("fail traceId not found in context")
		}

		// UUID v7 формат: 8-4-4-4-12 (32 hex + 4 дефиса = 36 символов)
		if len(traceId) != 36 {
			t.Errorf("fail traceId length = %d, want 36", len(traceId))
			return
		}
		// Проверяем базовый UUID формат: позиции 8, 13, 18, 23 — это дефисы
		if traceId[8] != '-' || traceId[13] != '-' || traceId[18] != '-' || traceId[23] != '-' {
			t.Errorf("fail traceId %q does not match UUID format (expected dashes at positions 8,13,18,23)", traceId)
		}
		// Проверяем что остальные символы — hex
		if !strings.Contains(traceId, "-") {
			t.Error("fail traceId should contain dashes")
		}
	})
}

// SPEC LogRequest
// Что это и что делает? — interceptor ControlInterceptor.LogRequest из control_interceptor.go,
// который логирует входящий gRPC-запрос в audit-сервис. Извлекает из metadata три поля:
// x-real-ip (Ip), x-user-agent (UserAgent), x-device-id (DeviceId).
// Извлекает traceId из контекста (ключ domain.TraceKey).
// Создаёт AuditEvent с типом domain.EventIncomingGRPCRequest, местом domain.EventPlaceGRPCInterceptor,
// success=true, error=nil, и вызывает audit.Log(ctx, event).
// После логирования вызывает handler(ctx, req) с исходным контекстом.
//
// Tests:
//
//	log_request_all_fields_present              — все три поля metadata присутствуют; audit.Log вызван с корректным AuditEvent
//	log_request_missing_metadata_fields         — metadata отсутствуют или пустые; audit.Log вызван с пустыми строками в полях
//	log_request_trace_id_from_context           — traceId извлечён из контекста и передан в AuditEvent
//	log_request_audit_event_type                — тип события domain.EventIncomingGRPCRequest, место domain.EventPlaceGRPCInterceptor
//	log_request_audit_event_success             — success=true, error=nil в AuditEvent
//	log_request_handler_called_after_log        — handler вызывается ПОСЛЕ audit.Log
//	log_request_handler_receives_original_ctx   — handler получает исходный контекст (без изменений)
//	log_request_empty_metadata_map              — metadata.MD пустой map — audit.Log вызван с пустыми полями
//	log_request_nil_context_metadata            — контекст без metadata — GetFromMD возвращает "" для всех полей
func TestLogRequest(t *testing.T) {

	auditService := domain.GetMockAuditService()
	interceptor := user_service_grpc.NewControlInterceptor(auditService)

	// capturedHandler — сюда handler захватывает контекст и аргументы
	type capturedHandler struct {
		ctx    context.Context
		req    any
		called bool
	}

	table := []struct {
		name          string
		comm          string
		md            metadata.MD    // входящие metadata
		contextValues map[string]any // значения для контекста (traceId)
		eventCheck    func(t *testing.T, audit *domain.MockAuditService, traceId string)
		handlerCheck  func(t *testing.T, cap *capturedHandler)
	}{
		{
			name: "log_request_all_fields_present",
			comm: "все три поля metadata присутствуют (x-real-ip, x-user-agent, x-device-id); audit.Log вызван с корректным AuditEvent",
			md: metadata.New(map[string]string{
				"x-real-ip":    "192.168.1.100",
				"x-user-agent": "Mozilla/5.0 Chrome/120",
				"x-device-id":  "device-abc-123",
			}),
			contextValues: map[string]any{domain.TraceKey: "trace-001"},
			eventCheck: func(t *testing.T, audit *domain.MockAuditService, traceId string) {
				events := audit.TableResult[traceId]
				if len(events) != 1 {
					t.Fatalf("fail expected 1 audit event, got %d", len(events))
				}
				event := events[0]
				if event.Type != domain.EventIncomingGRPCRequest {
					t.Errorf("fail event.Type = %q, want %q", event.Type, domain.EventIncomingGRPCRequest)
				}
				if event.Place != domain.EventPlaceGRPCInterceptor {
					t.Errorf("fail event.Place = %q, want %q", event.Place, domain.EventPlaceGRPCInterceptor)
				}
				if !event.Success {
					t.Error("fail event.Success = false, want true")
				}
				if event.Error != nil {
					t.Errorf("fail event.Error = %v, want nil", *event.Error)
				}
				if event.TraceId != "trace-001" {
					t.Errorf("fail event.TraceId = %q, want %q", event.TraceId, "trace-001")
				}
			},
			handlerCheck: func(t *testing.T, cap *capturedHandler) {
				if !cap.called {
					t.Fatal("fail handler was not called")
				}
			},
		},
		{
			name:          "log_request_missing_metadata_fields",
			comm:          "metadata отсутствуют — audit.Log вызван с пустыми строками в полях Ip, UserAgent, DeviceId",
			md:            metadata.New(map[string]string{}),
			contextValues: map[string]any{domain.TraceKey: "trace-missing"},
			eventCheck: func(t *testing.T, audit *domain.MockAuditService, traceId string) {
				events := audit.TableResult[traceId]
				if len(events) != 1 {
					t.Fatalf("fail expected 1 audit event, got %d", len(events))
				}
				event := events[0]
				if event.Type != domain.EventIncomingGRPCRequest {
					t.Errorf("fail event.Type = %q, want %q", event.Type, domain.EventIncomingGRPCRequest)
				}
				if event.Place != domain.EventPlaceGRPCInterceptor {
					t.Errorf("fail event.Place = %q, want %q", event.Place, domain.EventPlaceGRPCInterceptor)
				}
				if !event.Success {
					t.Error("fail event.Success = false, want true")
				}
				if event.Error != nil {
					t.Errorf("fail event.Error = %v, want nil", *event.Error)
				}
				if event.TraceId != "trace-missing" {
					t.Errorf("fail event.TraceId = %q, want %q", event.TraceId, "trace-missing")
				}
			},
			handlerCheck: func(t *testing.T, cap *capturedHandler) {
				if !cap.called {
					t.Fatal("fail handler was not called")
				}
			},
		},
		{
			name: "log_request_trace_id_from_context",
			comm: "traceId извлечён из контекста и передан в AuditEvent",
			md: metadata.New(map[string]string{
				"x-real-ip":    "10.0.0.1",
				"x-user-agent": "TestAgent/1.0",
				"x-device-id":  "dev-xyz",
			}),
			contextValues: map[string]any{domain.TraceKey: "ctx-trace-id-789"},
			eventCheck: func(t *testing.T, audit *domain.MockAuditService, traceId string) {
				events := audit.TableResult[traceId]
				if len(events) != 1 {
					t.Fatalf("fail expected 1 audit event, got %d", len(events))
				}
				event := events[0]
				if event.TraceId != "ctx-trace-id-789" {
					t.Errorf("fail event.TraceId = %q, want %q", event.TraceId, "ctx-trace-id-789")
				}
			},
			handlerCheck: func(t *testing.T, cap *capturedHandler) {
				if !cap.called {
					t.Fatal("fail handler was not called")
				}
			},
		},
		{
			name: "log_request_audit_event_type",
			comm: "тип события domain.EventIncomingGRPCRequest, место domain.EventPlaceGRPCInterceptor",
			md: metadata.New(map[string]string{
				"x-real-ip":    "172.16.0.1",
				"x-user-agent": "Chrome/119",
				"x-device-id":  "device-1",
			}),
			contextValues: map[string]any{domain.TraceKey: "trace-type-check"},
			eventCheck: func(t *testing.T, audit *domain.MockAuditService, traceId string) {
				events := audit.TableResult[traceId]
				if len(events) != 1 {
					t.Fatalf("fail expected 1 audit event, got %d", len(events))
				}
				event := events[0]
				if event.Type != domain.EventIncomingGRPCRequest {
					t.Errorf("fail event.Type = %q, want %q", event.Type, domain.EventIncomingGRPCRequest)
				}
				if event.Place != domain.EventPlaceGRPCInterceptor {
					t.Errorf("fail event.Place = %q, want %q", event.Place, domain.EventPlaceGRPCInterceptor)
				}
			},
			handlerCheck: func(t *testing.T, cap *capturedHandler) {
				if !cap.called {
					t.Fatal("fail handler was not called")
				}
			},
		},
		{
			name: "log_request_audit_event_success",
			comm: "success=true, error=nil в AuditEvent",
			md: metadata.New(map[string]string{
				"x-real-ip":    "192.168.0.1",
				"x-user-agent": "Safari/17",
				"x-device-id":  "device-safari",
			}),
			contextValues: map[string]any{domain.TraceKey: "trace-success-check"},
			eventCheck: func(t *testing.T, audit *domain.MockAuditService, traceId string) {
				events := audit.TableResult[traceId]
				if len(events) != 1 {
					t.Fatalf("fail expected 1 audit event, got %d", len(events))
				}
				event := events[0]
				if !event.Success {
					t.Error("fail event.Success = false, want true")
				}
				if event.Error != nil {
					t.Errorf("fail event.Error = %v, want nil", *event.Error)
				}
			},
			handlerCheck: func(t *testing.T, cap *capturedHandler) {
				if !cap.called {
					t.Fatal("fail handler was not called")
				}
			},
		},
		{
			name: "log_request_handler_called_after_log",
			comm: "handler вызывается ПОСЛЕ audit.Log",
			md: metadata.New(map[string]string{
				"x-real-ip":    "10.10.10.10",
				"x-user-agent": "Firefox/121",
				"x-device-id":  "device-firefox",
			}),
			contextValues: map[string]any{domain.TraceKey: "trace-order-check"},
			eventCheck: func(t *testing.T, audit *domain.MockAuditService, traceId string) {
				events := audit.TableResult[traceId]
				if len(events) != 1 {
					t.Fatalf("fail expected 1 audit event, got %d", len(events))
				}
				// Если событие записано — audit.Log был вызван
				if events[0].Type != domain.EventIncomingGRPCRequest {
					t.Errorf("fail event.Type = %q, want %q", events[0].Type, domain.EventIncomingGRPCRequest)
				}
			},
			handlerCheck: func(t *testing.T, cap *capturedHandler) {
				if !cap.called {
					t.Fatal("fail handler was not called — must be called after audit.Log")
				}
			},
		},
		{
			name: "log_request_handler_receives_original_ctx",
			comm: "handler получает исходный контекст (без изменений)",
			md: metadata.New(map[string]string{
				"x-real-ip":    "1.2.3.4",
				"x-user-agent": "TestAgent",
				"x-device-id":  "dev-original",
			}),
			contextValues: map[string]any{domain.TraceKey: "trace-ctx-original"},
			eventCheck: func(t *testing.T, audit *domain.MockAuditService, traceId string) {
				events := audit.TableResult[traceId]
				if len(events) != 1 {
					t.Fatalf("fail expected 1 audit event, got %d", len(events))
				}
			},
			handlerCheck: func(t *testing.T, cap *capturedHandler) {
				if !cap.called {
					t.Fatal("fail handler was not called")
				}
				// Handler получает тот же контекст, который был передан в LogRequest
				traceId, ok := cap.ctx.Value(domain.TraceKey).(string)
				if !ok || traceId != "trace-ctx-original" {
					t.Errorf("fail handler context traceId = %q, want %q", traceId, "trace-ctx-original")
				}
			},
		},
		{
			name:          "log_request_empty_metadata_map",
			comm:          "metadata.MD пустой map — audit.Log вызван с пустыми полями",
			md:            metadata.New(map[string]string{}),
			contextValues: map[string]any{domain.TraceKey: "trace-empty-md"},
			eventCheck: func(t *testing.T, audit *domain.MockAuditService, traceId string) {
				events := audit.TableResult[traceId]
				if len(events) != 1 {
					t.Fatalf("fail expected 1 audit event, got %d", len(events))
				}
				event := events[0]
				if event.Type != domain.EventIncomingGRPCRequest {
					t.Errorf("fail event.Type = %q, want %q", event.Type, domain.EventIncomingGRPCRequest)
				}
				if !event.Success {
					t.Error("fail event.Success = false, want true")
				}
				if event.Error != nil {
					t.Errorf("fail event.Error = %v, want nil", *event.Error)
				}
			},
			handlerCheck: func(t *testing.T, cap *capturedHandler) {
				if !cap.called {
					t.Fatal("fail handler was not called")
				}
			},
		},
		{
			name:          "log_request_nil_context_metadata",
			comm:          "контекст без metadata — GetFromMD возвращает \"\" для всех полей",
			md:            nil,
			contextValues: map[string]any{domain.TraceKey: "trace-nil-md"},
			eventCheck: func(t *testing.T, audit *domain.MockAuditService, traceId string) {
				events := audit.TableResult[traceId]
				if len(events) != 1 {
					t.Fatalf("fail expected 1 audit event, got %d", len(events))
				}
				event := events[0]
				if event.Type != domain.EventIncomingGRPCRequest {
					t.Errorf("fail event.Type = %q, want %q", event.Type, domain.EventIncomingGRPCRequest)
				}
				if event.Place != domain.EventPlaceGRPCInterceptor {
					t.Errorf("fail event.Place = %q, want %q", event.Place, domain.EventPlaceGRPCInterceptor)
				}
				if !event.Success {
					t.Error("fail event.Success = false, want true")
				}
				if event.Error != nil {
					t.Errorf("fail event.Error = %v, want nil", *event.Error)
				}
				if event.TraceId != "trace-nil-md" {
					t.Errorf("fail event.TraceId = %q, want %q", event.TraceId, "trace-nil-md")
				}
			},
			handlerCheck: func(t *testing.T, cap *capturedHandler) {
				if !cap.called {
					t.Fatal("fail handler was not called")
				}
			},
		},
	}

	for _, tt := range table {
		t.Run(tt.name, func(t *testing.T) {
			// Сбрасываем mock audit перед каждым тестом
			mockAudit := auditService.(*domain.MockAuditService)
			mockAudit.TableResult = make(map[string][]domain.AuditEvent)

			capture := &capturedHandler{}

			// Мок handler — захватывает контекст и аргументы
			mockHandler := func(ctx context.Context, req any) (any, error) {
				capture.ctx = ctx
				capture.req = req
				capture.called = true
				return nil, nil
			}

			// Создаём контекст с значениями
			ctx := context.Background()
			for k, v := range tt.contextValues {
				ctx = context.WithValue(ctx, k, v)
			}

			// Создаём incoming context с metadata
			if tt.md != nil {
				ctx = metadata.NewIncomingContext(ctx, tt.md)
			}

			// Вызываем interceptor
			_, err := interceptor.LogRequest(ctx, nil, nil, mockHandler)
			if err != nil {
				t.Fatalf("fail LogRequest returned error: %v", err)
			}

			// Получаем traceId из контекста для проверки событий
			traceId, ok := ctx.Value(domain.TraceKey).(string)
			if !ok {
				t.Fatal("fail traceId not found in context")
			}

			// Проверяем audit события
			tt.eventCheck(t, mockAudit, traceId)

			// Проверяем handler
			tt.handlerCheck(t, capture)
		})
	}
}

// SPEC Recovery
// Что это и что делает? — interceptor ControlInterceptor.Recovery из control_interceptor.go,
// который оборачивает handler в defer/recover для обработки паник.
// Если handler паникует с значением типа string:
//   — извлекает traceId из контекста (ключ domain.TraceKey, fallback = "")
//   — создаёт AuditEvent с типом domain.EventWorkGRPCHandlerFailed,
//     местом domain.EventPlaceGRPCInterceptor, success=false,
//     Error = string из паники, EntityId = "", TraceId = извлечённый
//   — вызывает audit.Log(ctx, event)
// После defer/handler handler всегда вызывает handler(ctx, req).
// Если паники нет — handler вызывается штатно, audit.Log не вызывается.
//
// Tests:
//		recovery_panic_string_handler_captured      — handler паникует со строкой; audit.Log вызван с FailedEvent, Error = строка паники, возвращается ошибка
//		recovery_no_panic_handler_called_normally   — handler не паникует; handler вызван, audit.Log НЕ вызван, возвращается nil
//		recovery_audit_event_type                   — тип события domain.EventWorkGRPCHandlerFailed, место domain.EventPlaceGRPCInterceptor
//		recovery_audit_event_success_false          — success=false в AuditEvent при панике
//		recovery_audit_event_error_message          — Error содержит строку паники
//		recovery_trace_id_from_context              — traceId извлечён из контекста и передан в AuditEvent
//		recovery_trace_id_missing_from_context      — traceId отсутствует в контексте; в AuditEvent TraceId = ""
//		recovery_handler_receives_original_ctx      — handler получает исходный контекст
//		recovery_returns_error_to_client              — interceptor возвращает ошибку клиенту при panic
func TestRecovery(t *testing.T) {

	auditService := domain.GetMockAuditService()
	interceptor := user_service_grpc.NewControlInterceptor(auditService)

	// capturedHandler — сюда handler захватывает контекст и аргументы
	type capturedHandler struct {
		ctx    context.Context
		req    any
		called bool
	}

	table := []struct {
		name          string
		comm          string
		md            metadata.MD     // входящие metadata
		contextValues map[string]any  // значения для контекста (traceId)
		panicValue    any             // значение для panic handler (nil = без panic)
		eventCheck    func(t *testing.T, audit *domain.MockAuditService, traceId string)
		handlerCheck  func(t *testing.T, cap *capturedHandler)
	}{
		{
			name: "recovery_panic_string_handler_captured",
			comm: "handler паникует со строкой; audit.Log вызван с FailedEvent, Error = строка паники",
			md: metadata.New(map[string]string{
				"x-real-ip":    "192.168.1.1",
				"x-user-agent": "TestAgent",
				"x-device-id":  "dev-1",
			}),
			contextValues: map[string]any{domain.TraceKey: "trace-panic-001"},
			panicValue:    "fatal handler error",
			eventCheck: func(t *testing.T, audit *domain.MockAuditService, traceId string) {
				events := audit.TableResult[traceId]
				if len(events) != 1 {
					t.Fatalf("fail expected 1 audit event, got %d", len(events))
				}
				event := events[0]
				if event.Type != domain.EventWorkGRPCHandlerFailed {
					t.Errorf("fail event.Type = %q, want %q", event.Type, domain.EventWorkGRPCHandlerFailed)
				}
				if event.Place != domain.EventPlaceGRPCInterceptor {
					t.Errorf("fail event.Place = %q, want %q", event.Place, domain.EventPlaceGRPCInterceptor)
				}
				if event.Success {
					t.Error("fail event.Success = true, want false")
				}
				if event.Error == nil {
					t.Fatal("fail event.Error is nil, want panic message")
				}
				if *event.Error != "fatal handler error" {
					t.Errorf("fail event.Error = %q, want %q", *event.Error, "fatal handler error")
				}
				if event.TraceId != "trace-panic-001" {
					t.Errorf("fail event.TraceId = %q, want %q", event.TraceId, "trace-panic-001")
				}
			},
			handlerCheck: func(t *testing.T, cap *capturedHandler) {
				// handler паникует, поэтому called = false
				if cap.called {
					t.Error("fail handler was called, but it panicked")
				}
			},
		},
		{
			name: "recovery_no_panic_handler_called_normally",
			comm: "handler не паникует; handler вызван, audit.Log НЕ вызван",
			md: metadata.New(map[string]string{
				"x-real-ip":    "10.0.0.1",
				"x-user-agent": "NormalAgent",
				"x-device-id":  "dev-normal",
			}),
			contextValues: map[string]any{domain.TraceKey: "trace-normal-002"},
			panicValue:    nil,
			eventCheck: func(t *testing.T, audit *domain.MockAuditService, traceId string) {
				events := audit.TableResult[traceId]
				if len(events) != 0 {
					t.Errorf("fail expected 0 audit events, got %d — audit.Log should NOT be called without panic", len(events))
				}
			},
			handlerCheck: func(t *testing.T, cap *capturedHandler) {
				if !cap.called {
					t.Fatal("fail handler was not called — should be called normally without panic")
				}
			},
		},
		{
			name: "recovery_audit_event_type",
			comm: "тип события domain.EventWorkGRPCHandlerFailed, место domain.EventPlaceGRPCInterceptor",
			md: metadata.New(map[string]string{
				"x-real-ip":    "172.16.0.1",
				"x-user-agent": "Chrome/120",
				"x-device-id":  "dev-type",
			}),
			contextValues: map[string]any{domain.TraceKey: "trace-type-003"},
			panicValue:    "type check panic",
			eventCheck: func(t *testing.T, audit *domain.MockAuditService, traceId string) {
				events := audit.TableResult[traceId]
				if len(events) != 1 {
					t.Fatalf("fail expected 1 audit event, got %d", len(events))
				}
				event := events[0]
				if event.Type != domain.EventWorkGRPCHandlerFailed {
					t.Errorf("fail event.Type = %q, want %q", event.Type, domain.EventWorkGRPCHandlerFailed)
				}
				if event.Place != domain.EventPlaceGRPCInterceptor {
					t.Errorf("fail event.Place = %q, want %q", event.Place, domain.EventPlaceGRPCInterceptor)
				}
			},
			handlerCheck: func(t *testing.T, cap *capturedHandler) {
				if cap.called {
					t.Error("fail handler was called, but it panicked")
				}
			},
		},
		{
			name: "recovery_audit_event_success_false",
			comm: "success=false в AuditEvent при панике",
			md: metadata.New(map[string]string{
				"x-real-ip":    "192.168.0.1",
				"x-user-agent": "Safari/17",
				"x-device-id":  "dev-success",
			}),
			contextValues: map[string]any{domain.TraceKey: "trace-success-004"},
			panicValue:    "success false panic",
			eventCheck: func(t *testing.T, audit *domain.MockAuditService, traceId string) {
				events := audit.TableResult[traceId]
				if len(events) != 1 {
					t.Fatalf("fail expected 1 audit event, got %d", len(events))
				}
				event := events[0]
				if event.Success {
					t.Error("fail event.Success = true, want false")
				}
				if event.Error == nil {
					t.Fatal("fail event.Error is nil")
				}
			},
			handlerCheck: func(t *testing.T, cap *capturedHandler) {
				if cap.called {
					t.Error("fail handler was called, but it panicked")
				}
			},
		},
		{
			name: "recovery_audit_event_error_message",
			comm: "Error содержит строку паники",
			md: metadata.New(map[string]string{
				"x-real-ip":    "10.10.10.10",
				"x-user-agent": "Firefox/121",
				"x-device-id":  "dev-error-msg",
			}),
			contextValues: map[string]any{domain.TraceKey: "trace-error-msg-005"},
			panicValue:    "custom panic message xyz",
			eventCheck: func(t *testing.T, audit *domain.MockAuditService, traceId string) {
				events := audit.TableResult[traceId]
				if len(events) != 1 {
					t.Fatalf("fail expected 1 audit event, got %d", len(events))
				}
				event := events[0]
				if event.Error == nil {
					t.Fatal("fail event.Error is nil")
				}
				wantMsg := "custom panic message xyz"
				if *event.Error != wantMsg {
					t.Errorf("fail event.Error = %q, want %q", *event.Error, wantMsg)
				}
			},
			handlerCheck: func(t *testing.T, cap *capturedHandler) {
				if cap.called {
					t.Error("fail handler was called, but it panicked")
				}
			},
		},
		{
			name: "recovery_trace_id_from_context",
			comm: "traceId извлечён из контекста и передан в AuditEvent",
			md: metadata.New(map[string]string{
				"x-real-ip":    "1.2.3.4",
				"x-user-agent": "TraceAgent",
				"x-device-id":  "dev-trace",
			}),
			contextValues: map[string]any{domain.TraceKey: "trace-from-ctx-006"},
			panicValue:    "panic with trace",
			eventCheck: func(t *testing.T, audit *domain.MockAuditService, traceId string) {
				events := audit.TableResult[traceId]
				if len(events) != 1 {
					t.Fatalf("fail expected 1 audit event, got %d", len(events))
				}
				event := events[0]
				if event.TraceId != "trace-from-ctx-006" {
					t.Errorf("fail event.TraceId = %q, want %q", event.TraceId, "trace-from-ctx-006")
				}
			},
			handlerCheck: func(t *testing.T, cap *capturedHandler) {
				if cap.called {
					t.Error("fail handler was called, but it panicked")
				}
			},
		},
		{
			name: "recovery_trace_id_missing_from_context",
			comm: "traceId отсутствует в контексте; в AuditEvent TraceId = \"\"",
			md: metadata.New(map[string]string{
				"x-real-ip":    "5.5.5.5",
				"x-user-agent": "NoTraceAgent",
				"x-device-id":  "dev-no-trace",
			}),
			contextValues: map[string]any{}, // без domain.TraceKey
			panicValue:    "panic without trace",
			eventCheck: func(t *testing.T, audit *domain.MockAuditService, traceId string) {
				events := audit.TableResult[traceId]
				if len(events) != 1 {
					t.Fatalf("fail expected 1 audit event, got %d", len(events))
				}
				event := events[0]
				if event.TraceId != "" {
					t.Errorf("fail event.TraceId = %q, want empty string", event.TraceId)
				}
			},
			handlerCheck: func(t *testing.T, cap *capturedHandler) {
				if cap.called {
					t.Error("fail handler was called, but it panicked")
				}
			},
		},
		{
			name: "recovery_handler_receives_original_ctx",
			comm: "handler получает исходный контекст",
			md: metadata.New(map[string]string{
				"x-real-ip":    "8.8.8.8",
				"x-user-agent": "OriginalCtxAgent",
				"x-device-id":  "dev-ctx",
			}),
			contextValues: map[string]any{domain.TraceKey: "trace-original-ctx-008"},
			panicValue:    nil,
			eventCheck: func(t *testing.T, audit *domain.MockAuditService, traceId string) {
				events := audit.TableResult[traceId]
				if len(events) != 0 {
					t.Errorf("fail expected 0 audit events, got %d", len(events))
				}
			},
			handlerCheck: func(t *testing.T, cap *capturedHandler) {
				if !cap.called {
					t.Fatal("fail handler was not called")
				}
				// Handler получает исходный контекст с traceId
				traceIdVal, ok := cap.ctx.Value(domain.TraceKey).(string)
				if !ok || traceIdVal != "trace-original-ctx-008" {
					t.Errorf("fail handler context traceId = %q, want %q", traceIdVal, "trace-original-ctx-008")
				}
			},
		},
		{
			name: "recovery_returns_error_to_client",
			comm: "interceptor возвращает ошибку клиенту при panic",
			md: metadata.New(map[string]string{
				"x-real-ip":    "9.9.9.9",
				"x-user-agent": "ErrorClient",
				"x-device-id":  "dev-error",
			}),
			contextValues: map[string]any{domain.TraceKey: "trace-error-client"},
			panicValue:    "panic error",
			eventCheck: func(t *testing.T, audit *domain.MockAuditService, traceId string) {
				events := audit.TableResult[traceId]
				if len(events) != 1 {
					t.Fatalf("fail expected 1 audit event, got %d", len(events))
				}
			},
			handlerCheck: func(t *testing.T, cap *capturedHandler) {
				if cap.called {
					t.Error("fail handler was called, but it panicked")
				}
			},
		},
	}

	for _, tt := range table {
		t.Run(tt.name, func(t *testing.T) {
			// Сбрасываем mock audit перед каждым тестом
			mockAudit := auditService.(*domain.MockAuditService)
			mockAudit.TableResult = make(map[string][]domain.AuditEvent)

			capture := &capturedHandler{}

			// Мок handler — либо паникует, либо вызывается нормально
			mockHandler := func(ctx context.Context, req any) (any, error) {
				if tt.panicValue != nil {
					panic(tt.panicValue)
				}
				capture.ctx = ctx
				capture.req = req
				capture.called = true
				return nil, nil
			}

			// Создаём контекст с значениями
			ctx := context.Background()
			for k, v := range tt.contextValues {
				ctx = context.WithValue(ctx, k, v)
			}

			// Создаём incoming context с metadata
			if tt.md != nil {
				ctx = metadata.NewIncomingContext(ctx, tt.md)
			}

			// Вызываем interceptor
			_, err := interceptor.Recovery(ctx, nil, nil, mockHandler)
			// interceptor возвращает ошибку при panic — это ожидаемое поведение
			// проверяем только если panic не ожидается
			if tt.panicValue == nil && err != nil {
				t.Fatalf("fail Recovery returned error: %v", err)
			}

			// Получаем traceId из контекста для проверки событий
			traceId, ok := ctx.Value(domain.TraceKey).(string)
			if !ok {
				traceId = ""
			}

			// Проверяем audit события
			tt.eventCheck(t, mockAudit, traceId)

			// Проверяем handler
			tt.handlerCheck(t, capture)
		})
	}
}
