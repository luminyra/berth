package hosted

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/luminyra/berth/internal/application/plugins"
	"github.com/luminyra/berth/internal/domain/plugin"
)

func loadedTools(raw json.RawMessage, requireEvents bool) ([]plugin.Tool, error) {
	var loaded struct {
		Tools []hostTool `json:"tools"`
		Event bool       `json:"event"`
	}
	if err := json.Unmarshal(raw, &loaded); err != nil {
		return nil, err
	}
	if requireEvents && !loaded.Event {
		return nil, errors.New("berth.events requires an event hook")
	}
	return toolsOf(loaded.Tools), nil
}

// Event runs a delivery in the same isolated cell as the install's tools.
// Only the queue retries a failed or unacknowledged attempt.
func (p *Pool) Event(ctx context.Context, t plugins.Target, event json.RawMessage) error {
	stop := p.beginCall()
	defer stop()
	l, err := p.cell(ctx, t)
	if err != nil {
		return err
	}
	defer l.release()
	return l.Event(ctx, event)
}

func eventTimeout(ctx context.Context) int64 {
	if d, ok := ctx.Deadline(); ok {
		return max(1, min(HostTimeout, time.Until(d)).Milliseconds())
	}
	return HostTimeout.Milliseconds()
}

func (c *processCell) Event(ctx context.Context, event json.RawMessage) error {
	return eventAck(c.request(ctx, "event", map[string]any{"event": event, "ms": eventTimeout(ctx)}))
}

func (c *isleCell) Event(ctx context.Context, event json.RawMessage) error {
	return eventAck(c.run(ctx, Job{Event: event, MS: eventTimeout(ctx)}))
}

// An older sandbox image may interpret an unknown job as a tool call.
// Its response must not acknowledge the event.
func eventAck(raw json.RawMessage, err error) error {
	if err != nil {
		return err
	}
	var ack struct {
		Delivered bool `json:"delivered"`
	}
	if err := json.Unmarshal(raw, &ack); err != nil {
		return err
	}
	if !ack.Delivered {
		return errors.New("the host did not acknowledge the event")
	}
	return nil
}
