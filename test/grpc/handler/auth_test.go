package test

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"user_service/config"
	"user_service/domain"
	grpchandler "user_service/grpc/handler"
	"user_service/infrastructure/postgres"
	"user_service/infrastructure/reporedis/custerr"
	"user_service/infrastructure/tokens"
	authpb "user_service/proto/user_service/v1"
	"user_service/service"
	"uuid"

	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/mock"
	"golang.org/x/crypto/bcrypt"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"
)

// ============================================================================
// Общие хелперы
// ============================================================================

func newConfigAndTokenUtil(t *testing.T) (*config.ConfigManager, *tokens.TokenUtil) {
	t.Helper()
	os.Setenv("TK_ACCESS", "wbOVF8dqPOhC/02nRYGSWihYzibOT6FkJDLXxha9Yow=")
	os.Setenv("TK_REFRESH", "4/GD3351RJHG2tbflXm+ndyLSjDbkb4Fajbz75Tr0Rg=")
	cm := config.NewConfigManager()
	cm.Init(context.TODO(), "")
	return cm, tokens.NewTokenUtil(cm)
}

// newHandlerForTest создаёт свежие моки и handler для одного подтеста,
// чтобы AssertExpectations из testify не влиял на соседние кейсы.
func newHandlerForTest(t *testing.T, cm *config.ConfigManager, tu *tokens.TokenUtil) (
	*domain.UserStoreMock, *domain.UserCacheStoreMock, *domain.SessionStoreMock, *grpchandler.AuthHandler,
) {
	t.Helper()
	userStore := domain.NewUserStoreMock(t)
	userCache := domain.NewUserCacheStoreMock(t)
	sessionStore := domain.NewSessionStoreMock(t)
	audit := domain.GetMockAuditService()
	svc := service.NewUserService(userCache, userStore, sessionStore, audit, tu, cm)
	return userStore, userCache, sessionStore, grpchandler.NewAuthHandler(svc, cm, audit)
}

func baseOC() *domain.OperationContext {
	return &domain.OperationContext{
		Ctx:      context.Background(),
		TraceId:  "trace-grpc-handler",
		Ip:       "1.1.1.1",
		Agent:    "chrome win 10",
		DeviceId: "12345",
	}
}

func ctxWithOC(oc *domain.OperationContext) context.Context {
	return context.WithValue(context.Background(), domain.OperCtxKey, oc)
}

func requireCode(t *testing.T, err error, want codes.Code) {
	t.Helper()
	if want == codes.OK {
		if err != nil {
			t.Fatalf("fail не ожидалась ошибка, но она была: %v", err)
		}
		return
	}
	if err == nil {
		t.Fatalf("fail ожидалась ошибка с кодом %v, но её не было", want)
	}
	if got := status.Code(err); got != want {
		t.Fatalf("fail grpc code = %v, want %v (err: %v)", got, want, err)
	}
}

func requireMsg(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil {
		t.Fatalf("fail ожидалась ошибка %q, но её не было", want)
	}
	if got := status.Convert(err).Message(); got != want {
		t.Errorf("fail grpc message = %q, want %q", got, want)
	}
}

func assertCalls(t *testing.T, mustCall, noCall []string, mocks ...*mock.Mock) {
	t.Helper()
	called := make(map[string]struct{})
	for _, m := range mocks {
		for _, call := range m.Calls {
			called[call.Method] = struct{}{}
		}
	}
	for _, m := range mustCall {
		if _, ok := called[m]; !ok {
			t.Errorf("fail method %s was NOT called, but should have been", m)
		}
	}
	for _, m := range noCall {
		if _, ok := called[m]; ok {
			t.Errorf("fail method %s WAS called, but should NOT have been", m)
		}
	}
}

// ============================================================================
// SPEC Authentication (gRPC)
// В gRPC проверка access-токена и сессии выполняется interceptor'ом CheckAuth,
// поэтому сам handler Authentication только подтверждает успешную авторизацию
// пустым ответом google.protobuf.Empty.
//
// Tests:
//
//	returns_empty_without_operation_context — handler не падает и возвращает Empty, nil
//	returns_empty_with_operation_context    — при наличии OperationContext возвращает Empty, nil
//
// ============================================================================
func TestAuthentication(t *testing.T) {
	cm, tu := newConfigAndTokenUtil(t)

	table := []struct {
		name   string
		withOC bool
	}{
		{name: "returns_empty_without_operation_context", withOC: false},
		{name: "returns_empty_with_operation_context", withOC: true},
	}

	for _, tt := range table {
		t.Run(tt.name, func(t *testing.T) {
			_, _, _, handler := newHandlerForTest(t, cm, tu)

			ctx := context.Background()
			if tt.withOC {
				ctx = ctxWithOC(baseOC())
			}

			resp, err := handler.Authentication(ctx, &emptypb.Empty{})
			if err != nil {
				t.Fatalf("fail Authentication вернул ошибку: %v", err)
			}
			if resp == nil {
				t.Fatalf("fail Authentication вернул nil response")
			}
		})
	}
}

