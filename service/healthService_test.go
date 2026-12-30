package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
	"user_service/domain"
)

// mockRepo — заглушка для domain.Repository с настраиваемым поведением Ping.
type mockRepo struct {
	pingFunc func(ctx context.Context) bool
}

func (m *mockRepo) Ping(ctx context.Context) bool {
	if m.pingFunc != nil {
		return m.pingFunc(ctx)
	}
	return true
}

var _ domain.Repository = (*mockRepo)(nil)

// ============================================================================
// TestHealthServiceHealth
// ============================================================================

// SPEC Health Health:
//
//	no_repos                  — пустой список репозиториев: возвращает true (все "здоровы")
//	all_ok                    — все репозитории отвечают: возвращает true
//	one_fails                 — один из репозиториев не отвечает: возвращает false
//	all_fail                  — все репозитории не отвечают: возвращает false
//	ping_slow_timeout         — репозиторий отвечает дольше 5s: возвращает false (timeout)
//	ping_fast                 — репозиторий отвечает мгновенно: возвращает true
//	ping_first_fast_second_slow — первый отвечает быстро, второй долго: возвращает false
//	concurrent_health_calls   — несколько одновременных вызовов Health не вызывают гонок
func TestHealthServiceHealth(t *testing.T) {

	t.Run("no_repos", func(t *testing.T) {
		hs := NewHealthService()

		result := hs.Health()
		if !result {
			t.Error("expected true for empty repos")
		}
	})

	t.Run("all_ok", func(t *testing.T) {
		hs := NewHealthService()
		hs.Add(
			&mockRepo{pingFunc: func(ctx context.Context) bool { return true }},
			&mockRepo{pingFunc: func(ctx context.Context) bool { return true }},
		)

		result := hs.Health()
		if !result {
			t.Error("expected true when all repos are healthy")
		}
	})

	t.Run("one_fails", func(t *testing.T) {
		hs := NewHealthService()
		hs.Add(
			&mockRepo{pingFunc: func(ctx context.Context) bool { return true }},
			&mockRepo{pingFunc: func(ctx context.Context) bool { return false }},
		)

		result := hs.Health()
		if result {
			t.Error("expected false when at least one repo is unhealthy")
		}
	})

	t.Run("all_fail", func(t *testing.T) {
		hs := NewHealthService()
		hs.Add(
			&mockRepo{pingFunc: func(ctx context.Context) bool { return false }},
			&mockRepo{pingFunc: func(ctx context.Context) bool { return false }},
		)

		result := hs.Health()
		if result {
			t.Error("expected false when all repos are unhealthy")
		}
	})

	t.Run("ping_slow_timeout", func(t *testing.T) {
		hs := NewHealthService()
		// Ping блокируется на время дольше 5s — должен сработать timeout контекста.
		hs.Add(
			&mockRepo{pingFunc: func(ctx context.Context) bool {
				<-ctx.Done()
				return false
			}},
		)

		done := make(chan bool, 1)
		go func() {
			done <- hs.Health()
		}()

		select {
		case result := <-done:
			if result {
				t.Error("expected false on ping timeout")
			}
		case <-time.After(10 * time.Second):
			t.Fatal("Health() hung — did not return within timeout")
		}
	})

	t.Run("ping_fast", func(t *testing.T) {
		hs := NewHealthService()
		hs.Add(
			&mockRepo{pingFunc: func(ctx context.Context) bool {
				return true
			}},
		)

		result := hs.Health()
		if !result {
			t.Error("expected true for fast ping")
		}
	})

	t.Run("ping_first_fast_second_slow", func(t *testing.T) {
		hs := NewHealthService()
		hs.Add(
			&mockRepo{pingFunc: func(ctx context.Context) bool { return true }},
			&mockRepo{pingFunc: func(ctx context.Context) bool {
				<-ctx.Done()
				return false
			}},
		)

		done := make(chan bool, 1)
		go func() {
			done <- hs.Health()
		}()

		select {
		case result := <-done:
			if result {
				t.Error("expected false when one repo times out")
			}
		case <-time.After(10 * time.Second):
			t.Fatal("Health() hung — did not return within timeout")
		}
	})

	t.Run("concurrent_health_calls", func(t *testing.T) {
		hs := NewHealthService()
		var callCount atomic.Int64
		repo := &mockRepo{pingFunc: func(ctx context.Context) bool {
			callCount.Add(1)
			return true
		}}
		hs.Add(repo)

		const n = 10
		done := make(chan struct{}, n)
		for i := 0; i < n; i++ {
			go func() {
				result := hs.Health()
				if !result {
					t.Error("expected true from concurrent Health call")
				}
				done <- struct{}{}
			}()
		}

		for i := 0; i < n; i++ {
			<-done
		}

		// Все вызовы Ping должны были выполниться.
		got := callCount.Load()
		if got != int64(n) {
			t.Errorf("expected %d Ping calls, got %d", n, got)
		}
	})

	t.Run("single_repo_ok", func(t *testing.T) {
		hs := NewHealthService()
		pinged := false
		hs.Add(&mockRepo{pingFunc: func(ctx context.Context) bool {
			pinged = true
			return true
		}})

		result := hs.Health()
		if !result {
			t.Error("expected true for single healthy repo")
		}
		if !pinged {
			t.Error("expected Ping to be called")
		}
	})

	t.Run("single_repo_fail", func(t *testing.T) {
		hs := NewHealthService()
		pinged := false
		hs.Add(&mockRepo{pingFunc: func(ctx context.Context) bool {
			pinged = true
			return false
		}})

		result := hs.Health()
		if result {
			t.Error("expected false for single unhealthy repo")
		}
		if !pinged {
			t.Error("expected Ping to be called")
		}
	})

	t.Run("many_repos_all_ok", func(t *testing.T) {
		hs := NewHealthService()
		const n = 20
		for i := 0; i < n; i++ {
			hs.Add(&mockRepo{pingFunc: func(ctx context.Context) bool {
				return true
			}})
		}

		result := hs.Health()
		if !result {
			t.Errorf("expected true for %d healthy repos", n)
		}
	})

	t.Run("many_repos_one_fail", func(t *testing.T) {
		hs := NewHealthService()
		const n = 20
		for i := 0; i < n; i++ {
			if i == n/2 {
				// Один "больной" репозиторий в середине.
				hs.Add(&mockRepo{pingFunc: func(ctx context.Context) bool {
					return false
				}})
			} else {
				hs.Add(&mockRepo{pingFunc: func(ctx context.Context) bool {
					return true
				}})
			}
		}

		result := hs.Health()
		if result {
			t.Errorf("expected false when 1 of %d repos is unhealthy", n)
		}
	})

	t.Run("ping_returns_false_quickly", func(t *testing.T) {
		// Проверяем, что Health() не зависает, когда Ping возвращает false мгновенно.
		hs := NewHealthService()
		hs.Add(
			&mockRepo{pingFunc: func(ctx context.Context) bool { return false }},
			&mockRepo{pingFunc: func(ctx context.Context) bool { return false }},
		)

		done := make(chan bool, 1)
		go func() {
			done <- hs.Health()
		}()

		select {
		case result := <-done:
			if result {
				t.Error("expected false")
			}
		case <-time.After(10 * time.Second):
			t.Fatal("Health() hung — did not return within timeout")
		}
	})
}

