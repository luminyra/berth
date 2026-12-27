//go:build integration

package limits_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/luminyra/berth/internal/adapter/limits"
	"github.com/luminyra/berth/internal/adapter/persistence/migrations"
	"github.com/luminyra/berth/internal/domain/plugin"
	"github.com/luminyra/cask"
	"github.com/luminyra/cask/casktest"
)

func TestSharedBurst(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	url := casktest.URL(t, "BERTH_TEST_DATABASE_URL")
	const burst = 5
	open := func() (*cask.DB, *limits.Limiter) {
		t.Helper()
		db, err := cask.Open("pgx", cask.PoolConfig{URL: url}, cask.Config{Dialect: cask.Postgres})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		db.Pool().SetMaxOpenConns(4)
		l, err := limits.New(db, 0.5, burst) // one token every two minutes
		if err != nil {
			t.Fatal(err)
		}
		return db, l
	}
	db, a := open()
	if err := db.Migrate(ctx, migrations.FS); err != nil {
		t.Fatal(err)
	}
	_, b := open()
	var passed atomic.Int32
	var wg sync.WaitGroup
	start := make(chan struct{})
	for _, l := range []*limits.Limiter{a, b} {
		for range 12 {
			wg.Go(func() {
				<-start
				err := l.Allow(ctx, "app", "caller")
				if err == nil {
					passed.Add(1)
				} else if !errors.Is(err, plugin.ErrRateLimited) {
					t.Errorf("allow: %v", err)
				}
			})
		}
	}
	close(start)
	wg.Wait()
	if n := passed.Load(); n != burst {
		t.Fatalf("admitted %d calls across two pools, want %d", n, burst)
	}
	if err := b.Allow(ctx, "other", "caller"); err != nil {
		t.Fatalf("different app: %v", err)
	}
	if err := a.Allow(ctx, "app", "other"); err != nil {
		t.Fatalf("different caller: %v", err)
	}
	// Move the bucket's refill time back three minutes. One token, not
	// an entire burst, should be available again.
	if _, err := db.Exec(ctx, `UPDATE call_limits SET full_at_ns = full_at_ns - @elapsed
		WHERE app_id = 'app' AND caller_id = 'caller'`, cask.Args{"elapsed": (3 * time.Minute).Nanoseconds()}); err != nil {
		t.Fatal(err)
	}
	if err := b.Allow(ctx, "app", "caller"); err != nil {
		t.Fatal(err)
	}
	if err := a.Prune(ctx); err != nil {
		t.Fatal(err)
	}
	if err := a.Allow(ctx, "app", "caller"); !errors.Is(err, plugin.ErrRateLimited) {
		t.Fatalf("another token before refill: %v", err)
	}
	if _, err := db.Exec(ctx, "UPDATE call_limits SET full_at_ns = 0"); err != nil {
		t.Fatal(err)
	}
	if err := b.Prune(ctx); err != nil {
		t.Fatal(err)
	}
	if n, err := db.Get[int](ctx, "SELECT count(*) FROM call_limits"); err != nil || n != 0 {
		t.Fatalf("full buckets left after prune: %d, %v", n, err)
	}
}

func TestLimitUnavailable(t *testing.T) {
	t.Parallel()
	// A missing table must never grant a token or report quota exhaustion.
	db := casktest.Open(t, "BERTH_TEST_DATABASE_URL", nil)
	l, err := limits.New(db, 120, 30)
	if err != nil {
		t.Fatal(err)
	}
	if err := l.Allow(t.Context(), "app", "caller"); !errors.Is(err, plugin.ErrUnavailable) || errors.Is(err, plugin.ErrRateLimited) {
		t.Fatalf("missing store: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := l.Allow(ctx, "app", "caller"); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled: %v", err)
	}
}