// ============================================================================
// SPEC Registration (gRPC)
// Аналог HTTP TestRegistrationUser: handler заполняет OperationContext.UserData
// из RegistrationRequest и вызывает service.RegistrationUser.
//
// Tests:
//
//	correct_request              - успешная регистрация только по username+password
//	correct_with_email           - успешная регистрация с email
//	correct_with_phone           - успешная регистрация с phone
//	correct_with_email_and_phone - успешная регистрация со всеми полями
//	duplicate_username           - UNIQUE violation по username → AlreadyExists
//	duplicate_email              - UNIQUE violation по email → AlreadyExists
//	duplicate_phone              - UNIQUE violation по phone → AlreadyExists
//	empty_username               - пустой username → InvalidArgument
//	empty_password               - пустой password → InvalidArgument
//	whitespace_username          - username из пробелов → InvalidArgument
//	whitespace_password          - password из пробелов → InvalidArgument
//	db_error                     - userStore.Create вернул generic error → Internal
//	session_registration_fail    - sessionStore.Registration упал → Internal
//	missing_operation_context    - нет OperationContext → Internal
//
// ============================================================================
func TestRegistration(t *testing.T) {
	cm, tu := newConfigAndTokenUtil(t)
	sp := func(s string) *string { return &s }

	type regCase struct {
		comm       string
		username   string
		password   string
		email      *string
		phone      *string
		withOC     bool
		createID   uuid.UUID
		createErr  error
		regErr     error
		wantCode   codes.Code
		wantMsg    string
		wantTokens bool
		mustCall   []string
		noCall     []string
	}

	dupErr := func() error { return postgres.ErrUserAlreadyExists.Clone() }

	table := map[string]regCase{
		"correct_request": {
			comm:       "успешная регистрация только по username+password",
			username:   "username",
			password:   "54321",
			withOC:     true,
			createID:   uuid.NewV7(),
			wantTokens: true,
			mustCall:   []string{"Create", "Registration"},
		},
		"correct_with_email": {
			comm:       "успешная регистрация с email",
			username:   "username",
			password:   "54321",
			email:      sp("user@example.com"),
			withOC:     true,
			createID:   uuid.NewV7(),
			wantTokens: true,
			mustCall:   []string{"Create", "Registration"},
		},
		"correct_with_phone": {
			comm:       "успешная регистрация с phone",
			username:   "username",
			password:   "54321",
			phone:      sp("+79991234567"),
			withOC:     true,
			createID:   uuid.NewV7(),
			wantTokens: true,
			mustCall:   []string{"Create", "Registration"},
		},
		"correct_with_email_and_phone": {
			comm:       "успешная регистрация со всеми полями",
			username:   "username",
			password:   "54321",
			email:      sp("user@example.com"),
			phone:      sp("+79991234567"),
			withOC:     true,
			createID:   uuid.NewV7(),
			wantTokens: true,
			mustCall:   []string{"Create", "Registration"},
		},
		"duplicate_username": {
			comm:      "UNIQUE violation по username",
			username:  "username",
			password:  "54321",
			withOC:    true,
			createErr: dupErr(),
			wantCode:  codes.AlreadyExists,
			wantMsg:   "Registration failed. Please check your details or try logging in.",
			mustCall:  []string{"Create"},
			noCall:    []string{"Registration"},
		},
		"duplicate_email": {
			comm:      "UNIQUE violation по email",
			username:  "username",
			password:  "54321",
			email:     sp("user@example.com"),
			withOC:    true,
			createErr: dupErr(),
			wantCode:  codes.AlreadyExists,
			wantMsg:   "Registration failed. Please check your details or try logging in.",
			mustCall:  []string{"Create"},
			noCall:    []string{"Registration"},
		},
		"duplicate_phone": {
			comm:      "UNIQUE violation по phone",
			username:  "username",
			password:  "54321",
			phone:     sp("+79991234567"),
			withOC:    true,
			createErr: dupErr(),
			wantCode:  codes.AlreadyExists,
			wantMsg:   "Registration failed. Please check your details or try logging in.",
			mustCall:  []string{"Create"},
			noCall:    []string{"Registration"},
		},
		"empty_username": {
			comm:     "пустой username",
			username: "",
			password: "54321",
			withOC:   true,
			wantCode: codes.InvalidArgument,
			wantMsg:  "Username and password are required.",
			noCall:   []string{"Create", "Registration"},
		},
		"empty_password": {
			comm:     "пустой password",
			username: "username",
			password: "",
			withOC:   true,
			wantCode: codes.InvalidArgument,
			wantMsg:  "Username and password are required.",
			noCall:   []string{"Create", "Registration"},
		},
		"whitespace_username": {
			comm:     "username из одних пробелов",
			username: "    ",
			password: "54321",
			withOC:   true,
			wantCode: codes.InvalidArgument,
			wantMsg:  "Username and password are required.",
			noCall:   []string{"Create", "Registration"},
		},
		"whitespace_password": {
			comm:     "password из одних пробелов",
			username: "username",
			password: "    ",
			withOC:   true,
			wantCode: codes.InvalidArgument,
			wantMsg:  "Username and password are required.",
			noCall:   []string{"Create", "Registration"},
		},
		"db_error": {
			comm:      "userStore.Create вернул generic error",
			username:  "username",
			password:  "54321",
			withOC:    true,
			createErr: errors.New("connection reset by peer"),
			wantCode:  codes.Internal,
			wantMsg:   domain.ErrInternalServerError.Message,
			mustCall:  []string{"Create"},
			noCall:    []string{"Registration"},
		},
		"session_registration_fail": {
			comm:       "sessionStore.Registration упал",
			username:   "username",
			password:   "54321",
			withOC:     true,
			createID:   uuid.NewV7(),
			regErr:     errors.New("redis unavailable"),
			wantCode:   codes.Internal,
			wantMsg:    domain.ErrInternalServerError.Message,
			mustCall:   []string{"Create", "Registration"},
			wantTokens: false,
		},
		"missing_operation_context": {
			comm:     "нет OperationContext в контексте",
			username: "username",
			password: "54321",
			withOC:   false,
			wantCode: codes.Internal,
			wantMsg:  domain.ErrInternalServerError.Message,
			noCall:   []string{"Create", "Registration"},
		},
	}

	for name, tt := range table {
		t.Run(name, func(t *testing.T) {
			userStore, _, sessionStore, handler := newHandlerForTest(t, cm, tu)

			userStore.On("Create", mock.Anything, mock.Anything).Return(tt.createID, tt.createErr).Maybe()
			sessionStore.On("Registration", mock.Anything, mock.Anything, mock.Anything).Return(tt.regErr).Maybe()

			ctx := context.Background()
			if tt.withOC {
				ctx = ctxWithOC(baseOC())
			}

			req := &authpb.RegistrationRequest{
				Username: tt.username,
				Password: tt.password,
				Email:    tt.email,
				Phone:    tt.phone,
			}

			resp, err := handler.Registration(ctx, req)
			requireCode(t, err, tt.wantCode)
			if tt.wantCode != codes.OK {
				requireMsg(t, err, tt.wantMsg)
			}

			if tt.wantTokens {
				if resp == nil {
					t.Fatalf("fail response is nil")
				}
				if resp.AccessToken == "" || resp.RefreshToken == "" {
					t.Errorf("fail ожидались непустые access/refresh токены")
				}
				if resp.TokenType != "Bearer" {
					t.Errorf("fail TokenType = %q, want Bearer", resp.TokenType)
				}
				if resp.ExpiresIn != int32(cm.Get().TokenConf.AccessLifeTime)*60 {
					t.Errorf("fail ExpiresIn = %d, want %d", resp.ExpiresIn, int32(cm.Get().TokenConf.AccessLifeTime)*60)
				}
			}

			assertCalls(t, tt.mustCall, tt.noCall, &userStore.Mock, &sessionStore.Mock)
		})
	}
}

