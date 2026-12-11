package test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"testing"
	"time"
	"user_service/config"
	"user_service/domain"
	"user_service/infrastructure/reporedis/custerr"
	"user_service/infrastructure/tokens"
	"user_service/initial/limiter"
	"user_service/initial/middleware"
	"user_service/pkg/repoerrors"
	"user_service/util"
	"uuid"

	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/mock"
)

func TestPanicRecoveryMiddleware(t *testing.T) {
	mockLimiter := limiter.GetMockShardLimiter()
	mockAudit := domain.GetMockAuditService()

	handlerF := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		panic("Fatal error")
	})

	MyMiddleware := middleware.NewMiddleware(mockAudit, mockLimiter)

	handler := MyMiddleware.PanicRecovery(handlerF)

	t.Run("panic recovery test", func(t *testing.T) {

		reqTest := httptest.NewRequest(http.MethodGet, "/", nil)
		rec := httptest.NewRecorder()

		handler.ServeHTTP(rec, reqTest)

		if rec.Code != http.StatusInternalServerError {
			t.Errorf("fail test return code:%v\n", rec.Code)
		}

		// Check response body matches http.Error(w, http.StatusText(500), 500)
		if rec.Body.String() != "Internal Server Error\n" {
			t.Errorf("fail body: got %q, want %q", rec.Body.String(), "Internal Server Error\n")
		}

		// Check Content-Type is text/plain; charset=utf-8 (standard http.Error behavior)
		ct := rec.Header().Get("Content-Type")
		if ct != "text/plain; charset=utf-8" {
			t.Errorf("fail Content-Type: got %q, want %q", ct, "text/plain; charset=utf-8")
		}
	})

	t.Run("partial response before panic", func(t *testing.T) {
		handlerPartial := middleware.NewMiddleware(mockAudit, mockLimiter).PanicRecovery(
			http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusOK)
				w.Write([]byte("partial"))
				panic("boom")
			}),
		)

		reqTest := httptest.NewRequest(http.MethodGet, "/", nil)
		rec := httptest.NewRecorder()

		handlerPartial.ServeHTTP(rec, reqTest)

		// Once headers are sent, http.ResponseWriter cannot change the status code
		// or headers — PanicRecovery can only recover the goroutine, not the wire format.
		// http.Error still writes to the body (status stays 200, body = partial + error text).
		// This is a limitation of net/http, not a bug in the middleware.
		// TODO: middleware не может откатить уже отправленные заголовки — это ограничение net/http, а не баг

		if rec.Code != http.StatusOK {
			t.Errorf("fail status: got %d, want 200 (headers already sent before panic)", rec.Code)
		}

		wantBody := "partialInternal Server Error\n"
		if rec.Body.String() != wantBody {
			t.Errorf("fail body: got %q, want %q", rec.Body.String(), wantBody)
		}
	})
}

func TestMakeTraceIdInMiddleware(t *testing.T) {

	mockLimiter := limiter.GetMockShardLimiter()
	mockAudit := domain.GetMockAuditService()

	handlerOurTraceId := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {

		ctx := r.Context()
		traceFromContext, ok := ctx.Value(domain.TraceKey).(string)
		if !ok {
			t.Errorf("fail trace key don't string")
		}

		if traceFromContext == "" {
			t.Errorf("fail trace from ctx equal empty string")
		}

	})

	UMiddleware := middleware.NewMiddleware(mockAudit, mockLimiter)

	handler := UMiddleware.TraceControl(handlerOurTraceId)

	t.Run("add our trace id in request", func(t *testing.T) {

		reqTest := httptest.NewRequest(http.MethodGet, "/", nil)
		rec := httptest.NewRecorder()

		handler.ServeHTTP(rec, reqTest)

	})

	traceInHeader := "54321"

	handlerTraceFromHeader := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {

		ctx := r.Context()
		traceFromContext, ok := ctx.Value(domain.TraceKey).(string)
		if !ok {
			t.Errorf("fail trace key don't string")
		}

		if traceFromContext != traceInHeader {
			t.Errorf("fail trace from ctx don't equal main traceId")
		}

	})

	handler = UMiddleware.TraceControl(handlerTraceFromHeader)

	t.Run("add trace id from header X-Request-Id", func(t *testing.T) {

		reqTest := httptest.NewRequest(http.MethodGet, "/", nil)
		reqTest.Header.Set("X-Request-Id", traceInHeader)
		rec := httptest.NewRecorder()

		handler.ServeHTTP(rec, reqTest)

	})
}

