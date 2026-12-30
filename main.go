package main

import (
	"context"
	"fmt"
	"log"
	"log/slog"
	"net/http"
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
	"user_service/initial/handler"
	"user_service/initial/limiter"
	"user_service/initial/middleware"
	"user_service/service"

	"github.com/go-chi/chi/v5"
)

func main() {

	service.HealthCheck(os.Args)

	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	slog.Info("Start app")

	confFile := os.Getenv("CONFIG_FILE")

	configManager := config.NewConfigManager()
	configManager.Init(ctx, confFile)

	configServer := config.NewConfigServer(ctx, configManager.Get().SettingsPort, configManager)
	configServer.Start(ctx, confFile)

	healthService := service.NewHealthService()

	dbCtx, dbCtxCancel := context.WithTimeout(ctx, 5*time.Second)
	defer dbCtxCancel()

	dataBase, err := postgres.NewDataBase(dbCtx, configManager)
	if err != nil {
		log.Fatalf("fail connect database err %v", err)
	} else {
		slog.Info("Database connection success!")
	}

	healthService.Add(dataBase)

	configManager.OnChange("data_base_config", func(ctx context.Context, opt any) {
		dataBase.ChangePool(ctx, &configManager.Get().DataBaseConf)
	})

	userStore := postgres.NewUserStore(dataBase)
	audit := postgres.NewAuditService(dataBase, 100, 30*time.Second, 30*time.Second)
	audit.Init()

	cacheCtx, cacheCtxCancel := context.WithTimeout(ctx, 5*time.Second)
	defer cacheCtxCancel()

	cacheRepo, err := reporedis.NewRepository(cacheCtx, configManager)
	if err != nil {
		log.Fatalf("fail connect cache redis repo err %v", err)
	} else {
		slog.Info("Cache repo connection success!")
	}

	healthService.Add(cacheRepo)

	configManager.OnChange("redis_config", func(ctx context.Context, opt any) {
		cacheRepo.ChangeClient(ctx, &configManager.Get().RedisConf)
	})

	userCacheStore := reporedis.NewUserStore(cacheRepo, audit, 24*time.Hour)
	sessionStore := reporedis.NewSessionStore(cacheRepo, audit, 7*24*time.Hour, configManager)

	tokenUtil := tokens.NewTokenUtil(configManager)

	userService := service.NewUserService(userCacheStore, userStore, sessionStore, audit, tokenUtil, configManager)

	shardLimiter := limiter.NewShardLimiter(10, 1000, 10.0,
		5*time.Minute, 5*time.Minute)

	grpcServer := grpc_server.NewServer(sessionStore, audit, tokenUtil, shardLimiter)
	grpcServer.Register(userService, configManager, audit)

	err = grpcServer.Start(configManager.Get().GRPCConf.Port)
	if err != nil {
		log.Fatalf("fail start grpc server err %v", err)
	} else {
		slog.Info("GRPC server start success!")
	}

	grpcHealthServer := grpc_server.NewHealthServer(healthService)
	err = grpcHealthServer.Start(6061)
	if err != nil {
		log.Fatalf("fail start health grpc server err %v", err)
	} else {
		slog.Info("GRPC health server start success!")
	}

	utilMiddleware := middleware.NewMiddleware(audit, shardLimiter)

	authMiddleware := middleware.NewAuthMiddleware(audit, sessionStore, userStore, configManager, tokenUtil)

	handler := handler.NewAuthHandler(configManager, audit, tokenUtil, userService)

	r := chi.NewRouter()
	r.Use(utilMiddleware.PanicRecovery)
	r.Use(utilMiddleware.TraceControl)
	r.Use(utilMiddleware.Logger)
	r.Use(utilMiddleware.RateLimiterForIp)
	r.Use(authMiddleware.GetImpotantParams)

	r.Route("/user-service/v1", func(r chi.Router) {
		r.Group(func(r chi.Router) {
			r.Use(authMiddleware.CheckInboxAccessToken)

			r.Post("/auth", handler.Authentication)
			r.Post("/logout", handler.Logout)
			r.Post("/logout_all", handler.LogoutAll)
			r.Post("/delete", handler.DeleteUser)
			r.Post("/upt_user_data", handler.UpdateUserData)
			r.Get("/user_data", handler.GetUserData)
		})

		r.Group(func(r chi.Router) {
			r.Post("/sing_in", handler.SingIn)
			r.Post("/reg", handler.RegistrationUser)
			r.Post("/upt_ref_token", handler.UpdateRefreshToken)
		})
	})

	server := &http.Server{
		Addr:    fmt.Sprintf("0.0.0.0:%v", configManager.Get().Port),
		Handler: r,
	}

	go func() {
		if err := server.ListenAndServe(); err != nil {
			slog.Error("fail server work", "err", err)
		}
	}()

	healthServer := service.NewHealthHttpServer(healthService)

	go func() {
		if err := healthServer.ListenAndServe(); err != nil {
			slog.Error("fail health server work", "err", err)
		}
	}()

	<-ctx.Done()

	ctxTimeout, cancelTimeout := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelTimeout()

	var wg sync.WaitGroup

	wg.Go(func() {
		server.Shutdown(ctxTimeout)
	})

	wg.Go(func() {
		healthServer.Shutdown(ctxTimeout)
	})

	wg.Go(func() {
		grpcServer.Shutdown()
	})

	wg.Go(func() {
		grpcHealthServer.Shutdown()
	})

	wg.Go(func() {
		cacheRepo.Shutdown()
	})

	wg.Go(func() {
		audit.Shutdown()
	})

	wg.Go(func() {
		dataBase.Shutdown()
	})

	wg.Go(func() {
		configServer.Shutdown(ctxTimeout)
	})

	wg.Wait()
}