// ============================================================================
// SPEC SingIn (gRPC)
// Аналог HTTP TestSignIn: handler заполняет OperationContext.UserData из
// SingInRequest и вызывает service.SingIn.
//
// Tests:
//
//	correct_by_username       - успешный вход по username+password
//	correct_by_email          - успешный вход по email+password
//	correct_by_phone          - успешный вход по phone+password
//	wrong_password            - пароль не совпадает → Unauthenticated
//	user_not_found            - пользователя нет в БД → Unauthenticated
//	empty_identifier          - не передан ни username, ни email, ни phone → InvalidArgument
//	empty_password            - пустой пароль → InvalidArgument
//	db_error                  - GetByOpt вернул generic error → Internal
//	session_registration_fail - sessionStore.Registration упал → Internal
//	missing_operation_context - нет OperationContext → Internal
//
// ============================================================================
func TestSingIn(t *testing.T) {
	cm, tu := newConfigAndTokenUtil(t)
	sp := func(s string) *string { return &s }

	username := "username"
	email := "user@example.com"
	phone := "+79991234567"
	pass := "54321"

	hashedPass, err := bcrypt.GenerateFromPassword([]byte(pass), bcrypt.DefaultCost)
	if err != nil {
		t.Fatalf("fail hash password: %v", err)
	}

	userId := uuid.NewV7()
	testUser := &domain.User{
		Id:        userId,
		UserName:  username,
		Password:  string(hashedPass),
		Email:     email,
		Phone:     phone,
		CreatedAt: time.Now(),
	}

	type signInCase struct {
		comm       string
		username   *string
		email      *string
		phone      *string
		password   string
		withOC     bool
		user       *domain.User
		getErr     error
		regErr     error
		wantCode   codes.Code
		wantMsg    string
		wantTokens bool
		mustCall   []string
		noCall     []string
	}

	invalidCredsMsg := "Invalid username or password."

	table := map[string]signInCase{
		"correct_by_username": {
			comm:       "успешный вход по username+password",
			username:   sp(username),
			password:   pass,
			withOC:     true,
			user:       testUser,
			wantTokens: true,
			mustCall:   []string{"GetByOpt", "Registration"},
		},
		"correct_by_email": {
			comm:       "успешный вход по email+password",
			email:      sp(email),
			password:   pass,
			withOC:     true,
			user:       testUser,
			wantTokens: true,
			mustCall:   []string{"GetByOpt", "Registration"},
		},
		"correct_by_phone": {
			comm:       "успешный вход по phone+password",
			phone:      sp(phone),
			password:   pass,
			withOC:     true,
			user:       testUser,
			wantTokens: true,
			mustCall:   []string{"GetByOpt", "Registration"},
		},
		"wrong_password": {
			comm:     "пароль не совпадает",
			username: sp(username),
			password: "definitely-wrong-password",
			withOC:   true,
			user:     testUser,
			wantCode: codes.Unauthenticated,
			wantMsg:  invalidCredsMsg,
			mustCall: []string{"GetByOpt"},
			noCall:   []string{"Registration"},
		},
		"user_not_found": {
			comm:     "пользователь не найден в БД",
			username: sp("ghost-user"),
			password: pass,
			withOC:   true,
			getErr:   postgres.ErrUserDontExist,
			wantCode: codes.Unauthenticated,
			wantMsg:  invalidCredsMsg,
			mustCall: []string{"GetByOpt"},
			noCall:   []string{"Registration"},
		},
		"empty_identifier": {
			comm:     "не передан ни username, ни email, ни phone",
			password: pass,
			withOC:   true,
			wantCode: codes.InvalidArgument,
			wantMsg:  "Username and password are required.",
			noCall:   []string{"GetByOpt", "Registration"},
		},
		"empty_password": {
			comm:     "пустой пароль",
			username: sp(username),
			password: "",
			withOC:   true,
			wantCode: codes.InvalidArgument,
			wantMsg:  "Username and password are required.",
			noCall:   []string{"GetByOpt", "Registration"},
		},
		"db_error": {
			comm:     "GetByOpt вернул generic error",
			username: sp(username),
			password: pass,
			withOC:   true,
			getErr:   errors.New("db connection reset"),
			wantCode: codes.Internal,
			wantMsg:  domain.ErrInternalServerError.Message,
			mustCall: []string{"GetByOpt"},
			noCall:   []string{"Registration"},
		},
		"session_registration_fail": {
			comm:     "sessionStore.Registration упал",
			username: sp(username),
			password: pass,
			withOC:   true,
			user:     testUser,
			regErr:   errors.New("redis unavailable"),
			wantCode: codes.Internal,
			wantMsg:  domain.ErrInternalServerError.Message,
			mustCall: []string{"GetByOpt", "Registration"},
		},
		"missing_operation_context": {
			comm:     "нет OperationContext",
			username: sp(username),
			password: pass,
			withOC:   false,
			wantCode: codes.Internal,
			wantMsg:  domain.ErrInternalServerError.Message,
			noCall:   []string{"GetByOpt", "Registration"},
		},
	}

	for name, tt := range table {
		t.Run(name, func(t *testing.T) {
			userStore, _, sessionStore, handler := newHandlerForTest(t, cm, tu)

			userStore.On("GetByOpt", mock.Anything, mock.Anything).Return(tt.user, tt.getErr).Maybe()
			sessionStore.On("Registration", mock.Anything, mock.Anything, mock.Anything).Return(tt.regErr).Maybe()

			ctx := context.Background()
			if tt.withOC {
				ctx = ctxWithOC(baseOC())
			}

			req := &authpb.SingInRequest{
				Username: tt.username,
				Password: tt.password,
				Email:    tt.email,
				Phone:    tt.phone,
			}

			resp, err := handler.SingIn(ctx, req)
			requireCode(t, err, tt.wantCode)
			if tt.wantCode != codes.OK {
				requireMsg(t, err, tt.wantMsg)
			}

			if tt.wantTokens {
				if resp == nil {
					t.Fatalf("fail response is nil")
				}
				if resp.AccessToken == "" || resp.RefreshToken == "" {
					t.Errorf("fail ожидались непустые access/refresh токены")
				}
				if resp.TokenType != "Bearer" {
					t.Errorf("fail TokenType = %q, want Bearer", resp.TokenType)
				}
			}

			assertCalls(t, tt.mustCall, tt.noCall, &userStore.Mock, &sessionStore.Mock)
		})
	}
}

