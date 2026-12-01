package grpc_server

import (
	"net"
	"strconv"
	"sync"
	"user_service/config"
	grpc_handler "user_service/grpc/handler"
	grpc_middlware "user_service/grpc/middleware"
	authpb "user_service/proto/user_service/v1"

	"google.golang.org/grpc"
)

type ServerManager struct {
	currServer *Server
	mu         sync.Mutex
}

func NewServerManager(ai *grpc_middlware.AuthInterceptor, ci *grpc_middlware.ControlInterceptor,
	ah *grpc_handler.AuthHandler, cm *config.ConfigManager) *ServerManager {

	server := NewServer(ai, ci, ah, cm.Get().GRPCConf.Port)

	return &ServerManager{
		currServer: server,
	}
}

func (sm *ServerManager) Start() error {
	return sm.currServer.Start()
}

// TODO make switch port method

func (sm *ServerManager) Shutdown() error {
	return sm.currServer.Shutdown()
}

type Server struct {
	*authpb.UnimplementedUserServiceServer
	ai   *grpc_middlware.AuthInterceptor
	ci   *grpc_middlware.ControlInterceptor
	ah   *grpc_handler.AuthHandler
	serv *grpc.Server
	port int
}

func NewServer(ai *grpc_middlware.AuthInterceptor, ci *grpc_middlware.ControlInterceptor, ah *grpc_handler.AuthHandler, port int) *Server {
	serv := grpc.NewServer(
		grpc.ChainUnaryInterceptor(
			ci.TraceId,
			ci.LogRequest,
			ci.Recovery,
			ai.SetOperationContext,
			ai.CheckAuth,
		),
	)
	return &Server{
		ai:   ai,
		ci:   ci,
		ah:   ah,
		port: port,
		serv: serv,
	}
}

func (s *Server) Register() {
	authpb.RegisterUserServiceServer(s.serv, s.ah)
}

func (s *Server) Start() error {
	lis, err := net.Listen("tcp", ":"+strconv.Itoa(s.port))
	if err != nil {
		return err
	}

	return s.serv.Serve(lis)
}

func (s *Server) Shutdown() error {
	s.serv.GracefulStop()
	return nil
}