// ============================================================================
// TestHealthServiceAdd
// ============================================================================

// SPEC Health Add:
//
//	add_single                — добавление одного репозитория
//	add_multiple              — добавление нескольких репозиториев
//	add_empty                 — добавление пустого списка: nil panic не должно быть
//	add_chained               — цепочечное добавление
//	add_then_health           — добавленные репозитории участвуют в Health()
func TestHealthServiceAdd(t *testing.T) {

	t.Run("add_single", func(t *testing.T) {
		hs := NewHealthService()
		repo := &mockRepo{pingFunc: func(ctx context.Context) bool { return true }}
		hs.Add(repo)

		if len(hs.repos) != 1 {
			t.Errorf("expected 1 repo, got %d", len(hs.repos))
		}
		if hs.repos[0] != repo {
			t.Error("expected the added repo to be stored")
		}
	})

	t.Run("add_multiple", func(t *testing.T) {
		hs := NewHealthService()
		repo1 := &mockRepo{pingFunc: func(ctx context.Context) bool { return true }}
		repo2 := &mockRepo{pingFunc: func(ctx context.Context) bool { return false }}
		repo3 := &mockRepo{pingFunc: func(ctx context.Context) bool { return true }}
		hs.Add(repo1, repo2, repo3)

		if len(hs.repos) != 3 {
			t.Errorf("expected 3 repos, got %d", len(hs.repos))
		}
		for i, r := range []domain.Repository{repo1, repo2, repo3} {
			if hs.repos[i] != r {
				t.Errorf("expected repos[%d] to be the added repo", i)
			}
		}
	})

	t.Run("add_empty", func(t *testing.T) {
		hs := NewHealthService()
		hs.Add()

		if len(hs.repos) != 0 {
			t.Errorf("expected 0 repos after Add(), got %d", len(hs.repos))
		}
	})

	t.Run("add_chained", func(t *testing.T) {
		hs := NewHealthService()
		repo1 := &mockRepo{pingFunc: func(ctx context.Context) bool { return true }}
		repo2 := &mockRepo{pingFunc: func(ctx context.Context) bool { return false }}
		hs.Add(repo1).Add(repo2)

		if len(hs.repos) != 2 {
			t.Errorf("expected 2 repos after chained Add(), got %d", len(hs.repos))
		}
	})

	t.Run("add_then_health", func(t *testing.T) {
		hs := NewHealthService()
		repo := &mockRepo{pingFunc: func(ctx context.Context) bool { return true }}
		hs.Add(repo)

		result := hs.Health()
		if !result {
			t.Error("expected true after adding a healthy repo")
		}
	})

	t.Run("add_mixed_health", func(t *testing.T) {
		hs := NewHealthService()
		hs.Add(
			&mockRepo{pingFunc: func(ctx context.Context) bool { return true }},
			&mockRepo{pingFunc: func(ctx context.Context) bool { return false }},
		)

		result := hs.Health()
		if result {
			t.Error("expected false when one of added repos is unhealthy")
		}
	})
}