// ============================================================================
// SPEC GetUserData (gRPC)
// Аналог HTTP TestGetUserData: handler берёт UserId из OperationContext
// (его заполнил CheckAuth interceptor) и вызывает service.GetUserData.
//
// Tests:
//
//	correct_cache_hit           - кеш отдал активного юзера → БД не дёргается
//	correct_db_fallback         - кеш промах → GetByID → Set
//	cache_error_fallback_to_db  - кеш вернул ошибку → fallback в БД
//	set_cache_error_best_effort - Set в кеш упал → всё равно успех
//	user_deleted_in_cache       - кеш отдал IsDeleted=true → NotFound
//	user_deleted_in_db          - БД IsDeleted=true → NotFound, Set не вызывается
//	user_not_found_in_db        - БД ErrUserDontExist → NotFound
//	db_error                    - БД generic error → Internal
//	missing_operation_context   - нет OperationContext → Internal
//
// ============================================================================
func TestGetUserData(t *testing.T) {
	cm, tu := newConfigAndTokenUtil(t)

	userId := uuid.NewV7()
	createdAt := time.Date(2024, 1, 1, 12, 0, 0, 0, time.UTC)

	activeUser := &domain.User{
		Id:        userId,
		UserName:  "testuser",
		Email:     "user@example.com",
		Phone:     "+79991234567",
		CreatedAt: createdAt,
		IsDeleted: false,
	}
	deletedUser := &domain.User{
		Id:        userId,
		UserName:  "testuser",
		Email:     "user@example.com",
		Phone:     "+79991234567",
		CreatedAt: createdAt,
		IsDeleted: true,
	}

	type getCase struct {
		comm      string
		withOC    bool
		cacheUser *domain.User
		cacheErr  error
		dbUser    *domain.User
		dbErr     error
		setErr    error
		wantCode  codes.Code
		wantMsg   string
		wantUser  *domain.User
		mustCall  []string
		noCall    []string
	}

	table := map[string]getCase{
		"correct_cache_hit": {
			comm:      "кеш отдал активного юзера",
			withOC:    true,
			cacheUser: activeUser,
			wantUser:  activeUser,
			mustCall:  []string{"Get"},
			noCall:    []string{"GetByID", "Set"},
		},
		"correct_db_fallback": {
			comm:     "кеш промах → GetByID → Set",
			withOC:   true,
			cacheErr: nil,
			dbUser:   activeUser,
			wantUser: activeUser,
			mustCall: []string{"Get", "GetByID", "Set"},
		},
		"cache_error_fallback_to_db": {
			comm:     "кеш вернул ошибку → fallback в БД",
			withOC:   true,
			cacheErr: errors.New("redis unavailable"),
			dbUser:   activeUser,
			wantUser: activeUser,
			mustCall: []string{"Get", "GetByID", "Set"},
		},
		"set_cache_error_best_effort": {
			comm:     "Set в кеш упал, но ответ успешный",
			withOC:   true,
			dbUser:   activeUser,
			setErr:   errors.New("redis write failed"),
			wantUser: activeUser,
			mustCall: []string{"Get", "GetByID", "Set"},
		},
		"user_deleted_in_cache": {
			comm:      "кеш отдал IsDeleted=true",
			withOC:    true,
			cacheUser: deletedUser,
			wantCode:  codes.NotFound,
			wantMsg:   domain.ErrUserNotFound.Message,
			mustCall:  []string{"Get"},
			noCall:    []string{"GetByID", "Set"},
		},
		"user_deleted_in_db": {
			comm:     "БД IsDeleted=true",
			withOC:   true,
			dbUser:   deletedUser,
			wantCode: codes.NotFound,
			wantMsg:  domain.ErrUserNotFound.Message,
			mustCall: []string{"Get", "GetByID"},
			noCall:   []string{"Set"},
		},
		"user_not_found_in_db": {
			comm:     "БД ErrUserDontExist",
			withOC:   true,
			dbErr:    postgres.ErrUserDontExist,
			wantCode: codes.NotFound,
			wantMsg:  domain.ErrUserNotFound.Message,
			mustCall: []string{"Get", "GetByID"},
			noCall:   []string{"Set"},
		},
		"db_error": {
			comm:     "БД generic error",
			withOC:   true,
			dbErr:    errors.New("db connection reset"),
			wantCode: codes.Internal,
			wantMsg:  domain.ErrInternalServerError.Message,
			mustCall: []string{"Get", "GetByID"},
			noCall:   []string{"Set"},
		},
		"missing_operation_context": {
			comm:     "нет OperationContext",
			withOC:   false,
			wantCode: codes.Internal,
			wantMsg:  domain.ErrInternalServerError.Message,
			noCall:   []string{"Get", "GetByID", "Set"},
		},
	}

	for name, tt := range table {
		t.Run(name, func(t *testing.T) {
			userStore, userCache, _, handler := newHandlerForTest(t, cm, tu)

			userCache.On("Get", mock.Anything, userId).Return(tt.cacheUser, tt.cacheErr).Maybe()
			userStore.On("GetByID", mock.Anything, userId).Return(tt.dbUser, tt.dbErr).Maybe()
			userCache.On("Set", mock.Anything, mock.Anything).Return(tt.setErr).Maybe()

			ctx := context.Background()
			if tt.withOC {
				oc := baseOC()
				oc.UserId = userId
				oc.Hexid = "hexid"
				ctx = ctxWithOC(oc)
			}

			resp, err := handler.GetUserData(ctx, &emptypb.Empty{})
			requireCode(t, err, tt.wantCode)
			if tt.wantCode != codes.OK {
				requireMsg(t, err, tt.wantMsg)
			}

			if tt.wantUser != nil {
				if resp == nil {
					t.Fatalf("fail response is nil")
				}
				if resp.Username == nil || *resp.Username != tt.wantUser.UserName {
					t.Errorf("fail Username = %v, want %q", resp.Username, tt.wantUser.UserName)
				}
				if resp.Email == nil || *resp.Email != tt.wantUser.Email {
					t.Errorf("fail Email = %v, want %q", resp.Email, tt.wantUser.Email)
				}
				if resp.Phone == nil || *resp.Phone != tt.wantUser.Phone {
					t.Errorf("fail Phone = %v, want %q", resp.Phone, tt.wantUser.Phone)
				}
				if resp.CreatedAt != tt.wantUser.CreatedAt.Unix() {
					t.Errorf("fail CreatedAt = %d, want %d", resp.CreatedAt, tt.wantUser.CreatedAt.Unix())
				}
			}

			assertCalls(t, tt.mustCall, tt.noCall, &userStore.Mock, &userCache.Mock)
		})
	}
}