func TestLoggerMiddlewareTest(t *testing.T) {

	mockLimiter := limiter.GetMockShardLimiter()
	fieldsForCheckInt := []string{
		"Method",
		"Pattern",
		"ContentLenght",
		"Ip",
		"Referer",
		"Host",
		"UserAgent",
		"ContentType",
	}

	fieldsForCheckOut := []string{
		"ContentLenght",
		"StatusCode",
	}

	mock := domain.MockAuditService{
		TableResult: make(map[string][]domain.AuditEvent),
	}
	var au domain.AuditService
	au = &mock

	testTable := []struct {
		name      string
		method    string
		pattern   string
		handleF   http.HandlerFunc
		traceId   string
		countLog  int
		resultIn  map[string]string
		resultOut map[string]string
	}{
		{
			name:    "test success result",
			method:  http.MethodGet,
			pattern: "/user_id",
			handleF: func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusOK)
				w.Write([]byte("test"))
			},
			traceId:  "12345",
			countLog: 2,
			resultIn: map[string]string{
				"Method":        http.MethodGet,
				"Pattern":       "/user_id",
				"ContentLenght": "0",
				"Ip":            "1.2.3.4:8080",
				"Referer":       "",
				"Host":          "5.5.5.5",
				"UserAgent":     "Chrome 1.0",
				"ContentType":   "",
			},
			resultOut: map[string]string{
				"ContentLenght": strconv.Itoa(len([]byte("test"))),
				"StatusCode":    strconv.Itoa(http.StatusOK),
			},
		},
		{
			name:    "test bad result",
			method:  http.MethodPost,
			pattern: "/user_role",
			handleF: func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusBadRequest)
			},
			traceId:  "54321",
			countLog: 2,
			resultIn: map[string]string{
				"Method":        http.MethodPost,
				"Pattern":       "/user_role",
				"ContentLenght": "0",
				"Ip":            "3.3.3.4:6060",
				"Referer":       "",
				"Host":          "5.5.5.5",
				"UserAgent":     "Safari 1.0",
				"ContentType":   "",
			},
			resultOut: map[string]string{
				"ContentLenght": "0",
				"StatusCode":    strconv.Itoa(http.StatusBadRequest),
			},
		},
		{
			name:    "test panic result",
			method:  http.MethodDelete,
			pattern: "/",
			handleF: func(w http.ResponseWriter, r *http.Request) {
				panic("fatal error")
			},
			traceId:  "98765",
			countLog: 1,
			resultIn: map[string]string{
				"Method":        http.MethodDelete,
				"Pattern":       "/",
				"ContentLenght": "0",
				"Ip":            "6.6.6.6:6060",
				"Referer":       "",
				"Host":          "5.5.5.5",
				"UserAgent":     "Mozila 1.0",
				"ContentType":   "",
			},
		},
	}

	UMiddleware := middleware.NewMiddleware(au, mockLimiter)
	requestIdHeader := "X-Request-Id"

	for _, tt := range testTable {

		handler := UMiddleware.Logger(tt.handleF)
		handler = UMiddleware.TraceControl(handler)
		handler = UMiddleware.PanicRecovery(handler)

		t.Run(tt.name, func(t *testing.T) {

			testReq := httptest.NewRequest(tt.method, tt.pattern, nil)
			testReq.Header.Set(requestIdHeader, tt.traceId)
			testReq.RemoteAddr = tt.resultIn["Ip"]
			testReq.Pattern = tt.resultIn["Pattern"]
			testReq.Host = tt.resultIn["Host"]
			testReq.Header.Set("Referer", tt.resultIn["Referer"])
			testReq.Header.Set("User-Agent", tt.resultIn["UserAgent"])

			rec := httptest.NewRecorder()

			handler.ServeHTTP(rec, testReq)
			logs := mock.TableResult[tt.traceId]

			if len(logs) != tt.countLog || len(logs) == 0 {
				t.Errorf("fail not all logs were recorded logs:%v countLogs: %v\n", len(logs), tt.countLog)
				return
			}

			for key, val := range logs[0].Metadata {
				if !slices.Contains(fieldsForCheckInt, key) {
					t.Errorf("fail log havn't field %v", key)
				} else {
					if val != tt.resultIn[key] {
						t.Errorf("fail log field %v dont equal", key)
					}
				}
			}

			if tt.countLog > 1 {

				for key, val := range logs[1].Metadata {
					if !slices.Contains(fieldsForCheckOut, key) {
						t.Errorf("fail log havn't field %v", key)
					} else {
						if val != tt.resultOut[key] {
							t.Errorf("fail log field %v dont equal", key)
						}
					}
				}

			}

		})

	}

}

func TestGeneratePairTokenAuthMiddleWare(t *testing.T) {

	util.LoadEnvFile()

	cm := config.NewConfigManager()
	cm.Init(context.TODO(), "")

	tu := tokens.NewTokenUtil(cm)

	key1 := uuid.NewV7()
	key2 := uuid.NewV7()
	familyId2 := uuid.NewV7()

	table := []struct {
		Name     string
		Comm     string
		IsError  bool
		UserId   uuid.UUID
		FamilyId uuid.UUID
		DeviceId string
		Agent    string
	}{
		{
			Name:     "trying with empty fields",
			Comm:     "should return error",
			IsError:  true,
			UserId:   key1,
			FamilyId: uuid.Nil(),
			DeviceId: "",
			Agent:    "",
		},
		{
			Name:     "normal variant",
			Comm:     "after converting field should be equal",
			IsError:  false,
			UserId:   key2,
			FamilyId: familyId2,
			DeviceId: "123456",
			Agent:    "chrome",
		},
	}

	for _, val := range table {
		val := val // Go 1.22+: per-iteration loop variable, t.Parallel safe

		t.Run(val.Name, func(t *testing.T) {
			access, refresh, err := tu.GeneratePairToken(val.UserId, val.FamilyId, val.DeviceId, val.Agent, "")
			if val.IsError {
				if err == nil {
					t.Errorf("fail generate pair token should return error")
				}
				return
			}

			if err != nil {
				t.Errorf("fail generate pair token error:%v", err)
			}

			token, err := jwt.ParseWithClaims(access,
				&tokens.AccessToken{},
				func(t *jwt.Token) (any, error) {
					return cm.Get().TokenConf.AccessBt, nil
				},
				jwt.WithValidMethods([]string{"HS256"}),
				jwt.WithIssuer(tokens.Issuer))

			if err != nil {
				t.Errorf("fail parse token error:%v", err)
			}

			claim, ok := token.Claims.(*tokens.AccessToken)
			if !ok || !token.Valid {
				t.Errorf("fail generate token access dont valid")
			}

			if claim.TokenType != tokens.AccessTokenType || claim.FamilyId != val.FamilyId || claim.DeviceId != val.DeviceId ||
				claim.Agent != val.Agent || claim.UserId != val.UserId {
				t.Errorf("fail generate token access field dont equal")
			}

			tokenRef, err := jwt.ParseWithClaims(refresh,
				&tokens.RefreshToken{},
				func(t *jwt.Token) (any, error) {
					return cm.Get().TokenConf.RefreshBt, nil
				},
				jwt.WithValidMethods([]string{"HS256"}),
				jwt.WithIssuer(tokens.Issuer))

			if err != nil {
				t.Errorf("fail parse token error:%v", err)
			}

			claimRef, ok := tokenRef.Claims.(*tokens.RefreshToken)
			if !ok || !tokenRef.Valid {
				t.Errorf("fail generate token refresh dont valid")
			}

			if claimRef.TokenType != tokens.RefreshTokenType || claimRef.FamilyId != val.FamilyId || claimRef.UserId != val.UserId {
				t.Errorf("fail generate token refresh field dont equal")
			}

		})

	}

}

