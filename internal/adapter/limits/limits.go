// Package limits shares each caller's token bucket across berth replicas.
package limits

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/luminyra/berth/internal/application/plugins"
	"github.com/luminyra/berth/internal/domain/plugin"
	"github.com/luminyra/cask"
	"github.com/luminyra/resil"
)

// Limiter uses PostgreSQL's clock so replicas need not agree on the time.
type Limiter struct {
	db    *cask.DB
	step  int64
	burst int
}

var _ plugins.Limiter = (*Limiter)(nil)

// New keeps the rate and burst of resil's keyed limiter, including its
// nanosecond rounding. Each bucket starts full.
func New(db *cask.DB, perMinute float64, burst int) (*Limiter, error) {
	if db == nil || burst < 1 {
		return nil, errors.New("a database and a positive burst are required")
	}
	cfg := resil.LimiterConfig{Rate: perMinute, Per: time.Minute, Burst: burst}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	step := max(int64(math.Round(float64(time.Minute)/perMinute)), 1)
	return &Limiter{db: db, step: step, burst: burst}, nil
}

const nowNS = "(EXTRACT(EPOCH FROM statement_timestamp()) * 1000000000)"

// Allow advances the full-bucket time by one token interval, starting
// from now if already full. PostgreSQL serializes the check and update
// on the caller's row. Rejected calls leave its refill time untouched.
func (l *Limiter) Allow(ctx context.Context, app, caller string) error {
	res, err := l.db.Exec(ctx, `INSERT INTO call_limits (app_id, caller_id, full_at_ns)
		VALUES (@app, @caller, `+nowNS+` + @step)
		ON CONFLICT (app_id, caller_id) DO UPDATE
		SET full_at_ns = GREATEST(call_limits.full_at_ns + @step, EXCLUDED.full_at_ns)
		WHERE call_limits.full_at_ns <= `+nowNS+` + CAST(@step AS numeric) * @remaining`,
		cask.Args{"app": app, "caller": caller, "step": l.step, "remaining": l.burst - 1})
	var n int64
	if err == nil {
		n, err = res.RowsAffected()
	}
	if err != nil {
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		return fmt.Errorf("%w: check call limit: %w", plugin.ErrUnavailable, err)
	}
	if n == 0 {
		return plugin.ErrRateLimited
	}
	return nil
}

// Prune forgets only full buckets, which are equivalent to new ones.
func (l *Limiter) Prune(ctx context.Context) error {
	_, err := l.db.Exec(ctx, "DELETE FROM call_limits WHERE full_at_ns <= "+nowNS)
	return err
}