// ============================================================================
// SPEC UpdateUserData (gRPC)
// Аналог HTTP TestUpdateUserData, но null в proto3 optional представлен
// указателем: nil — поле не передано, "" — переданное пустое значение.
//
// Tests:
//
//	update_username_only      - только username → Update + cache Update
//	update_email_only         - только email
//	update_phone_only         - только phone
//	update_all_fields         - все три поля
//	update_empty_email        - email = "" → очистка (Valid=false)
//	update_empty_phone        - phone = "" → очистка (Valid=false)
//	update_mixed              - часть пустая, часть со значениями
//	update_empty_username     - username = "" → InvalidArgument
//	update_empty_body         - все поля nil → InvalidArgument, Update не вызывается
//	duplicate_email           - email занят → AlreadyExists
//	duplicate_phone           - phone занят → AlreadyExists
//	db_error_on_update        - userStore.Update generic error → Internal
//	cache_update_error_best_effort - ошибка cache Update не ломает ответ
//	missing_operation_context - нет OperationContext → Internal
//
// ============================================================================
func TestUpdateUserData(t *testing.T) {
	cm, tu := newConfigAndTokenUtil(t)
	sp := func(s string) *string { return &s }

	userId := uuid.NewV7()

	dup := func(field string) error {
		e := postgres.ErrUserAlreadyExists.Clone()
		e.Fields = append(e.Fields, field)
		return e
	}

	type updateCase struct {
		comm            string
		withOC          bool
		username        *string
		email           *string
		phone           *string
		updateErr       error
		cacheErr        error
		wantCode        codes.Code
		wantMsg         string
		wantDBUpdate    bool
		wantCacheUpdate bool
	}

	table := map[string]updateCase{
		"update_username_only": {
			comm:            "обновление только username",
			withOC:          true,
			username:        sp("new_username"),
			wantDBUpdate:    true,
			wantCacheUpdate: true,
		},
		"update_email_only": {
			comm:            "обновление только email",
			withOC:          true,
			email:           sp("new_email@example.com"),
			wantDBUpdate:    true,
			wantCacheUpdate: true,
		},
		"update_phone_only": {
			comm:            "обновление только phone",
			withOC:          true,
			phone:           sp("+79991234567"),
			wantDBUpdate:    true,
			wantCacheUpdate: true,
		},
		"update_all_fields": {
			comm:            "обновление всех полей",
			withOC:          true,
			username:        sp("new_username"),
			email:           sp("new_email@example.com"),
			phone:           sp("+79991234567"),
			wantDBUpdate:    true,
			wantCacheUpdate: true,
		},
		"update_empty_email": {
			comm:            "email = пустая строка → очистка",
			withOC:          true,
			email:           sp(""),
			wantDBUpdate:    true,
			wantCacheUpdate: true,
		},
		"update_empty_phone": {
			comm:            "phone = пустая строка → очистка",
			withOC:          true,
			phone:           sp(""),
			wantDBUpdate:    true,
			wantCacheUpdate: true,
		},
		"update_mixed": {
			comm:            "часть пустая, часть со значениями",
			withOC:          true,
			username:        sp("new_username"),
			email:           sp(""),
			phone:           sp("+79991234567"),
			wantDBUpdate:    true,
			wantCacheUpdate: true,
		},
		"update_empty_username": {
			comm:     "username = пустая строка → ошибка валидации",
			withOC:   true,
			username: sp(""),
			wantCode: codes.InvalidArgument,
			wantMsg:  domain.ErrValidationUsernameRequired.Message,
		},
		"update_empty_body": {
			comm:     "все поля nil",
			withOC:   true,
			wantCode: codes.InvalidArgument,
			wantMsg:  domain.ErrInvalidBodyFields.Message,
		},
		"duplicate_email": {
			comm:            "email уже занят",
			withOC:          true,
			email:           sp("someone_else@example.com"),
			updateErr:       dup("email"),
			wantCode:        codes.AlreadyExists,
			wantMsg:         domain.ErrConflictEmail.Message,
			wantDBUpdate:    true,
			wantCacheUpdate: false,
		},
		"duplicate_phone": {
			comm:            "phone уже занят",
			withOC:          true,
			phone:           sp("+79999999999"),
			updateErr:       dup("phone"),
			wantCode:        codes.AlreadyExists,
			wantMsg:         domain.ErrConflictPhone.Message,
			wantDBUpdate:    true,
			wantCacheUpdate: false,
		},
		"db_error_on_update": {
			comm:            "userStore.Update generic error",
			withOC:          true,
			username:        sp("new_username"),
			updateErr:       errors.New("connection reset"),
			wantCode:        codes.Internal,
			wantMsg:         domain.ErrInternalServerError.Message,
			wantDBUpdate:    true,
			wantCacheUpdate: false,
		},
		"cache_update_error_best_effort": {
			comm:            "ошибка cache Update не ломает ответ",
			withOC:          true,
			username:        sp("new_username"),
			cacheErr:        errors.New("redis unavailable"),
			wantDBUpdate:    true,
			wantCacheUpdate: true,
		},
		"missing_operation_context": {
			comm:     "нет OperationContext",
			withOC:   false,
			username: sp("new_username"),
			wantCode: codes.Internal,
			wantMsg:  domain.ErrInternalServerError.Message,
		},
	}

	for name, tt := range table {
		t.Run(name, func(t *testing.T) {
			userStore, userCache, _, handler := newHandlerForTest(t, cm, tu)

			userStore.On("Update", mock.Anything, userId, mock.Anything).Return(tt.updateErr).Maybe()
			userCache.On("Update", mock.Anything, userId, mock.Anything).Return(tt.cacheErr).Maybe()

			ctx := context.Background()
			if tt.withOC {
				oc := baseOC()
				oc.UserId = userId
				oc.Hexid = "hexid"
				ctx = ctxWithOC(oc)
			}

			req := &authpb.UpdateUserDataRequest{
				Username: tt.username,
				Email:    tt.email,
				Phone:    tt.phone,
			}

			resp, err := handler.UpdateUserData(ctx, req)
			requireCode(t, err, tt.wantCode)
			if tt.wantCode != codes.OK {
				requireMsg(t, err, tt.wantMsg)
			} else if resp == nil {
				t.Fatalf("fail response is nil")
			}

			wantDBUpdate := 0
			if tt.wantDBUpdate {
				wantDBUpdate = 1
			}
			userStore.AssertNumberOfCalls(t, "Update", wantDBUpdate)

			wantCacheUpdate := 0
			if tt.wantCacheUpdate {
				wantCacheUpdate = 1
			}
			userCache.AssertNumberOfCalls(t, "Update", wantCacheUpdate)
		})
	}
}