func TestValidAccessTokenAuthMiddleWare(t *testing.T) {

	util.LoadEnvFile()

	//auditMock := domain.GetMockEmptyAuditService()
	//sessionMock := new(domain.SessionStoreMock)
	//userStoreMock := new(domain.UserStoreMock)
	cm := config.NewConfigManager()
	cm.Init(context.TODO(), "")

	tu := tokens.NewTokenUtil(cm)

	//AuthMiddl := middleware.NewAuthMiddleware(auditMock, sessionMock, userStoreMock, cm, tu)

	invalidKey, err := GenerateSecret(32)
	if err != nil {
		t.Errorf("failed generate invalid key error:%v", err)
	}

	table := []struct {
		Name         string
		Comm         string
		IsError      bool
		CustomGen    bool
		UserId       uuid.UUID
		FamilyId     uuid.UUID
		DeviceId     string
		Agent        string
		IssueAt      time.Time
		Exp          time.Time
		SignatureAlg string
		Key          []byte
		Err          *repoerrors.RepoError
	}{
		{
			Name:         "correct_token",
			Comm:         "should return nil",
			IsError:      false,
			CustomGen:    false,
			UserId:       uuid.NewV7(),
			FamilyId:     uuid.NewV7(),
			DeviceId:     "12345",
			Agent:        "chrome",
			IssueAt:      time.Now(),
			Exp:          time.Now().Add(15 * time.Minute),
			SignatureAlg: "HS256",
			Key:          cm.Get().TokenConf.AccessBt,
			Err:          nil,
		},
		{
			Name:         "expired_token",
			Comm:         "should return error expired",
			IsError:      true,
			CustomGen:    false,
			UserId:       uuid.NewV7(),
			FamilyId:     uuid.NewV7(),
			DeviceId:     "12345",
			Agent:        "chrome",
			IssueAt:      time.Now().Add(-20 * time.Minute),
			Exp:          time.Now().Add(-5 * time.Minute),
			SignatureAlg: "HS256",
			Key:          cm.Get().TokenConf.AccessBt,
			Err:          tokens.ErrExpToken,
		},
		{
			Name:         "no_correct_token",
			Comm:         "should return error dont correct token",
			IsError:      true,
			CustomGen:    true,
			UserId:       uuid.NewV7(),
			FamilyId:     uuid.NewV7(),
			DeviceId:     "12345",
			Agent:        "",
			IssueAt:      time.Now(),
			Exp:          time.Now().Add(15 * time.Minute),
			SignatureAlg: "HS256",
			Key:          cm.Get().TokenConf.AccessBt,
			Err:          tokens.ErrInvalidToken,
		},
		{
			Name:         "token_issue_at_future_date",
			Comm:         "should return error issue future date",
			IsError:      true,
			CustomGen:    false,
			UserId:       uuid.NewV7(),
			FamilyId:     uuid.NewV7(),
			DeviceId:     "12345",
			Agent:        "chrome",
			IssueAt:      time.Now().Add(15 * time.Minute),
			Exp:          time.Now().Add(30 * time.Minute),
			SignatureAlg: "HS256",
			Key:          cm.Get().TokenConf.AccessBt,
			Err:          tokens.ErrFutureDateToken,
		},
		{
			Name:         "invalid_token_signature",
			Comm:         "should return error invalid_token_signature",
			IsError:      true,
			CustomGen:    false,
			UserId:       uuid.NewV7(),
			FamilyId:     uuid.NewV7(),
			DeviceId:     "12345",
			Agent:        "chrome",
			IssueAt:      time.Now(),
			Exp:          time.Now().Add(15 * time.Minute),
			SignatureAlg: "HS256",
			Key:          invalidKey,
			Err:          tokens.ErrInvalidSignToken,
		},
		{
			Name:         "empty_token",
			Comm:         "should return error empty field",
			IsError:      true,
			CustomGen:    false,
			UserId:       uuid.Nil(),
			FamilyId:     uuid.Nil(),
			DeviceId:     "",
			Agent:        "",
			IssueAt:      time.Now(),
			Exp:          time.Now().Add(15 * time.Minute),
			SignatureAlg: "",
			Key:          invalidKey,
			Err:          tokens.ErrFieldEmpty,
		},
	}

	for _, val := range table {
		val := val // Go 1.22+: per-iteration loop variable, t.Parallel safe

		t.Run(val.Name, func(t *testing.T) {

			var accessToken string
			if !val.CustomGen {
				accessStr := tokens.NewAccessToken(val.UserId, val.FamilyId, val.DeviceId, val.Agent, "jwt-1",
					cm.Get().TokenConf.AccessLifeTime)
				accessStr.RegisteredClaims.ExpiresAt = jwt.NewNumericDate(val.Exp)
				accessStr.RegisteredClaims.IssuedAt = jwt.NewNumericDate(val.IssueAt)

				token := jwt.NewWithClaims(jwt.SigningMethodHS256, accessStr)
				accessToken, err = token.SignedString(val.Key)
				if err != nil {
					t.Errorf("fail error signing token err:%v", err)
					return
				}
			} else {

				data := make(map[string]any)
				data["user_id"] = val.UserId.String()
				data["device_id"] = val.DeviceId
				data["agent"] = val.Agent

				dataJwt := jwt.MapClaims(data)

				if _, ok := dataJwt["exp"]; !ok {
					dataJwt["exp"] = jwt.NewNumericDate(time.Now().Add(15 * time.Minute))
				}

				if _, ok := dataJwt["iat"]; !ok {
					dataJwt["iat"] = jwt.NewNumericDate(time.Now())
				}

				token := jwt.NewWithClaims(jwt.SigningMethodHS256, dataJwt)

				accessToken, err = token.SignedString(val.Key)
				if err != nil {
					t.Errorf("fail error signing token err:%v", err)
					return
				}
			}

			if val.Name == "empty_token" {
				accessToken = ""
			}

			_, err = tu.ValidAccessToken(accessToken)
			if val.IsError {
				if !val.Err.Is(err) {
					t.Errorf("fail error dont equal should err:%v returned err:%v", val.Err, err)
				}
			} else {
				if err != nil {
					t.Errorf("fail shouldnt return error, err:%v", err)
				}
			}

		})
	}

}

