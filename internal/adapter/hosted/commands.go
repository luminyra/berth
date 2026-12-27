package hosted

import (
	"context"
	"time"

	"github.com/luminyra/isle"
)

// Commands runs host jobs using Isle's command API. The short default
// deadline of the synchronous Exec API cannot accommodate a full tool call.
type Commands struct{ Provider isle.Commander }

var _ isle.Executor = Commands{}

// Exec starts exactly once. An ambiguous status must never replay a job.
func (c Commands) Exec(ctx context.Context, id, line string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, HostTimeout+5*time.Second)
	defer cancel()
	deadline, _ := ctx.Deadline()
	budget := time.Until(deadline)
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if budget < time.Millisecond {
		return "", context.DeadlineExceeded
	}
	job, err := c.Provider.Start(ctx, id, isle.Command{Line: line, Timeout: budget})
	if err != nil {
		return "", err
	}
	finished := false
	defer func() {
		if finished {
			return
		}
		cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer stop()
		_ = c.Provider.Cancel(cleanup, id, job)
	}()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-tick.C:
		}
		status, err := c.Provider.Status(ctx, id, job)
		if err != nil {
			return "", err
		}
		if status.Running {
			continue
		}
		finished = true
		if status.Exit != 0 {
			return "", &isle.CommandError{Exit: status.Exit}
		}
		// Retain the synchronous executor's 1 MiB response bound.
		const limit = 1 << 20
		out, err := c.Provider.Output(ctx, id, job, 0, limit+1)
		if err != nil {
			return "", err
		}
		if len(out) > limit {
			return "", isle.ErrTooLarge
		}
		return string(out), nil
	}
}
