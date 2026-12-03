package main

import (
	"context"
	"log"
	"log/slog"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"
	"user_service/config"
	grpc_server "user_service/grpc/server"
	"user_service/infrastructure/postgres"
	"user_service/infrastructure/reporedis"
	"user_service/infrastructure/tokens"
	"user_service/service"
)

func main() {

	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	slog.Info("Start app")

	confFile := os.Getenv("CONFIG_FILE")

	configManager := config.NewConfigManager()
	configServer := config.NewConfigServer(ctx, 8081, configManager)

	configServer.Start(ctx, confFile)

	dbCtx, dbCtxCancel := context.WithTimeout(ctx, 5*time.Second)
	defer dbCtxCancel()

	dataBase, err := postgres.NewDataBase(dbCtx, configManager)
	if err != nil {
		log.Fatalf("fail connect database err %v", err)
	}

	userStore := postgres.NewUserStore(dataBase)
	audit := postgres.NewAuditService(dataBase, 100, 5*time.Minute, 5*time.Minute)
	audit.Init()

	cacheCtx, cacheCtxCancel := context.WithTimeout(ctx, 5*time.Second)
	defer cacheCtxCancel()

	cacheRepo, err := reporedis.NewRepository(cacheCtx, configManager)
	if err != nil {
		log.Fatalf("fail connect cache redis repo err %v", err)
	}

	userCacheStore := reporedis.NewUserStore(cacheRepo, audit, 24*time.Hour)
	sessionStore := reporedis.NewSessionStore(cacheRepo, audit, 7*24*time.Hour, configManager)

	tokenUtil := tokens.NewTokenUtil(configManager)

	userService := service.NewUserService(userCacheStore, userStore, sessionStore, audit, tokenUtil, configManager)

	grpcServer := grpc_server.NewServer(sessionStore, audit, tokenUtil)
	grpcServer.Register(userService, configManager)

	err = grpcServer.Start(configManager.Get().GRPCConf.Port)
	if err != nil {
		log.Fatalf("fail start grpc server err %v", err)
	}

	<-ctx.Done()

	ctxTimeout, cancelTimeout := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelTimeout()

	var wg sync.WaitGroup

	wg.Go(func() {

		grpcServer.Shutdown()

		cacheRepo.Shutdown()
		audit.Shutdown()
		dataBase.Shutdown()

		configServer.Shutdown(ctxTimeout)
	})

	wg.Wait()
}
