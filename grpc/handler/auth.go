package user_service_grpc

import (
	authpb "user_service/proto/user_service/v1"
	"user_service/service"
)

type AuthHandler struct {
	authpb.UnimplementedUserServiceServer
	us *service.UserService
}

func NewAuthHandler(us *service.UserService) *AuthHandler {
	return &AuthHandler{
		us: us,
	}
}