// ============================================================================
// SPEC DeleteUser (gRPC)
// Аналог HTTP TestDeleteUser: UserId берётся из OperationContext.
//
// Tests:
//
//	correct_request      - Delete → Del → DeleteAll → успех
//	db_error             - Delete вернул ошибку → Internal
//	cache_del_error      - Del вернул ошибку → Internal
//	session_delete_error - DeleteAll упал, но ответ успешный (best effort)
//	missing_operation_context - нет OperationContext → Internal
//
// ============================================================================
func TestDeleteUser(t *testing.T) {
	cm, tu := newConfigAndTokenUtil(t)

	userId := uuid.NewV7()

	type deleteCase struct {
		comm         string
		withOC       bool
		deleteErr    error
		delErr       error
		deleteAllErr error
		wantCode     codes.Code
		wantMsg      string
		mustCall     []string
		noCall       []string
	}

	table := map[string]deleteCase{
		"correct_request": {
			comm:     "успешное удаление",
			withOC:   true,
			mustCall: []string{"Delete", "Del", "DeleteAll"},
		},
		"db_error": {
			comm:      "userStore.Delete вернул ошибку",
			withOC:    true,
			deleteErr: errors.New("db connection reset"),
			wantCode:  codes.Internal,
			wantMsg:   domain.ErrInternalServerError.Message,
			mustCall:  []string{"Delete"},
			noCall:    []string{"Del", "DeleteAll"},
		},
		"cache_del_error": {
			comm:     "userCache.Del вернул ошибку",
			withOC:   true,
			delErr:   errors.New("redis unavailable"),
			wantCode: codes.Internal,
			wantMsg:  domain.ErrInternalServerError.Message,
			mustCall: []string{"Delete", "Del"},
			noCall:   []string{"DeleteAll"},
		},
		"session_delete_error": {
			comm:         "sessionStore.DeleteAll упал, ответ успешный",
			withOC:       true,
			deleteAllErr: errors.New("redis unavailable"),
			mustCall:     []string{"Delete", "Del", "DeleteAll"},
		},
		"missing_operation_context": {
			comm:     "нет OperationContext",
			withOC:   false,
			wantCode: codes.Internal,
			wantMsg:  domain.ErrInternalServerError.Message,
			noCall:   []string{"Delete", "Del", "DeleteAll"},
		},
	}

	for name, tt := range table {
		t.Run(name, func(t *testing.T) {
			userStore, userCache, sessionStore, handler := newHandlerForTest(t, cm, tu)

			userStore.On("Delete", mock.Anything, userId).Return(tt.deleteErr).Maybe()
			userCache.On("Del", mock.Anything, userId).Return(tt.delErr).Maybe()
			sessionStore.On("DeleteAll", mock.Anything, userId).Return(tt.deleteAllErr).Maybe()

			ctx := context.Background()
			if tt.withOC {
				oc := baseOC()
				oc.UserId = userId
				oc.Hexid = "hexid"
				ctx = ctxWithOC(oc)
			}

			resp, err := handler.DeleteUser(ctx, &emptypb.Empty{})
			requireCode(t, err, tt.wantCode)
			if tt.wantCode != codes.OK {
				requireMsg(t, err, tt.wantMsg)
			} else if resp == nil {
				t.Fatalf("fail response is nil")
			}

			assertCalls(t, tt.mustCall, tt.noCall, &userStore.Mock, &userCache.Mock, &sessionStore.Mock)
		})
	}
}

// ============================================================================
// SPEC Logout (gRPC)
// Аналог HTTP TestLogout: service.Logout возвращает (bool, error).
// В gRPC оба успешных исхода (сессия удалена / уже отсутствует) дают Empty.
//
// Tests:
//
//	correct_logout    - DeleteByRefresh успешен → Empty
//	session_not_found - DeleteByRefresh ErrNotFound → Empty (не ошибка)
//	redis_error       - DeleteByRefresh generic error → Internal
//	missing_operation_context - нет OperationContext → Internal
//
// ============================================================================
func TestLogout(t *testing.T) {
	cm, tu := newConfigAndTokenUtil(t)

	userId := uuid.NewV7()
	familyId := uuid.NewV7()

	type logoutCase struct {
		comm      string
		withOC    bool
		deleteErr error
		wantCode  codes.Code
		wantMsg   string
		mustCall  []string
		noCall    []string
	}

	table := map[string]logoutCase{
		"correct_logout": {
			comm:     "сессия найдена и удалена",
			withOC:   true,
			mustCall: []string{"DeleteByRefresh"},
		},
		"session_not_found": {
			comm:      "сессия уже отсутствует (ErrNotFound)",
			withOC:    true,
			deleteErr: custerr.ErrNotFound,
			mustCall:  []string{"DeleteByRefresh"},
		},
		"redis_error": {
			comm:      "DeleteByRefresh вернул ошибку Redis",
			withOC:    true,
			deleteErr: errors.New("connection refused"),
			wantCode:  codes.Internal,
			wantMsg:   domain.ErrInternalServerError.Message,
			mustCall:  []string{"DeleteByRefresh"},
		},
		"missing_operation_context": {
			comm:     "нет OperationContext",
			withOC:   false,
			wantCode: codes.Internal,
			wantMsg:  domain.ErrInternalServerError.Message,
			noCall:   []string{"DeleteByRefresh"},
		},
	}

	for name, tt := range table {
		t.Run(name, func(t *testing.T) {
			_, _, sessionStore, handler := newHandlerForTest(t, cm, tu)

			sessionStore.On("DeleteByRefresh", mock.Anything, userId, familyId).Return(tt.deleteErr).Maybe()

			ctx := context.Background()
			if tt.withOC {
				oc := baseOC()
				oc.UserId = userId
				oc.FamilyId = familyId
				oc.Hexid = "hexid"
				ctx = ctxWithOC(oc)
			}

			resp, err := handler.Logout(ctx, &emptypb.Empty{})
			requireCode(t, err, tt.wantCode)
			if tt.wantCode != codes.OK {
				requireMsg(t, err, tt.wantMsg)
			} else if resp == nil {
				t.Fatalf("fail response is nil")
			}

			assertCalls(t, tt.mustCall, tt.noCall, &sessionStore.Mock)
		})
	}
}

