package grpc_server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"time"
	"user_service/service"

	"google.golang.org/grpc"
	"google.golang.org/grpc/health/grpc_health_v1"
)

type HealthServer struct {
	grpc_health_v1.UnimplementedHealthServer
	hs   *service.HealthService
	serv *grpc.Server
	list net.Listener
}

func NewHealthServer(hs *service.HealthService) *HealthServer {

	hServer := &HealthServer{
		hs:   hs,
		serv: grpc.NewServer(),
	}

	grpc_health_v1.RegisterHealthServer(hServer.serv, hServer)

	return hServer
}

func (s *HealthServer) Start(port int) error {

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

func (s *HealthServer) Shutdown() {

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

func (hServer *HealthServer) Check(ctx context.Context, req *grpc_health_v1.HealthCheckRequest) (*grpc_health_v1.HealthCheckResponse, error) {
	if hServer.hs.Health() {
		return &grpc_health_v1.HealthCheckResponse{
			Status: grpc_health_v1.HealthCheckResponse_SERVING,
		}, nil
	} else {
		return &grpc_health_v1.HealthCheckResponse{
			Status: grpc_health_v1.HealthCheckResponse_NOT_SERVING,
		}, nil
	}
}
