package grpc_handler

import (
	"context"
	"user_service/config"
	"user_service/domain"
	grpc_middlware "user_service/grpc/middleware"
	"user_service/pkg/opt"
	authpb "user_service/proto/user_service/v1"
	"user_service/service"

	"google.golang.org/protobuf/types/known/emptypb"
)

type AuthHandler struct {
	authpb.UnimplementedUserServiceServer
	us    *service.UserService
	cm    *config.ConfigManager
	audit domain.AuditService
}

func NewAuthHandler(us *service.UserService, cm *config.ConfigManager, audit domain.AuditService) *AuthHandler {
	return &AuthHandler{
		us:    us,
		cm:    cm,
		audit: audit,
	}
}

func (ah *AuthHandler) UpdateRefreshToken(ctx context.Context, req *authpb.RefreshTokenRequest) (*authpb.AuthResponse, error) {

	oc, ok := ctx.Value(domain.OperCtxKey).(*domain.OperationContext)
	if !ok {
		return nil, grpc_middlware.ConvertError(&domain.ErrInternalServerError)
	}

	if req == nil || req.RefreshToken == "" {
		return nil, grpc_middlware.ConvertError(&domain.ErrRefreshTokenRequired)
	}

	tokens, err := ah.us.UpdateRefreshToken(oc, req.RefreshToken)
	if err != nil {
		ah.logFailedEvent(oc.Ctx, domain.EventUpdateVersionTokenFailed, err.Err, oc.Hexid, oc.TraceId)
		return nil, grpc_middlware.ConvertError(err)
	}

	ah.logSuccessEvent(oc, domain.EventUpdateVersionTokenSuccess)

	return &authpb.AuthResponse{
		AccessToken:  tokens.AccessToken,
		RefreshToken: tokens.RefreshToken,
		ExpiresIn:    int32(ah.cm.Get().TokenConf.AccessLifeTime) * 60,
		TokenType:    "Bearer",
	}, nil

}

func (ah *AuthHandler) Registration(ctx context.Context, req *authpb.RegistrationRequest) (*authpb.AuthResponse, error) {

	oc, ok := ctx.Value(domain.OperCtxKey).(*domain.OperationContext)
	if !ok {
		return nil, grpc_middlware.ConvertError(&domain.ErrInternalServerError)
	}

	oc.UserData = &domain.User{
		UserName: req.GetUsername(),
		Password: req.GetPassword(),
		Email:    req.GetEmail(),
		Phone:    req.GetPhone(),
	}

	tokens, err := ah.us.RegistrationUser(oc)
	if err != nil {
		ah.logFailedEvent(oc.Ctx, domain.EventRegistrationFailed, err.Err, oc.Hexid, oc.TraceId)
		return nil, grpc_middlware.ConvertError(err)
	}

	ah.logSuccessEvent(oc, domain.EventRegistrationSucces)

	return &authpb.AuthResponse{
		AccessToken:  tokens.AccessToken,
		RefreshToken: tokens.RefreshToken,
		ExpiresIn:    int32(ah.cm.Get().TokenConf.AccessLifeTime) * 60,
		TokenType:    "Bearer",
	}, nil
}

func (ah *AuthHandler) SingIn(ctx context.Context, req *authpb.SingInRequest) (*authpb.AuthResponse, error) {

	oc, ok := ctx.Value(domain.OperCtxKey).(*domain.OperationContext)
	if !ok {
		return nil, grpc_middlware.ConvertError(&domain.ErrInternalServerError)
	}

	oc.UserData = &domain.User{
		UserName: req.GetUsername(),
		Password: req.GetPassword(),
		Email:    req.GetEmail(),
		Phone:    req.GetPhone(),
	}

	tokens, err := ah.us.SingIn(oc)
	if err != nil {
		ah.logFailedEvent(oc.Ctx, domain.EventLoginFailed, err.Err, oc.Hexid, oc.TraceId)
		return nil, grpc_middlware.ConvertError(err)
	}

	ah.logSuccessEvent(oc, domain.EventLoginSucces)

	return &authpb.AuthResponse{
		AccessToken:  tokens.AccessToken,
		RefreshToken: tokens.RefreshToken,
		ExpiresIn:    int32(ah.cm.Get().TokenConf.AccessLifeTime) * 60,
		TokenType:    "Bearer",
	}, nil
}

func (ah *AuthHandler) Authentication(ctx context.Context, req *emptypb.Empty) (*emptypb.Empty, error) {
	return &emptypb.Empty{}, nil
}

func (ah *AuthHandler) GetUserData(ctx context.Context, req *emptypb.Empty) (*authpb.UserDataResponse, error) {

	oc, ok := ctx.Value(domain.OperCtxKey).(*domain.OperationContext)
	if !ok {
		return nil, grpc_middlware.ConvertError(&domain.ErrInternalServerError)
	}

	user, err := ah.us.GetUserData(oc)
	if err != nil {
		ah.logFailedEvent(oc.Ctx, domain.EventGetUserFailed, err.Err, oc.Hexid, oc.TraceId)
		return nil, grpc_middlware.ConvertError(err)
	}

	ah.logSuccessEvent(oc, domain.EventGetUserSuccess)

	return &authpb.UserDataResponse{
		Username:  &user.Username,
		Email:     &user.Email,
		Phone:     &user.Phone,
		CreatedAt: user.CreatedAt.Unix(),
	}, nil
}

