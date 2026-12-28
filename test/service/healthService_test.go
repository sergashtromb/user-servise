package service_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
	"user_service/domain"
	"user_service/service"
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

// SPEC HealthService.Health:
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
		hs := service.NewHealthService()

		result := hs.Health()
		if !result {
			t.Error("expected true for empty repos")
		}
	})

	t.Run("all_ok", func(t *testing.T) {
		hs := service.NewHealthService()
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
		hs := service.NewHealthService()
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
		hs := service.NewHealthService()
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
		hs := service.NewHealthService()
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
		hs := service.NewHealthService()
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
		hs := service.NewHealthService()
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
		hs := service.NewHealthService()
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
		hs := service.NewHealthService()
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
		hs := service.NewHealthService()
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
		hs := service.NewHealthService()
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
		hs := service.NewHealthService()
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
		hs := service.NewHealthService()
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