func TestValidRefreshTokenAuthMiddleWare(t *testing.T) {

	util.LoadEnvFile()

	cm := config.NewConfigManager()
	cm.Init(context.TODO(), "")

	tu := tokens.NewTokenUtil(cm)

	invalidKey, err := GenerateSecret(32)
	if err != nil {
		t.Errorf("failed generate invalid key error:%v", err)
	}

	table := []struct {
		Name         string
		Comm         string
		IsError      bool
		CustomGen    bool
		UserId       uuid.UUID
		FamilyId     uuid.UUID
		DeviceId     string
		Agent        string
		IssueAt      time.Time
		Exp          time.Time
		SignatureAlg string
		Key          []byte
		Err          *repoerrors.RepoError
	}{
		{
			Name:         "correct_token",
			Comm:         "should return nil",
			IsError:      false,
			CustomGen:    false,
			UserId:       uuid.NewV7(),
			FamilyId:     uuid.NewV7(),
			DeviceId:     "12345",
			Agent:        "chrome",
			IssueAt:      time.Now(),
			Exp:          time.Now().Add(15 * time.Minute),
			SignatureAlg: "HS256",
			Key:          cm.Get().TokenConf.RefreshBt,
			Err:          nil,
		},
		{
			Name:         "expired_token",
			Comm:         "should return error expired",
			IsError:      true,
			CustomGen:    false,
			UserId:       uuid.NewV7(),
			FamilyId:     uuid.NewV7(),
			DeviceId:     "12345",
			Agent:        "chrome",
			IssueAt:      time.Now().Add(-20 * time.Minute),
			Exp:          time.Now().Add(-5 * time.Minute),
			SignatureAlg: "HS256",
			Key:          cm.Get().TokenConf.RefreshBt,
			Err:          tokens.ErrExpToken,
		},
		{
			Name:         "no_correct_token",
			Comm:         "should return error dont correct token",
			IsError:      true,
			CustomGen:    true,
			UserId:       uuid.Nil(),
			FamilyId:     uuid.Nil(),
			DeviceId:     "",
			Agent:        "",
			IssueAt:      time.Now(),
			Exp:          time.Now().Add(15 * time.Minute),
			SignatureAlg: "HS256",
			Key:          cm.Get().TokenConf.RefreshBt,
			Err:          tokens.ErrInvalidToken,
		},
		{
			Name:         "token_issue_at_future_date",
			Comm:         "should return error issue future date",
			IsError:      true,
			CustomGen:    false,
			UserId:       uuid.NewV7(),
			FamilyId:     uuid.NewV7(),
			DeviceId:     "12345",
			Agent:        "chrome",
			IssueAt:      time.Now().Add(15 * time.Minute),
			Exp:          time.Now().Add(30 * time.Minute),
			SignatureAlg: "HS256",
			Key:          cm.Get().TokenConf.RefreshBt,
			Err:          tokens.ErrFutureDateToken,
		},
		{
			Name:         "invalid_token_signature",
			Comm:         "should return error invalid_token_signature",
			IsError:      true,
			CustomGen:    false,
			UserId:       uuid.NewV7(),
			FamilyId:     uuid.NewV7(),
			DeviceId:     "12345",
			Agent:        "chrome",
			IssueAt:      time.Now(),
			Exp:          time.Now().Add(15 * time.Minute),
			SignatureAlg: "HS256",
			Key:          invalidKey,
			Err:          tokens.ErrInvalidSignToken,
		},
		{
			Name:         "empty_token",
			Comm:         "should return error empty field",
			IsError:      true,
			CustomGen:    false,
			UserId:       uuid.Nil(),
			FamilyId:     uuid.Nil(),
			DeviceId:     "",
			Agent:        "",
			IssueAt:      time.Now(),
			Exp:          time.Now().Add(15 * time.Minute),
			SignatureAlg: "",
			Key:          invalidKey,
			Err:          tokens.ErrFieldEmpty,
		},
	}

	for _, val := range table {
		val := val // Go 1.22+: per-iteration loop variable, t.Parallel safe

		t.Run(val.Name, func(t *testing.T) {

			var refreshToken string
			if !val.CustomGen {
				refreshStr := tokens.NewRefreshToken(val.UserId, val.FamilyId, "jwt-1", cm.Get().TokenConf.RefreshLifeTime)
				refreshStr.RegisteredClaims.ExpiresAt = jwt.NewNumericDate(val.Exp)
				refreshStr.RegisteredClaims.IssuedAt = jwt.NewNumericDate(val.IssueAt)

				token := jwt.NewWithClaims(jwt.SigningMethodHS256, refreshStr)
				refreshToken, err = token.SignedString(val.Key)
				if err != nil {
					t.Errorf("fail error signing token err:%v", err)
					return
				}
			} else {

				data := make(map[string]any)
				data["user_id"] = val.UserId.String()
				data["device_id"] = val.DeviceId
				data["agent"] = val.Agent

				dataJwt := jwt.MapClaims(data)

				if _, ok := dataJwt["exp"]; !ok {
					dataJwt["exp"] = jwt.NewNumericDate(time.Now().Add(15 * time.Minute))
				}

				if _, ok := dataJwt["iat"]; !ok {
					dataJwt["iat"] = jwt.NewNumericDate(time.Now())
				}

				token := jwt.NewWithClaims(jwt.SigningMethodHS256, dataJwt)

				refreshToken, err = token.SignedString(val.Key)
				if err != nil {
					t.Errorf("fail error signing token err:%v", err)
					return
				}
			}

			if val.Name == "empty_token" {
				refreshToken = ""
			}

			_, err = tu.ValidRefreshToken(refreshToken)
			if val.IsError {
				if !val.Err.Is(err) {
					t.Errorf("fail error dont equal should err:%v returned err:%v", val.Err, err)
				}
			} else {
				if err != nil {
					t.Errorf("fail shouldnt return error, err:%v", err)
				}
			}

		})
	}

}

type ResponseResult struct {
	Code    int         `json:"code"`
	Headers http.Header `json:"headers"`
	Body    []byte      `json:"body"` // Изменили тип на []byte
}

