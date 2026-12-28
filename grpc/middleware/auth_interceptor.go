package grpc_middlware

import (
	"context"
	"encoding/hex"
	"user_service/domain"
	constants "user_service/grpc/const"
	"user_service/infrastructure/reporedis/custerr"
	"user_service/infrastructure/tokens"
	authpb "user_service/proto/user_service/v1"
	"uuid"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

var ErrDontHaveMetadata = status.Error(codes.InvalidArgument, "metadata don't have access token")
var ErrTooManyRequests = status.Error(codes.ResourceExhausted, "too many requests from this ip")

type AuthInterceptor struct {
	audit        domain.AuditService
	sessionStore domain.SessionStore
	tokenUtil    *tokens.TokenUtil
}

func NewAuthInterceptor(audit domain.AuditService, sessionStore domain.SessionStore,
	tokenUtil *tokens.TokenUtil) *AuthInterceptor {
	return &AuthInterceptor{
		audit:        audit,
		sessionStore: sessionStore,
		tokenUtil:    tokenUtil,
	}
}

func (authi *AuthInterceptor) SetOperationContext(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {

	traceId, ok := ctx.Value(domain.TraceKey).(string)
	if !ok {
		traceId = ""
	}

	oc := domain.NewOperationContext(ctx, traceId)

	md, ok := metadata.FromIncomingContext(ctx)
	if !ok {
		return nil, ErrDontHaveMetadata
	}

	ip := GetFromMD(md, constants.RealIp)
	if ip == "" {
		return nil, ErrDontHaveMetadata
	}
	oc.Ip = ip

	agent := GetFromMD(md, constants.Agent)
	if agent == "" {
		return nil, ErrDontHaveMetadata
	}
	oc.Agent = agent

	deviceId := GetFromMD(md, constants.DeviceId)
	if deviceId == "" {
		return nil, ErrDontHaveMetadata
	}
	oc.DeviceId = deviceId

	newCtx := context.WithValue(ctx, domain.OperCtxKey, oc)

	return handler(newCtx, req)
}

func (authi *AuthInterceptor) CheckAuth(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {

	switch info.FullMethod {
	case authpb.UserService_Registration_FullMethodName, authpb.UserService_SingIn_FullMethodName,
		authpb.UserService_UpdateRefreshToken_FullMethodName:
		return handler(ctx, req)
	default:
	}

	oc, ok := ctx.Value(domain.OperCtxKey).(*domain.OperationContext)
	if !ok {
		return nil, ErrDontHaveMetadata
	}

	md, ok := metadata.FromIncomingContext(ctx)
	if !ok {
		return nil, ErrDontHaveMetadata
	}

	authToken := GetFromMD(md, constants.Access)
	if authToken == "" {
		return nil, ConvertError(&domain.ErrTokenInvalidMsg)
	}

	token, ok := domain.GetBearerData(authToken)
	if !ok {
		return nil, ConvertError(&domain.ErrTokenInvalidMsg)
	}

	if token == "" {
		return nil, ConvertError(&domain.ErrTokenInvalidMsg)
	}

	tokenData, errValid := authi.tokenUtil.ValidAccessToken(token)
	if tokens.ErrExpToken.Is(errValid) {

		return nil, ConvertError(&domain.ErrTokenExpiredHandler)

	} else if tokens.ErrFutureDateToken.Is(errValid) {
		// Token with iat in future — revoke session
		sserr := authi.sessionStore.DeleteByRefresh(oc.Ctx, tokenData.UserId, tokenData.FamilyId)
		if sserr != nil {
			srterr := sserr.Error()
			event := domain.NewFailedEvent(domain.EventAutheticationFailed, domain.EventPlaceAuthMiddleware,
				&srterr, "", oc.TraceId)
			authi.audit.Log(oc.Ctx, event)
		}

		return nil, ConvertError(&domain.ErrTokenReuseDetected)

	} else if errValid != nil {

		return nil, ConvertError(&domain.ErrTokenInvalidMsg)
	}

	if tokenData.UserId == uuid.Nil() || tokenData.FamilyId == uuid.Nil() ||
		tokenData.Agent == "" || tokenData.DeviceId == "" {
		return nil, ConvertError(&domain.ErrTokenInvalidMsg)
	}

	session, err := authi.sessionStore.GetSessionByFamilyId(oc.Ctx, tokenData.UserId, tokenData.FamilyId)
	if err != nil {
		if custerr.ErrNotFound.Is(err) {
			return nil, ConvertError(&domain.ErrSessionInvalid)
		}
		return nil, ConvertError(&domain.ErrInternalServerError)
	}

	if session == nil {
		return nil, ConvertError(&domain.ErrSessionInvalid)
	}

	userId := tokenData.UserId
	familyId := tokenData.FamilyId
	if oc.Ip == "" || oc.DeviceId == "" || oc.Agent == "" || userId == uuid.Nil() || familyId == uuid.Nil() {
		return nil, ConvertError(&domain.ErrTokenInvalidMsg)
	}

	// Check session context: compare with token claims first
	if session.UserId != userId || session.Agent != tokenData.Agent || session.DeviceId != tokenData.DeviceId {
		sserr := authi.sessionStore.DeleteByRefresh(oc.Ctx, userId, familyId)
		if sserr != nil {
			srterr := sserr.Error()
			event := domain.NewFailedEvent(domain.EventAutheticationFailed, domain.EventPlaceAuthMiddleware,
				&srterr, "", oc.TraceId)
			authi.audit.Log(oc.Ctx, event)
		}
		return nil, ConvertError(&domain.ErrTokenReuseDetected)
	}

	// Check session context: compare with request headers
	if session.Agent != oc.Agent || session.DeviceId != oc.DeviceId {
		sserr := authi.sessionStore.DeleteByRefresh(oc.Ctx, userId, familyId)
		if sserr != nil {
			srterr := sserr.Error()
			event := domain.NewFailedEvent(domain.EventAutheticationFailed, domain.EventPlaceAuthMiddleware,
				&srterr, "", oc.TraceId)
			authi.audit.Log(oc.Ctx, event)
		}
		return nil, ConvertError(&domain.ErrSessionContextMismatch)
	}

	// Update IP if changed
	if session.Ip != oc.Ip {
		err := authi.sessionStore.UpdateIpAdress(oc.Ctx, session.UserId, familyId, oc.Ip)
		if err != nil {
			srterr := err.Error()
			event := domain.NewFailedEvent(domain.EventAutheticationFailed, domain.EventPlaceAuthMiddleware,
				&srterr, oc.Hexid, oc.TraceId)
			authi.audit.Log(oc.Ctx, event)
		}
	}

	oc.UserId = userId
	oc.Hexid = hex.EncodeToString(userId[:])
	oc.FamilyId = familyId

	return handler(ctx, req)
}
