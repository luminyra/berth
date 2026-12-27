package hosted_test

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/luminyra/berth/internal/adapter/hosted"
	"github.com/luminyra/isle"
)

type slowCommander struct {
	isle.Commander
	starts, stops int
	timeout       time.Duration
}

func (c *slowCommander) Start(_ context.Context, _ string, cmd isle.Command) (string, error) {
	c.starts++
	c.timeout = cmd.Timeout
	return "job", nil
}

func (*slowCommander) Status(context.Context, string, string) (isle.CommandStatus, error) {
	return isle.CommandStatus{Running: true}, nil
}

func (c *slowCommander) Cancel(ctx context.Context, _, _ string) error {
	if ctx.Err() == nil {
		c.stops++
	}
	return ctx.Err()
}

func TestCommandBudget(t *testing.T) {
	for _, tc := range []struct {
		name          string
		timeout, want time.Duration
	}{
		{"caller", 2 * time.Second, 2 * time.Second},
		{"host", 2 * time.Minute, hosted.HostTimeout + 5*time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), tc.timeout)
				defer cancel()
				p := &slowCommander{}
				_, err := (hosted.Commands{Provider: p}).Exec(ctx, "cell", "run")
				if !errors.Is(err, context.DeadlineExceeded) || p.starts != 1 || p.stops != 1 || p.timeout != tc.want {
					t.Fatalf("command: %+v, %v", p, err)
				}
			})
		})
	}
}