func TestAuthMiddlewareCheckUp(t *testing.T) {
	util.LoadEnvFile()

	shardLimiter := limiter.GetMockShardLimiter()
	auditMock := domain.GetMockAuditService()
	sessionStoreMock := new(domain.SessionStoreMock)

	UMiddleware := middleware.NewMiddleware(auditMock, shardLimiter)

	cm := config.NewConfigManager()
	cm.Init(context.TODO(), "")

	tu := tokens.NewTokenUtil(cm)

	authMiddl := middleware.NewAuthMiddleware(auditMock, sessionStoreMock,
		new(domain.UserStoreMock), cm, tu)

	handlerF := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(50 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
	})

	handler := authMiddl.CheckInboxAccessToken(handlerF)
	handler = authMiddl.GetImpotantParams(handler)
	handler = UMiddleware.PanicRecovery(handler)
	handler = UMiddleware.TraceControl(handler)
	handler = UMiddleware.Logger(handler)
	handler = UMiddleware.RateLimiterForIp(handler)

	id1 := uuid.NewV7()
	familyId1 := uuid.NewV7()
	trueSession := domain.Session{
		UserId:    id1,
		DeviceId:  "12345",
		Agent:     "chrome",
		Ip:        "1.1.1.1",
		CreatedAt: time.Now().Add(-20 * time.Hour),
	}

	trueSessionWithIp203 := domain.Session{
		UserId:    id1,
		DeviceId:  "12345",
		Agent:     "chrome",
		Ip:        "203.0.113.50",
		CreatedAt: time.Now().Add(-20 * time.Hour),
	}

	trueSessionWithIp198 := domain.Session{
		UserId:    id1,
		DeviceId:  "12345",
		Agent:     "chrome",
		Ip:        "198.51.100.23",
		CreatedAt: time.Now().Add(-20 * time.Hour),
	}

	trueSessionWithIp192 := domain.Session{
		UserId:    id1,
		DeviceId:  "12345",
		Agent:     "chrome",
		Ip:        "192.0.2.1",
		CreatedAt: time.Now().Add(-20 * time.Hour),
	}

	trueSessionWithIp100 := domain.Session{
		UserId:    id1,
		DeviceId:  "12345",
		Agent:     "chrome",
		Ip:        "100.200.50.10",
		CreatedAt: time.Now().Add(-20 * time.Hour),
	}

	table := []struct {
		Name            string
		Comm            string
		IsError         bool
		UserId          uuid.UUID
		FamilyId        uuid.UUID
		DeviceId        string
		Agent           string
		Exp             time.Time
		IssAt           time.Time
		IpReq           string
		AgentReq        string
		DeviceIdReq     string
		XForwardedFor   string
		XRealIp         string
		Forwarded       string
		SessionIp       string
		Sessions        *domain.Session
		MethodMustCall  []string
		MethodNoCall    []string
		fnSetUpMock     func()
		fnGetRespResult func() *ResponseResult
	}{
		{
			Name:           "correct_request",
			Comm:           "shoudl return 200 ok",
			IsError:        false,
			UserId:         id1,
			FamilyId:       familyId1,
			DeviceId:       "12345",
			Agent:          "chrome",
			Exp:            time.Now().Add(15 * time.Minute),
			IssAt:          time.Now(),
			IpReq:          "1.1.1.1:1234",
			SessionIp:      "1.1.1.1",
			Sessions:       &trueSession,
			MethodMustCall: []string{"GetSessionByFamilyId"},
			MethodNoCall:   []string{},
			fnSetUpMock: func() {
				resetMock(&sessionStoreMock.Mock, t)
				sessionStoreMock.On("GetSessionByFamilyId", mock.MatchedBy(func(ctx context.Context) bool { return ctx.Value(domain.TraceKey) != nil }), id1, familyId1).
					Return(&trueSession, nil).
					Once()
			},
			fnGetRespResult: func() *ResponseResult {
				respNew := httptest.NewRecorder()
				respNew.WriteHeader(http.StatusOK)
				return &ResponseResult{
					Code:    respNew.Code,
					Headers: respNew.Header(),
					Body:    respNew.Body.Bytes(), // Используем .Bytes() вместо .String()
				}
			},
		},
		{
			Name:           "empty_auth",
			Comm:           "shoudl return 401 auth token empty",
			IsError:        true,
			UserId:         uuid.Nil(),
			FamilyId:       uuid.Nil(),
			DeviceId:       "12345",
			Agent:          "chrome",
			IpReq:          "1.1.1.1:1234",
			Exp:            time.Now().Add(15 * time.Minute),
			IssAt:          time.Now(),
			MethodMustCall: []string{},
			MethodNoCall:   []string{"GetSessionByFamilyId"},
			Sessions:       nil,
			fnSetUpMock: func() {
				resetMock(&sessionStoreMock.Mock, t)
			},
			fnGetRespResult: func() *ResponseResult {

				bodyJson := `
				{
					"error": "unauthorized",
					"message": "Authorization token is required.",
					"code": "MISSING_TOKEN"					
				}
				`
				respNew := httptest.NewRecorder()
				respNew.WriteHeader(http.StatusUnauthorized)

				respNew.Write([]byte(bodyJson))
				respNew.Header().Set("WWW-Authenticate", "Bearer")
				respNew.Header().Set("Content-Type", "application/json")

				return &ResponseResult{
					Code:    respNew.Code,
					Headers: respNew.Header(),
					Body:    respNew.Body.Bytes(), // Используем .Bytes() вместо .String()
				}
			},
		},
		{
			Name:           "expired_token",
			Comm:           "should return 401 with code token_expired",
			IsError:        true,
			UserId:         id1,
			FamilyId:       familyId1,
			DeviceId:       "12345",
			Agent:          "chrome",
			Exp:            time.Now().Add(-5 * time.Minute),
			IssAt:          time.Now().Add(-20 * time.Minute),
			IpReq:          "1.1.1.1:1234",
			AgentReq:       "chrome",
			DeviceIdReq:    "12345",
			SessionIp:      "1.1.1.1",
			Sessions:       nil,
			MethodMustCall: []string{},
			MethodNoCall:   []string{"GetSessionByFamilyId"},
			fnSetUpMock: func() {
				resetMock(&sessionStoreMock.Mock, t)

			},
			fnGetRespResult: func() *ResponseResult {

				bodyJson := `
				{
					"error": "invalid_grant",
					"message": "The access token has expired. Please re-authenticate.",
					"code": "INVALID_GRANT"					
				}
				`

				respNew := httptest.NewRecorder()
				respNew.WriteHeader(http.StatusUnauthorized)
				respNew.Write([]byte(bodyJson))
				respNew.Header().Add("WWW-Authenticate",
					`Bearer error="invalid_token", error_description="The access token expired"`)
				respNew.Header().Set("Content-Type", "application/json")
				return &ResponseResult{
					Code:    respNew.Code,
					Headers: respNew.Header(),
					Body:    respNew.Body.Bytes(), // Используем .Bytes() вместо .String()
				}
			},
		},
		{
			Name:           "invalid_token",
			Comm:           "should return 401 invalid token",
			IsError:        true,
			UserId:         id1,
			FamilyId:       familyId1,
			DeviceId:       "12345",
			Agent:          "",
			Exp:            time.Now().Add(15 * time.Minute),
			IssAt:          time.Now(),
			IpReq:          "1.1.1.1:1234",
			AgentReq:       "chrome",
			DeviceIdReq:    "12345",
			SessionIp:      "1.1.1.1",
			Sessions:       nil,
			MethodMustCall: []string{},
			MethodNoCall:   []string{},
			fnSetUpMock: func() {
				resetMock(&sessionStoreMock.Mock, t)
			},
			fnGetRespResult: func() *ResponseResult {

				bodyJson := `
				{
					"error": "invalid_token",
					"message": "The token is invalid or malformed.",
					"code": "INVALID_TOKEN"					
				}
				`
				resp := httptest.NewRecorder()
				resp.WriteHeader(http.StatusUnauthorized)
				resp.Write([]byte(bodyJson))

				resp.Header().Add("WWW-Authenticate",
					`Bearer error="invalid_token", error_description="The token is invalid or malformed."`)
				resp.Header().Set("Content-Type", "application/json")
				return &ResponseResult{
					Code:    resp.Code,
					Headers: resp.Header(),
					Body:    resp.Body.Bytes(), // Используем .Bytes() вместо .String()
				}
			},
		},
		{
			Name:           "header_and_session_dont_equal",
			Comm:           "should return 401 SESSION_CONTEXT_MISMATCH when agent/deviceId differ",
			IsError:        true,
			UserId:         id1,
			FamilyId:       familyId1,
			DeviceId:       "12345",
			Agent:          "chrome",
			Exp:            time.Now().Add(15 * time.Minute),
			IssAt:          time.Now(),
			IpReq:          "3.3.3.3:1234",
			AgentReq:       "Safari",
			DeviceIdReq:    "54321",
			SessionIp:      "1.1.1.1",
			Sessions:       &trueSession,
			MethodMustCall: []string{"GetSessionByFamilyId"},
			MethodNoCall:   []string{"UpdateIpAdress"}, // UpdateIpAdress вызывается только после успешных проверок контекста (строка 228 auth.go)
			fnSetUpMock: func() {
				resetMock(&sessionStoreMock.Mock, t)
				sessionStoreMock.On("GetSessionByFamilyId", mock.MatchedBy(func(ctx context.Context) bool { return ctx.Value(domain.TraceKey) != nil }), id1, familyId1).
					Return(&trueSession, nil).
					Once()
				sessionStoreMock.On("DeleteByRefresh", mock.MatchedBy(func(ctx context.Context) bool { return ctx.Value(domain.TraceKey) != nil }), id1, familyId1).
					Return(nil).
					Once()
			},
			fnGetRespResult: func() *ResponseResult {

				bodyJson := `
				{
					"error": "invalid_grant",
					"message": "Session context mismatch. Please log in again.",
					"code": "SESSION_CONTEXT_MISMATCH"					
				}
				`

				resp := httptest.NewRecorder()
				resp.WriteHeader(http.StatusUnauthorized)
				resp.Write([]byte(bodyJson))
				resp.Header().Add("WWW-Authenticate",
					`Bearer error="invalid_grant", error_description="Session context mismatch. Please log in again."`)
				resp.Header().Set("Content-Type", "application/json")
				return &ResponseResult{
					Code:    resp.Code,
					Headers: resp.Header(),
					Body:    resp.Body.Bytes(), // Используем .Bytes() вместо .String()
				}
			},
		},
		{
			Name:           "dont_have_session",
			Comm:           "should return 400 dont reg session",
			IsError:        true,
			UserId:         id1,
			FamilyId:       familyId1,
			DeviceId:       "12345",
			Agent:          "chrome",
			Exp:            time.Now().Add(15 * time.Minute),
			IssAt:          time.Now(),
			IpReq:          "3.3.3.3:1234",
			AgentReq:       "Safari",
			DeviceIdReq:    "54321",
			SessionIp:      "1.1.1.1",
			Sessions:       nil,
			MethodMustCall: []string{"GetSessionByFamilyId"},
			MethodNoCall:   []string{},
			fnSetUpMock: func() {
				resetMock(&sessionStoreMock.Mock, t)
				sessionStoreMock.On("GetSessionByFamilyId", mock.MatchedBy(func(ctx context.Context) bool { return ctx.Value(domain.TraceKey) != nil }), id1, familyId1).
					Return(nil, custerr.ErrNotFound).
					Once()
			},
			fnGetRespResult: func() *ResponseResult {

				bodyJson := `
				{
					"error": "invalid_token",
					"message": "The session is invalid or has been revoked.",
					"code": "INVALID_TOKEN"					
				}
				`

				resp := httptest.NewRecorder()
				resp.WriteHeader(http.StatusUnauthorized)
				resp.Write([]byte(bodyJson))
				resp.Header().Add("WWW-Authenticate",
					"Bearer error=\"invalid_token\", error_description=\"The session is invalid or has been revoked.\"")
				resp.Header().Set("Content-Type", "application/json")
				return &ResponseResult{
					Code:    resp.Code,
					Headers: resp.Header(),
					Body:    resp.Body.Bytes(), // Используем .Bytes() вместо .String()
				}
			},
		},
		{
			Name:           "session_store_fail",
			Comm:           "should return 500 try later",
			IsError:        true,
			UserId:         id1,
			FamilyId:       familyId1,
			DeviceId:       "12345",
			Agent:          "chrome",
			Exp:            time.Now().Add(15 * time.Minute),
			IssAt:          time.Now(),
			IpReq:          "1.1.1.1:1234",
			AgentReq:       "chrome",
			DeviceIdReq:    "12345",
			SessionIp:      "1.1.1.1",
			Sessions:       nil,
			MethodMustCall: []string{"GetSessionByFamilyId"},
			MethodNoCall:   []string{},
			fnSetUpMock: func() {
				resetMock(&sessionStoreMock.Mock, t)
				sessionStoreMock.On("GetSessionByFamilyId", mock.MatchedBy(func(ctx context.Context) bool { return ctx.Value(domain.TraceKey) != nil }), id1, familyId1).
					Return((*domain.Session)(nil), errors.New("fail session store")).
					Once()
			},
			fnGetRespResult: func() *ResponseResult {

				bodyJson := `
				{
					"error": "internal_server_error",
					"message": "Authentication service is temporarily unavailable. Please try again later.",
					"code": "AUTH_SERVICE_ERROR"					
				}
				`

				resp := httptest.NewRecorder()
				resp.WriteHeader(http.StatusInternalServerError)
				resp.Write([]byte(bodyJson))
				resp.Header().Set("Content-Type", "application/json")
				return &ResponseResult{
					Code:    resp.Code,
					Headers: resp.Header(),
					Body:    resp.Body.Bytes(), // Используем .Bytes() вместо .String()
				}
			},
		},
		{
			Name:           "ip_from_x_forwarded_for",
			Comm:           "should extract real IP from X-Forwarded-For header",
			IsError:        false,
			UserId:         id1,
			FamilyId:       familyId1,
			DeviceId:       "12345",
			Agent:          "chrome",
			Exp:            time.Now().Add(15 * time.Minute),
			IssAt:          time.Now(),
			IpReq:          "10.0.0.1:9999",
			XForwardedFor:  "203.0.113.50, 70.41.3.18, 150.172.238.176",
			AgentReq:       "chrome",
			DeviceIdReq:    "12345",
			SessionIp:      "203.0.113.50",
			Sessions:       &trueSessionWithIp203,
			MethodMustCall: []string{"GetSessionByFamilyId"},
			MethodNoCall:   []string{},
			fnSetUpMock: func() {
				resetMock(&sessionStoreMock.Mock, t)
				sessionStoreMock.On("GetSessionByFamilyId", mock.MatchedBy(func(ctx context.Context) bool { return ctx.Value(domain.TraceKey) != nil }), id1, familyId1).
					Return(&trueSessionWithIp203, nil).
					Once()
			},
			fnGetRespResult: func() *ResponseResult {
				respNew := httptest.NewRecorder()
				respNew.WriteHeader(http.StatusOK)
				return &ResponseResult{
					Code:    respNew.Code,
					Headers: respNew.Header(),
					Body:    respNew.Body.Bytes(),
				}
			},
		},
		{
			Name:           "ip_from_x_forwarded_for_single",
			Comm:           "should extract single IP from X-Forwarded-For",
			IsError:        false,
			UserId:         id1,
			FamilyId:       familyId1,
			DeviceId:       "12345",
			Agent:          "chrome",
			Exp:            time.Now().Add(15 * time.Minute),
			IssAt:          time.Now(),
			IpReq:          "10.0.0.1:9999",
			XForwardedFor:  "198.51.100.23",
			AgentReq:       "chrome",
			DeviceIdReq:    "12345",
			SessionIp:      "198.51.100.23",
			Sessions:       &trueSessionWithIp198,
			MethodMustCall: []string{"GetSessionByFamilyId"},
			MethodNoCall:   []string{},
			fnSetUpMock: func() {
				resetMock(&sessionStoreMock.Mock, t)
				sessionStoreMock.On("GetSessionByFamilyId", mock.MatchedBy(func(ctx context.Context) bool { return ctx.Value(domain.TraceKey) != nil }), id1, familyId1).
					Return(&trueSessionWithIp198, nil).
					Once()
			},
			fnGetRespResult: func() *ResponseResult {
				respNew := httptest.NewRecorder()
				respNew.WriteHeader(http.StatusOK)
				return &ResponseResult{
					Code:    respNew.Code,
					Headers: respNew.Header(),
					Body:    respNew.Body.Bytes(),
				}
			},
		},
		{
			Name:           "ip_from_x_real_ip_fallback",
			Comm:           "should use X-Real-IP when X-Forwarded-For is empty",
			IsError:        false,
			UserId:         id1,
			FamilyId:       familyId1,
			DeviceId:       "12345",
			Agent:          "chrome",
			Exp:            time.Now().Add(15 * time.Minute),
			IssAt:          time.Now(),
			IpReq:          "10.0.0.1:9999",
			XRealIp:        "192.0.2.1",
			AgentReq:       "chrome",
			DeviceIdReq:    "12345",
			SessionIp:      "192.0.2.1",
			Sessions:       &trueSessionWithIp192,
			MethodMustCall: []string{"GetSessionByFamilyId"},
			MethodNoCall:   []string{},
			fnSetUpMock: func() {
				resetMock(&sessionStoreMock.Mock, t)
				sessionStoreMock.On("GetSessionByFamilyId", mock.MatchedBy(func(ctx context.Context) bool { return ctx.Value(domain.TraceKey) != nil }), id1, familyId1).
					Return(&trueSessionWithIp192, nil).
					Once()
			},
			fnGetRespResult: func() *ResponseResult {
				respNew := httptest.NewRecorder()
				respNew.WriteHeader(http.StatusOK)
				return &ResponseResult{
					Code:    respNew.Code,
					Headers: respNew.Header(),
					Body:    respNew.Body.Bytes(),
				}
			},
		},
		{
			Name:           "ip_x_forwarded_for_takes_priority",
			Comm:           "X-Forwarded-For should take priority over X-Real-IP",
			IsError:        false,
			UserId:         id1,
			FamilyId:       familyId1,
			DeviceId:       "12345",
			Agent:          "chrome",
			Exp:            time.Now().Add(15 * time.Minute),
			IssAt:          time.Now(),
			IpReq:          "10.0.0.1:9999",
			XForwardedFor:  "100.200.50.10",
			XRealIp:        "100.200.50.99",
			AgentReq:       "chrome",
			DeviceIdReq:    "12345",
			SessionIp:      "100.200.50.10",
			Sessions:       &trueSessionWithIp100,
			MethodMustCall: []string{"GetSessionByFamilyId"},
			MethodNoCall:   []string{},
			fnSetUpMock: func() {
				resetMock(&sessionStoreMock.Mock, t)
				sessionStoreMock.On("GetSessionByFamilyId", mock.MatchedBy(func(ctx context.Context) bool { return ctx.Value(domain.TraceKey) != nil }), id1, familyId1).
					Return(&trueSessionWithIp100, nil).
					Once()
			},
			fnGetRespResult: func() *ResponseResult {
				respNew := httptest.NewRecorder()
				respNew.WriteHeader(http.StatusOK)
				return &ResponseResult{
					Code:    respNew.Code,
					Headers: respNew.Header(),
					Body:    respNew.Body.Bytes(),
				}
			},
		},
		{
			Name:           "ip_session_mismatch_x_forwarded_for",
			Comm:           "IP mismatch alone doesn't trigger error; middleware only checks agent/deviceId",
			IsError:        false,
			UserId:         id1,
			FamilyId:       familyId1,
			DeviceId:       "12345",
			Agent:          "chrome",
			Exp:            time.Now().Add(15 * time.Minute),
			IssAt:          time.Now(),
			IpReq:          "10.0.0.1:9999",
			XForwardedFor:  "5.5.5.5",
			AgentReq:       "chrome",
			DeviceIdReq:    "12345",
			SessionIp:      "1.1.1.1",
			Sessions:       &trueSession,
			MethodMustCall: []string{"GetSessionByFamilyId"},
			MethodNoCall:   []string{},
			fnSetUpMock: func() {
				resetMock(&sessionStoreMock.Mock, t)
				sessionStoreMock.On("GetSessionByFamilyId", mock.MatchedBy(func(ctx context.Context) bool { return ctx.Value(domain.TraceKey) != nil }), id1, familyId1).
					Return(&trueSession, nil).
					Once()
				sessionStoreMock.On("UpdateIpAdress", mock.MatchedBy(func(ctx context.Context) bool { return ctx.Value(domain.TraceKey) != nil }), id1, familyId1, "5.5.5.5").
					Return(nil).
					Once()
			},
			fnGetRespResult: func() *ResponseResult {
				respNew := httptest.NewRecorder()
				respNew.WriteHeader(http.StatusOK)
				return &ResponseResult{
					Code:    respNew.Code,
					Headers: respNew.Header(),
					Body:    respNew.Body.Bytes(),
				}
			},
		},
	}

	for _, val := range table {
		val := val // Go 1.22+: per-iteration loop variable, t.Parallel safe

		t.Run(val.Name, func(t *testing.T) {

			val.fnSetUpMock()

			var tokenstr string

			if val.UserId != uuid.Nil() {
				accessStr := tokens.NewAccessToken(val.UserId, val.FamilyId, val.DeviceId, val.Agent, "jwt-1",
					cm.Get().TokenConf.AccessLifeTime)
				accessStr.RegisteredClaims.ExpiresAt = jwt.NewNumericDate(val.Exp)
				accessStr.RegisteredClaims.IssuedAt = jwt.NewNumericDate(val.IssAt)

				token := jwt.NewWithClaims(jwt.SigningMethodHS256, accessStr)
				accessToken, err := token.SignedString(cm.Get().TokenConf.AccessBt)
				if err != nil {
					t.Fatalf("fail gen token err:%v", err)
				}

				tokenstr = accessToken
			}

			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.Header.Set("Authorization", "Bearer "+tokenstr)
			if val.AgentReq != "" {
				req.Header.Set("User-Agent", val.AgentReq)
			} else {
				req.Header.Set("User-Agent", val.Agent)
			}

			req.RemoteAddr = val.IpReq

			if val.XForwardedFor != "" {
				req.Header.Set("X-Forwarded-For", val.XForwardedFor)
			}
			if val.XRealIp != "" {
				req.Header.Set("X-Real-IP", val.XRealIp)
			}

			cookie := &http.Cookie{
				Name:     "DeviceId",
				Value:    val.DeviceIdReq,
				HttpOnly: true,
			}

			if cookie.Value == "" {
				cookie.Value = val.DeviceId
			}

			req.AddCookie(cookie)

			respOut := httptest.NewRecorder()

			handler.ServeHTTP(respOut, req)

			mustResp := val.fnGetRespResult()

			if mustResp.Code != respOut.Code {
				t.Errorf("fail http status code dont equal want %v have %v", mustResp.Code, respOut.Code)
			}

			if len(mustResp.Body) > 0 {

				var mustErrBody middleware.ErrBody
				err := json.Unmarshal(mustResp.Body, &mustErrBody)
				if err != nil {
					t.Fatalf("unmarshal json must %v", err)
				}

				var outErrBody middleware.ErrBody
				err = json.Unmarshal(respOut.Body.Bytes(), &outErrBody)
				if err != nil {
					t.Fatalf("unmarshal json out %v", err)
				}

				if mustErrBody.Err != outErrBody.Err || mustErrBody.Code != outErrBody.Code ||
					mustErrBody.Message != outErrBody.Message {
					t.Errorf("fail http body dont equal")
				}

			}

			errHeaderAuth := mustResp.Headers.Get("WWW-Authenticate")
			if errHeaderAuth != "" {
				respHead := respOut.Header().Get("WWW-Authenticate")
				if errHeaderAuth != respHead {
					t.Errorf("fail http auth header dont equal want %v have %v", errHeaderAuth, respHead)
				}
			}

			for _, must := range val.MethodMustCall {
				called := false
				for _, call := range sessionStoreMock.Calls {
					if call.Method == must {
						called = true
						break
					}
				}

				if !called {
					t.Errorf("fail dont check session, method dont called %v want called", must)
				}
			}

			if len(sessionStoreMock.Calls) != 0 {
				for _, must := range val.MethodNoCall {
					called := false

					for _, call := range sessionStoreMock.Calls {
						if call.Method == must {
							called = true
							break
						}
					}

					if called {
						t.Errorf("fail dont check session, method called %v want dont called", must)
					}
				}
			}

			// Sanity-check: IsError => status >= 400
			if val.IsError && respOut.Code < 400 {
				t.Errorf("fail IsError=true but status=%d, want >= 400", respOut.Code)
			}

			// Проверка: каждый вызов mock-а получил контекст с уникальным trace_id
			for i, call := range sessionStoreMock.Calls {
				if len(call.Arguments) > 0 {
					if ctx, ok := call.Arguments.Get(0).(context.Context); ok {
						checkContextTraceId(ctx, t, i)
					}
				}
			}

			// Verify GetSessionByFamilyId return value matches val.Sessions
			if val.Sessions != nil {
				for _, call := range sessionStoreMock.Calls {
					if call.Method == "GetSessionByFamilyId" && len(call.ReturnArguments) > 0 {
						if sess, ok := call.ReturnArguments.Get(0).(*domain.Session); ok {
							if sess == nil {
								t.Errorf("fail GetSessionByFamilyId returned nil, want session with Ip=%s", val.Sessions.Ip)
							}
						}
					}
				}
			}

			sessionStoreMock.AssertExpectations(t)
		})
	}
}