// ============================================================================
// TestNewHealthHttpServer
// ============================================================================

// SPEC NewHealthHttpServer:
//
//	server_created            — сервер создаётся без ошибок
//	correct_addr              — адрес по умолчанию 127.0.0.1:8081
//	handler_assigned          — handler не nil
//	healthz_registered        — маршрут /healthz доступен
//	readyz_registered         — маршрут /readyz доступен
func TestNewHealthHttpServer(t *testing.T) {

	t.Run("server_created", func(t *testing.T) {
		hs := NewHealthService()
		server := NewHealthHttpServer(hs)

		if server == nil {
			t.Fatal("expected non-nil server")
		}
	})

	t.Run("correct_addr", func(t *testing.T) {
		hs := NewHealthService()
		server := NewHealthHttpServer(hs)

		if server.Addr != "127.0.0.1:8081" {
			t.Errorf("expected addr 127.0.0.1:8081, got %s", server.Addr)
		}
	})

	t.Run("handler_assigned", func(t *testing.T) {
		hs := NewHealthService()
		server := NewHealthHttpServer(hs)

		if server.Handler == nil {
			t.Fatal("expected non-nil handler")
		}
	})

	t.Run("healthz_registered", func(t *testing.T) {
		hs := NewHealthService()
		server := NewHealthHttpServer(hs)

		req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
		rec := httptest.NewRecorder()
		server.Handler.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Errorf("expected status 200 for /healthz, got %d", rec.Code)
		}
	})

	t.Run("readyz_registered", func(t *testing.T) {
		hs := NewHealthService()
		server := NewHealthHttpServer(hs)

		req := httptest.NewRequest(http.MethodGet, "/readyz", nil)
		rec := httptest.NewRecorder()
		server.Handler.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Errorf("expected status 200 for /readyz, got %d", rec.Code)
		}
	})

	t.Run("both_endpoints_return_same_status", func(t *testing.T) {
		hs := NewHealthService()
		server := NewHealthHttpServer(hs)

		endpoints := []string{"/healthz", "/readyz"}
		for _, ep := range endpoints {
			req := httptest.NewRequest(http.MethodGet, ep, nil)
			rec := httptest.NewRecorder()
			server.Handler.ServeHTTP(rec, req)

			if rec.Code != http.StatusOK {
				t.Errorf("expected status 200 for %s, got %d", ep, rec.Code)
			}
		}
	})

	t.Run("unknown_route_returns_404", func(t *testing.T) {
		hs := NewHealthService()
		server := NewHealthHttpServer(hs)

		req := httptest.NewRequest(http.MethodGet, "/unknown", nil)
		rec := httptest.NewRecorder()
		server.Handler.ServeHTTP(rec, req)

		if rec.Code != http.StatusNotFound {
			t.Errorf("expected status 404 for unknown route, got %d", rec.Code)
		}
	})
}