// ============================================================================
// SPEC LogoutAll (gRPC)
// Аналог HTTP TestLogoutAll: удаление всех сессий по UserId.
//
// Tests:
//
//	correct_logout_all - DeleteAll успешен → Empty
//	redis_error        - DeleteAll вернул ошибку → Internal
//	missing_operation_context - нет OperationContext → Internal
//
// ============================================================================
func TestLogoutAll(t *testing.T) {
	cm, tu := newConfigAndTokenUtil(t)

	userId := uuid.NewV7()

	type logoutAllCase struct {
		comm         string
		withOC       bool
		deleteAllErr error
		wantCode     codes.Code
		wantMsg      string
		mustCall     []string
		noCall       []string
	}

	table := map[string]logoutAllCase{
		"correct_logout_all": {
			comm:     "все сессии удалены",
			withOC:   true,
			mustCall: []string{"DeleteAll"},
		},
		"redis_error": {
			comm:         "DeleteAll вернул ошибку Redis",
			withOC:       true,
			deleteAllErr: errors.New("connection refused"),
			wantCode:     codes.Internal,
			wantMsg:      domain.ErrInternalServerError.Message,
			mustCall:     []string{"DeleteAll"},
		},
		"missing_operation_context": {
			comm:     "нет OperationContext",
			withOC:   false,
			wantCode: codes.Internal,
			wantMsg:  domain.ErrInternalServerError.Message,
			noCall:   []string{"DeleteAll"},
		},
	}

	for name, tt := range table {
		t.Run(name, func(t *testing.T) {
			_, _, sessionStore, handler := newHandlerForTest(t, cm, tu)

			sessionStore.On("DeleteAll", mock.Anything, userId).Return(tt.deleteAllErr).Maybe()

			ctx := context.Background()
			if tt.withOC {
				oc := baseOC()
				oc.UserId = userId
				oc.Hexid = "hexid"
				ctx = ctxWithOC(oc)
			}

			resp, err := handler.LogoutAll(ctx, &emptypb.Empty{})
			requireCode(t, err, tt.wantCode)
			if tt.wantCode != codes.OK {
				requireMsg(t, err, tt.wantMsg)
			} else if resp == nil {
				t.Fatalf("fail response is nil")
			}

			assertCalls(t, tt.mustCall, tt.noCall, &sessionStore.Mock)
		})
	}
}

