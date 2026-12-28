package grpc_server

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"sync"
	"time"
	"user_service/config"
	"user_service/domain"
	grpc_handler "user_service/grpc/handler"
	grpc_middlware "user_service/grpc/middleware"
	"user_service/infrastructure/tokens"
	"user_service/initial/limiter"
	authpb "user_service/proto/user_service/v1"
	"user_service/service"

	"google.golang.org/grpc"
)

type Server struct {
	serv *grpc.Server
	list net.Listener
	mu   sync.Mutex
}

func NewServer(ss domain.SessionStore, audit domain.AuditService, tt *tokens.TokenUtil, ls limiter.ShardRateLimiter) *Server {

	controlI := grpc_middlware.NewControlInterceptor(audit, ls)
	authI := grpc_middlware.NewAuthInterceptor(audit, ss, tt)

	return &Server{
		serv: grpc.NewServer(
			grpc.ChainUnaryInterceptor(
				controlI.RateLimiter,
				controlI.TraceId,
				controlI.LogRequest,
				controlI.Recovery,
				authI.SetOperationContext,
				authI.CheckAuth,
			),
		),
	}
}

func (s *Server) Register(us *service.UserService, cm *config.ConfigManager, audit domain.AuditService) {
	handler := grpc_handler.NewAuthHandler(us, cm, audit)
	authpb.RegisterUserServiceServer(s.serv, handler)
}

func (s *Server) Start(port int) error {

	list, err := net.Listen("tcp", fmt.Sprintf(":%v", port))
	if err != nil {
		return err
	}

	s.list = list

	go func() {
		if err := s.serv.Serve(s.list); err != nil && !errors.Is(err, net.ErrClosed) {
			slog.Error("fail listener", "err", err)
		}
	}()

	return nil
}

func (s *Server) Shutdown() {

	done := make(chan struct{}, 1)

	timer := time.NewTimer(5 * time.Second)

	go func() {
		s.serv.GracefulStop()
		timer.Stop()
		close(done)
	}()

	select {
	case <-done:
		return
	case <-timer.C:
		slog.Error("fail grace stop!!!")
		s.serv.Stop()
		return
	}
}

func (s *Server) SwitchPort(port int) error {

	newList, err := net.Listen("tcp", fmt.Sprintf(":%v", port))
	if err != nil {
		return err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	oldList := s.list
	s.list = newList

	go func() {
		if err := s.serv.Serve(newList); err != nil && !errors.Is(err, net.ErrClosed) {
			slog.Error("fail listener", "err", err)
		}
	}()

	err = oldList.Close()
	if err != nil && !errors.Is(err, net.ErrClosed) {
		slog.Error("fail close connection", "err", err)
		return err
	}

	return nil
}