// ============================================================================
// TestHealthzHandler
// ============================================================================

// SPEC HealthzHandler:
//
//	all_healthy_200           — все репозитории healthy → 200 OK
//	one_unhealthy_503         — один репозиторий unhealthy → 503
//	no_repos_200              — нет репозиториев → 200 OK
//	healthz_vs_readyz_same    — /healthz и /readyz ведут себя одинаково
//	multiple_unhealthy_503    — несколько unhealthy → 503
func TestHealthzHandler(t *testing.T) {

	t.Run("all_healthy_200", func(t *testing.T) {
		hs := NewHealthService()
		hs.Add(
			&mockRepo{pingFunc: func(ctx context.Context) bool { return true }},
			&mockRepo{pingFunc: func(ctx context.Context) bool { return true }},
		)

		server := NewHealthHttpServer(hs)
		req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
		rec := httptest.NewRecorder()
		server.Handler.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Errorf("expected status 200, got %d", rec.Code)
		}
	})

	t.Run("one_unhealthy_503", func(t *testing.T) {
		hs := NewHealthService()
		hs.Add(
			&mockRepo{pingFunc: func(ctx context.Context) bool { return true }},
			&mockRepo{pingFunc: func(ctx context.Context) bool { return false }},
		)

		server := NewHealthHttpServer(hs)
		req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
		rec := httptest.NewRecorder()
		server.Handler.ServeHTTP(rec, req)

		if rec.Code != http.StatusServiceUnavailable {
			t.Errorf("expected status 503, got %d", rec.Code)
		}
	})

	t.Run("no_repos_200", func(t *testing.T) {
		hs := NewHealthService()

		server := NewHealthHttpServer(hs)
		req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
		rec := httptest.NewRecorder()
		server.Handler.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Errorf("expected status 200 for no repos, got %d", rec.Code)
		}
	})

	t.Run("healthz_vs_readyz_same", func(t *testing.T) {
		hs := NewHealthService()
		hs.Add(
			&mockRepo{pingFunc: func(ctx context.Context) bool { return true }},
			&mockRepo{pingFunc: func(ctx context.Context) bool { return false }},
		)

		server := NewHealthHttpServer(hs)

		for _, endpoint := range []string{"/healthz", "/readyz"} {
			req := httptest.NewRequest(http.MethodGet, endpoint, nil)
			rec := httptest.NewRecorder()
			server.Handler.ServeHTTP(rec, req)

			if rec.Code != http.StatusServiceUnavailable {
				t.Errorf("expected status 503 for %s, got %d", endpoint, rec.Code)
			}
		}
	})

	t.Run("multiple_unhealthy_503", func(t *testing.T) {
		hs := NewHealthService()
		const n = 5
		for i := 0; i < n; i++ {
			hs.Add(&mockRepo{pingFunc: func(ctx context.Context) bool { return false }})
		}

		server := NewHealthHttpServer(hs)
		req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
		rec := httptest.NewRecorder()
		server.Handler.ServeHTTP(rec, req)

		if rec.Code != http.StatusServiceUnavailable {
			t.Errorf("expected status 503 for %d unhealthy repos, got %d", n, rec.Code)
		}
	})

	t.Run("readyz_200_when_healthy", func(t *testing.T) {
		hs := NewHealthService()
		hs.Add(&mockRepo{pingFunc: func(ctx context.Context) bool { return true }})

		server := NewHealthHttpServer(hs)
		req := httptest.NewRequest(http.MethodGet, "/readyz", nil)
		rec := httptest.NewRecorder()
		server.Handler.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Errorf("expected status 200 for /readyz when healthy, got %d", rec.Code)
		}
	})
}