// ============================================================================
// SPEC UpdateRefreshToken (gRPC)
// Аналог HTTP TestUpdateRefreshToken (без grant_type — в gRPC его нет).
//
// Tests:
//
//	correct_create_window        - окна нет → токены сгенерированы и окно создано
//	correct_get_from_window      - токены получены из окна
//	session_context_mismatch     - DeviceId/Agent не совпали с сессией → Unauthenticated
//	window_closed                - CreateGracePeriodic ErrSuspiciousRefreshRate → Unauthenticated
//	old_version                  - версия сессии новее → Unauthenticated
//	refresh_expired              - refresh токен истёк → Unauthenticated
//	get_periodic_bad_data        - GetFromGracePeriodic ErrBadData → Internal
//	get_periodic_ver_miss_data   - GetFromGracePeriodic ErrGracePeriodicVersionMiss → Internal
//	empty_refresh_token          - пустой refresh токен → InvalidArgument
//	missing_operation_context    - нет OperationContext → Internal
//
// ============================================================================
func TestUpdateRefreshToken(t *testing.T) {
	cm, tu := newConfigAndTokenUtil(t)

	userId := uuid.NewV7()
	familyId := uuid.NewV7()
	deviceId := "12345"
	agent := "chrome win 10"

	_, refresh1, err := tu.GeneratePairToken(userId, familyId, deviceId, agent, "")
	if err != nil {
		t.Fatalf("fail generate pair token: %v", err)
	}
	accessNew, refreshNew, err := tu.GeneratePairToken(userId, familyId, deviceId, agent, "")
	if err != nil {
		t.Fatalf("fail generate pair token: %v", err)
	}

	expiredClaims := &tokens.RefreshToken{
		UserId:    userId,
		FamilyId:  familyId,
		TokenType: tokens.RefreshTokenType,
		Version:   tokens.FirstVersion,
		RegisteredClaims: jwt.RegisteredClaims{
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(-time.Hour)),
			IssuedAt:  jwt.NewNumericDate(time.Now().Add(-2 * time.Hour)),
			Issuer:    tokens.Issuer,
			Subject:   userId.String(),
			ID:        uuid.New().String(),
		},
	}
	expiredRefresh, err := jwt.NewWithClaims(jwt.SigningMethodHS256, expiredClaims).
		SignedString(cm.Get().TokenConf.RefreshBt)
	if err != nil {
		t.Fatalf("fail sign expired refresh token: %v", err)
	}

	newSession := func(version string) *domain.Session {
		return &domain.Session{
			UserId:     userId,
			DeviceId:   deviceId,
			Agent:      agent,
			Ip:         "1.1.1.1",
			Version:    version,
			CreatedAt:  time.Now(),
			LastUpdate: time.Now(),
		}
	}

	type refreshCase struct {
		comm         string
		withOC       bool
		ocDeviceId   string
		refresh      string
		session      *domain.Session
		sessionErr   error
		deleteErr    error
		graceAccess  string
		graceRefresh string
		graceErr     error
		createErr    error
		wantCode     codes.Code
		wantMsg      string
		wantAccess   string
		wantRefresh  string
		wantAnyToken bool
		mustCall     []string
		noCall       []string
	}

	table := map[string]refreshCase{
		"correct_create_window": {
			comm:         "окна нет — генерируем токены и создаём окно",
			withOC:       true,
			refresh:      refresh1,
			session:      newSession(tokens.FirstVersion),
			graceErr:     custerr.ErrGracePeriodicNoExists,
			wantAnyToken: true,
			mustCall:     []string{"GetSessionByFamilyId", "GetFromGracePeriodic", "CreateGracePeriodic"},
		},
		"correct_get_from_window": {
			comm:         "токены получены из окна",
			withOC:       true,
			refresh:      refresh1,
			session:      newSession(tokens.FirstVersion),
			graceAccess:  accessNew,
			graceRefresh: refreshNew,
			wantAccess:   accessNew,
			wantRefresh:  refreshNew,
			mustCall:     []string{"GetSessionByFamilyId", "GetFromGracePeriodic"},
			noCall:       []string{"CreateGracePeriodic", "DeleteByRefresh"},
		},
		"session_context_mismatch": {
			comm:       "DeviceId запроса не совпал с сессией",
			withOC:     true,
			ocDeviceId: "different-device",
			refresh:    refresh1,
			session:    newSession(tokens.FirstVersion),
			wantCode:   codes.Unauthenticated,
			wantMsg:    domain.ErrSessionContextMismatch.Message,
			mustCall:   []string{"GetSessionByFamilyId", "DeleteByRefresh"},
			noCall:     []string{"GetFromGracePeriodic", "CreateGracePeriodic"},
		},
		"window_closed": {
			comm:      "CreateGracePeriodic вернул ErrSuspiciousRefreshRate",
			withOC:    true,
			refresh:   refresh1,
			session:   newSession(tokens.FirstVersion),
			graceErr:  custerr.ErrGracePeriodicNoExists,
			createErr: custerr.ErrSuspiciousRefreshRate,
			wantCode:  codes.Unauthenticated,
			wantMsg:   domain.ErrTokenReuseDetected.Message,
			mustCall:  []string{"GetSessionByFamilyId", "GetFromGracePeriodic", "CreateGracePeriodic", "DeleteByRefresh"},
		},
		"old_version": {
			comm:     "версия сессии новее версии токена",
			withOC:   true,
			refresh:  refresh1,
			session:  newSession("jwt-10"),
			wantCode: codes.Unauthenticated,
			wantMsg:  domain.ErrTokenReuseDetected.Message,
			mustCall: []string{"GetSessionByFamilyId", "DeleteByRefresh"},
			noCall:   []string{"GetFromGracePeriodic", "CreateGracePeriodic"},
		},
		"refresh_expired": {
			comm:     "refresh токен истёк",
			withOC:   true,
			refresh:  expiredRefresh,
			wantCode: codes.Unauthenticated,
			wantMsg:  domain.ErrTokenExpiredHandler.Message,
			noCall:   []string{"GetSessionByFamilyId", "DeleteByRefresh", "GetFromGracePeriodic", "CreateGracePeriodic"},
		},
		"get_periodic_bad_data": {
			comm:     "GetFromGracePeriodic вернул ErrBadData",
			withOC:   true,
			refresh:  refresh1,
			session:  newSession(tokens.FirstVersion),
			graceErr: custerr.ErrBadData,
			wantCode: codes.Internal,
			wantMsg:  domain.ErrInternalServerError.Message,
			mustCall: []string{"GetSessionByFamilyId", "GetFromGracePeriodic"},
			noCall:   []string{"CreateGracePeriodic", "DeleteByRefresh"},
		},
		"get_periodic_ver_miss_data": {
			comm:     "GetFromGracePeriodic вернул ErrGracePeriodicVersionMiss",
			withOC:   true,
			refresh:  refresh1,
			session:  newSession(tokens.FirstVersion),
			graceErr: custerr.ErrGracePeriodicVersionMiss,
			wantCode: codes.Internal,
			wantMsg:  domain.ErrInternalServerError.Message,
			mustCall: []string{"GetSessionByFamilyId", "GetFromGracePeriodic"},
			noCall:   []string{"CreateGracePeriodic", "DeleteByRefresh"},
		},
		"empty_refresh_token": {
			comm:     "пустой refresh токен",
			withOC:   true,
			refresh:  "",
			wantCode: codes.InvalidArgument,
			wantMsg:  domain.ErrRefreshTokenRequired.Message,
			noCall:   []string{"GetSessionByFamilyId", "DeleteByRefresh", "GetFromGracePeriodic", "CreateGracePeriodic"},
		},
		"missing_operation_context": {
			comm:     "нет OperationContext",
			withOC:   false,
			refresh:  refresh1,
			wantCode: codes.Internal,
			wantMsg:  domain.ErrInternalServerError.Message,
			noCall:   []string{"GetSessionByFamilyId", "DeleteByRefresh", "GetFromGracePeriodic", "CreateGracePeriodic"},
		},
	}

	for name, tt := range table {
		t.Run(name, func(t *testing.T) {
			_, _, sessionStore, handler := newHandlerForTest(t, cm, tu)

			sessionStore.On("GetSessionByFamilyId", mock.Anything, mock.Anything, mock.Anything).
				Return(tt.session, tt.sessionErr).Maybe()
			sessionStore.On("DeleteByRefresh", mock.Anything, mock.Anything, mock.Anything).
				Return(tt.deleteErr).Maybe()
			sessionStore.On("GetFromGracePeriodic", mock.Anything, mock.Anything, mock.Anything, mock.Anything).
				Return(tt.graceAccess, tt.graceRefresh, tt.graceErr).Maybe()
			sessionStore.On("CreateGracePeriodic", mock.Anything, mock.Anything, mock.Anything, mock.Anything).
				Return(tt.createErr).Maybe()

			ctx := context.Background()
			if tt.withOC {
				oc := baseOC()
				oc.UserId = userId
				oc.FamilyId = familyId
				oc.Hexid = "hexid"
				if tt.ocDeviceId != "" {
					oc.DeviceId = tt.ocDeviceId
				}
				ctx = ctxWithOC(oc)
			}

			req := &authpb.RefreshTokenRequest{RefreshToken: tt.refresh}

			resp, err := handler.UpdateRefreshToken(ctx, req)
			requireCode(t, err, tt.wantCode)
			if tt.wantCode != codes.OK {
				requireMsg(t, err, tt.wantMsg)
			}

			if tt.wantCode == codes.OK {
				if resp == nil {
					t.Fatalf("fail response is nil")
				}
				if tt.wantAnyToken {
					if resp.AccessToken == "" || resp.RefreshToken == "" {
						t.Errorf("fail ожидались непустые access/refresh токены")
					}
				}
				if tt.wantAccess != "" && resp.AccessToken != tt.wantAccess {
					t.Errorf("fail AccessToken = %q, want %q", resp.AccessToken, tt.wantAccess)
				}
				if tt.wantRefresh != "" && resp.RefreshToken != tt.wantRefresh {
					t.Errorf("fail RefreshToken = %q, want %q", resp.RefreshToken, tt.wantRefresh)
				}
				if resp.TokenType != "Bearer" {
					t.Errorf("fail TokenType = %q, want Bearer", resp.TokenType)
				}
				if resp.ExpiresIn != int32(cm.Get().TokenConf.AccessLifeTime)*60 {
					t.Errorf("fail ExpiresIn = %d, want %d", resp.ExpiresIn, int32(cm.Get().TokenConf.AccessLifeTime)*60)
				}
			}

			assertCalls(t, tt.mustCall, tt.noCall, &sessionStore.Mock)
		})
	}
}
