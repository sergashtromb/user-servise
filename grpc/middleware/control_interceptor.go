package grpc_middlware

import (
	"context"
	"fmt"
	"user_service/domain"
	constants "user_service/grpc/const"
	"user_service/initial/limiter"
	"uuid"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

type ControlInterceptor struct {
	audit   domain.AuditService
	limiter limiter.ShardRateLimiter
}

func NewControlInterceptor(audit domain.AuditService, ls limiter.ShardRateLimiter) *ControlInterceptor {
	return &ControlInterceptor{
		audit:   audit,
		limiter: ls,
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

func (ci *ControlInterceptor) RateLimiter(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {

	md, ok := metadata.FromIncomingContext(ctx)
	if !ok {
		return nil, ErrDontHaveMetadata
	}

	ip := GetFromMD(md, constants.RealIp)
	if ip == "" {
		return nil, ErrDontHaveMetadata
	}

	if ok := ci.limiter.Allow(ip); !ok {
		return nil, ErrTooManyRequests
	}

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

	switch or.StatusCode {
	case 401:
		code = codes.Unauthenticated
	case 400:
		code = codes.InvalidArgument
	case 404:
		code = codes.NotFound
	case 409:
		code = codes.AlreadyExists
	case 415:
		code = codes.InvalidArgument
	case 500:
		code = codes.Internal
	default:
		code = codes.Internal
	}

	st := status.New(code, or.Message)

	info := &errdetails.ErrorInfo{
		Reason: or.Code,
		Domain: "user_service",
		Metadata: map[string]string{
			"error": or.Err,
		},
	}
	if or.WWWAns != "" {
		info.Metadata["www-authenticate"] = or.WWWAns
	}

	stWithDetails, err := st.WithDetails(info)
	if err != nil {
		return st.Err()
	}

	return stWithDetails.Err()
}