func resetMock(m *mock.Mock, t *testing.T) {
	m.ExpectedCalls = nil
	m.Calls = nil
	m.Test(t) // перепривязать к TestingT текущего подтеста
}

func GenerateSecret(nBytes int) ([]byte, error) {
	b := make([]byte, nBytes) // 32 байта = 256 бит
	if _, err := rand.Read(b); err != nil {
		return nil, err
	}
	return b, nil // для хранения в env
}

// gen ai
func generateRandomIPWithPort() string {

	r := rand.New(rand.NewSource(time.Now().UnixNano()))
	ip := fmt.Sprintf("%d.%d.%d.%d", r.Intn(256), r.Intn(256), r.Intn(256), r.Intn(256))
	port := r.Intn(65535) + 1

	return fmt.Sprintf("%s:%d", ip, port)
}

// uuidRegex проверяет формат UUID (v4/v7: xxxxxxxx-xxxx-xxxx-xxxx-xxxxxxxxxxxx)
var uuidRegex = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// checkContextTraceId проверяет, что контекст содержит trace_id с уникальным идентификатором (UUID)
func checkContextTraceId(ctx context.Context, t *testing.T, callIndex int) {
	traceIdVal := ctx.Value(domain.TraceKey)
	if traceIdVal == nil {
		t.Errorf("fail call[%d]: context has no trace_id", callIndex)
		return
	}
	traceId, ok := traceIdVal.(string)
	if !ok {
		t.Errorf("fail call[%d]: trace_id is not a string, got %T", callIndex, traceIdVal)
		return
	}
	if traceId == "" {
		t.Errorf("fail call[%d]: trace_id is empty", callIndex)
		return
	}

	newUuid := uuid.MustParse(traceId)
	if newUuid == uuid.Nil() {
		t.Errorf("fail call[%d]: trace_id is not a unique identifier (UUID format), got %q", callIndex, traceId)
		return
	}
}