func (ah *AuthHandler) UpdateUserData(ctx context.Context, req *authpb.UpdateUserDataRequest) (*emptypb.Empty, error) {

	oc, ok := ctx.Value(domain.OperCtxKey).(*domain.OperationContext)
	if !ok {
		return nil, grpc_middlware.ConvertError(&domain.ErrInternalServerError)
	}

	userOpt := newUserOptFromProto(req)
	if !userOpt.UserName.Define && !userOpt.Email.Define && !userOpt.Phone.Define && !userOpt.IsDeleted.Define {
		return nil, grpc_middlware.ConvertError(&domain.ErrInvalidBodyFields)
	}

	if err := ah.us.UpdateUserData(oc, userOpt); err != nil {
		ah.logFailedEvent(oc.Ctx, domain.EventUpdateUserFailed, err.Err, oc.Hexid, oc.TraceId)
		return nil, grpc_middlware.ConvertError(err)
	}

	ah.logSuccessEvent(oc, domain.EventUpdateUserSuccess)

	return &emptypb.Empty{}, nil
}

func (ah *AuthHandler) DeleteUser(ctx context.Context, req *emptypb.Empty) (*emptypb.Empty, error) {

	oc, ok := ctx.Value(domain.OperCtxKey).(*domain.OperationContext)
	if !ok {
		return nil, grpc_middlware.ConvertError(&domain.ErrInternalServerError)
	}

	if err := ah.us.DeleteUser(oc); err != nil {
		ah.logFailedEvent(oc.Ctx, domain.EventDeletedUserFailed, err.Err, oc.Hexid, oc.TraceId)
		return nil, grpc_middlware.ConvertError(err)
	}

	ah.logSuccessEvent(oc, domain.EventDeletedUserSuccess)

	return &emptypb.Empty{}, nil
}

func (ah *AuthHandler) Logout(ctx context.Context, req *emptypb.Empty) (*emptypb.Empty, error) {

	oc, ok := ctx.Value(domain.OperCtxKey).(*domain.OperationContext)
	if !ok {
		return nil, grpc_middlware.ConvertError(&domain.ErrInternalServerError)
	}

	if _, err := ah.us.Logout(oc); err != nil {
		ah.logFailedEvent(oc.Ctx, domain.EventLogoutFailed, err.Err, oc.Hexid, oc.TraceId)
		return nil, grpc_middlware.ConvertError(err)
	}

	ah.logSuccessEvent(oc, domain.EventLogoutSuccess)

	return &emptypb.Empty{}, nil
}

func (ah *AuthHandler) LogoutAll(ctx context.Context, req *emptypb.Empty) (*emptypb.Empty, error) {

	oc, ok := ctx.Value(domain.OperCtxKey).(*domain.OperationContext)
	if !ok {
		return nil, grpc_middlware.ConvertError(&domain.ErrInternalServerError)
	}

	if err := ah.us.LogoutAll(oc); err != nil {
		ah.logFailedEvent(oc.Ctx, domain.EventLogoutAllFailed, err.Err, oc.Hexid, oc.TraceId)
		return nil, grpc_middlware.ConvertError(err)
	}

	ah.logSuccessEvent(oc, domain.EventLogoutAllSuccess)

	return &emptypb.Empty{}, nil
}

// newStringField конвертирует optional-поле protobuf (*string) в opt.Field[string].
//
//	value == nil  → поле не передано (Define = false);
//	value != nil  → поле передано (Define = true), Valid = (*value != "").
func newStringField(value *string) opt.Field[string] {
	if value == nil {
		return opt.Field[string]{}
	}

	return opt.Field[string]{
		Value:  *value,
		Define: true,
		Valid:  *value != "",
	}
}

// newUserOptFromProto конвертирует *authpb.UpdateUserDataRequest в *domain.UserOpt.
//
// В proto поля username/email/phone объявлены как optional, поэтому в Go они
// представлены указателями *string: nil означает, что клиент поле не передал.
// Пустая строка трактуется как переданное, но невалидное значение:
// для username это даст ErrValidationUsernameRequired в сервисе,
// для email/phone — очистку значения (NULL) в хранилище.
func newUserOptFromProto(req *authpb.UpdateUserDataRequest) *domain.UserOpt {
	userOpt := &domain.UserOpt{}
	if req == nil {
		return userOpt
	}

	userOpt.UserName = newStringField(req.Username)
	userOpt.Email = newStringField(req.Email)
	userOpt.Phone = newStringField(req.Phone)

	return userOpt
}

func (ah *AuthHandler) logSuccessEvent(oc *domain.OperationContext, eventType domain.EventType) {
	event := domain.NewSuccessEvent(eventType, domain.EventPlaceHandler, oc.Hexid, oc.TraceId)
	ah.audit.Log(oc.Ctx, event)
}

func (ah *AuthHandler) logFailedEvent(ctx context.Context, eventType domain.EventType, errMsg, entId, traceId string) {
	event := domain.NewFailedEvent(eventType, domain.EventPlaceHandler,
		&errMsg, entId, traceId)
	ah.audit.Log(ctx, event)
}
