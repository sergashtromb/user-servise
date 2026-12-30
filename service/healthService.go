package service

import (
	"context"
	"net/http"
	"os"
	"sync"
	"time"
	"user_service/domain"

	"github.com/go-chi/chi/v5"
)

type HealthService struct {
	repos []domain.Repository
}

func NewHealthService() *HealthService {
	return &HealthService{
		repos: make([]domain.Repository, 0),
	}
}

func (hs *HealthService) Repos() []domain.Repository {
	return hs.repos
}

func (hs *HealthService) Add(repo ...domain.Repository) *HealthService {
	hs.repos = append(hs.repos, repo...)
	return hs
}

func (hs *HealthService) Health() bool {

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var wg sync.WaitGroup
	var sc sync.Once

	notReady := make(chan struct{}, 1)
	closed := make(chan struct{}, 1)

	for _, val := range hs.repos {
		wg.Go(func() {
			if ok := val.Ping(ctx); !ok {
				sc.Do(func() {
					close(notReady)
				})
			}
		})
	}

	go func() {
		wg.Wait()
		close(closed)
	}()

	select {
	case <-notReady:
		cancel()
		return false
	case <-ctx.Done():
		return false
	case <-closed:
		return true
	}

}

func HealthCheck(args []string) {
	if len(args) > 1 && args[1] == "healthcheck" {
		client := http.Client{Timeout: 2 * time.Second}
		resp, err := client.Get("http://localhost:8081/healthz")
		if err != nil {
			os.Exit(1)
		}
		defer resp.Body.Close()

		if resp.StatusCode != http.StatusOK {
			os.Exit(1)
		}
		os.Exit(0)
	}
}

func NewHealthHttpServer(hs *HealthService) *http.Server {

	r := chi.NewRouter()
	r.Get("/healthz", hs.HealthzHandler)
	r.Get("/readyz", hs.HealthzHandler)

	return &http.Server{
		Addr:    "127.0.0.1:8081",
		Handler: r,
	}
}

func (hs *HealthService) HealthzHandler(w http.ResponseWriter, r *http.Request) {
	if hs.Health() {
		w.WriteHeader(http.StatusOK)
	} else {
		w.WriteHeader(http.StatusServiceUnavailable)
	}
}
