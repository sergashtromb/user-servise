package grpc_middlware

import (
	"context"
	"fmt"
	"user_service/domain"
	constants "user_service/grpc/const"
	"uuid"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

type ControlInterceptor struct {
	audit domain.AuditService
}

func NewControlInterceptor(audit domain.AuditService) *ControlInterceptor {
	return &ControlInterceptor{
		audit: audit,
	}
}

func (ci *ControlInterceptor) Recovery(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (resp any, err error) {

	defer func() {
		if err := recover(); err != nil {
			traceId, ok := ctx.Value(domain.TraceKey).(string)
			if !ok {
				traceId = ""
			}
			errMsg := fmt.Sprintf("%v", err)
			event := domain.NewFailedEvent(domain.EventWorkGRPCHandlerFailed, domain.EventPlaceGRPCInterceptor, &errMsg, "", traceId)
			ci.audit.Log(ctx, event)
			err = ConvertError(&domain.ErrInternalServerError)
		}
	}()

	resp, err = handler(ctx, req)
	return
}

func (ci *ControlInterceptor) TraceId(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {

	var traceKey string
	md, ok := metadata.FromIncomingContext(ctx)
	if ok {
		traceKey = GetFromMD(md, constants.RequestId)
	}

	if traceKey == "" {
		traceKey = uuid.NewV7().String()
	}

	newCtx := context.WithValue(ctx, domain.TraceKey, traceKey)
	return handler(newCtx, req)
}

func (ci *ControlInterceptor) LogRequest(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
	// FIXME добавить запись метаданных
	md, _ := metadata.FromIncomingContext(ctx)
	data := make(map[string]string)
	data["Ip"] = GetFromMD(md, constants.RealIp)
	data["UserAgent"] = GetFromMD(md, constants.Agent)
	data["DeviceId"] = GetFromMD(md, constants.DeviceId)

	traceId, ok := ctx.Value(domain.TraceKey).(string)
	if !ok {
		traceId = ""
	}

	event := domain.NewAuditEvent(domain.EventIncomingGRPCRequest, domain.EventPlaceGRPCInterceptor,
		true, nil, "", traceId)
	ci.audit.Log(ctx, event)

	return handler(ctx, req)
}

func GetFromMD(md metadata.MD, key string) string {
	val, ok := md[key]
	if !ok {
		return ""
	}
	if len(val) == 0 {
		return ""
	}

	return val[0]
}

func ConvertError(or *domain.OperationError) error {
	if or == nil {
		return nil
	}

	var code codes.Code

	switch or.Code {
	case "TOKEN_EXPIRED", "TOKEN_INVALID", "AUTH_HEADER_MISSING",
		"SESSION_COMPROMISED", "INVALID_GRANT", "INVALID_TOKEN",
		"SESSION_CONTEXT_MISMATCH", "INVALID_CREDENTIALS":
		code = codes.Unauthenticated

	case "BAD_REQUEST", "INVALID_REQUEST", "VALIDATION_ERROR":
		code = codes.InvalidArgument

	case "CONFLICT", "REGISTRATION_FAILED":
		code = codes.AlreadyExists

	case "not_found", "USER_NOT_FOUND":
		code = codes.NotFound

	case "AUTH_SERVICE_ERROR":
		code = codes.Internal

	default:
		code = codes.Internal
	}

	return status.New(code, or.Message).Err()
}
