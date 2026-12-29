package hosted

import (
	"context"
	"time"
)

// Status is a safe, non-secret snapshot for Berth's operator console. It
// intentionally omits cache keys, install IDs, instance IDs and credentials.
type Status struct {
	Mode        string       `json:"mode"`
	Isolation   string       `json:"isolation"`
	Network     string       `json:"network"`
	MaxCells    int          `json:"max_cells"`
	IdleSeconds int64        `json:"idle_seconds"`
	LocalCells  int          `json:"local_cells"`
	ActiveCalls int64        `json:"active_calls"`
	Shared      *SharedStats `json:"shared,omitempty"`
}

// SharedStats contains aggregate cache state only. No tenant or sandbox
// identifiers are returned to the browser.
type SharedStats struct {
	Cells     int  `json:"cells"`
	Instances int  `json:"instances"`
	BusyCells int  `json:"busy_cells"`
	Jobs      int  `json:"jobs"`
	Healthy   bool `json:"healthy"`
}

type ReapResult struct {
	LocalCells  int `json:"local_cells"`
	SharedCells int `json:"shared_cells"`
}

// Status returns an aggregate snapshot while holding no cell locks during
// database work. A concurrent call may therefore be reflected in the next
// snapshot, which is preferable to delaying plugin execution.
func (p *Pool) Status(ctx context.Context) (Status, error) {
	p.mu.Lock()
	local := len(p.cells)
	p.mu.Unlock()
	out := Status{Mode: p.cfg.Runtime, Isolation: p.cfg.Isolation, Network: p.cfg.Network,
		MaxCells: p.cfg.MaxCells, IdleSeconds: int64(p.cfg.Idle / time.Second), LocalCells: local,
		ActiveCalls: p.active.Load()}
	if s, ok := p.launcher.(interface {
		Status(context.Context) (SharedStats, error)
	}); ok {
		stats, err := s.Status(ctx)
		if err != nil {
			return Status{}, err
		}
		out.Shared = &stats
	}
	return out, nil
}

// ReapStatus only retires idle cells. Active leases remain untouched and
// close once their final call completes, preserving execution semantics.
func (p *Pool) ReapStatus(ctx context.Context) (ReapResult, error) {
	out := ReapResult{LocalCells: p.Reap(ctx)}
	if s, ok := p.launcher.(interface {
		ReapCount(context.Context) (int, error)
	}); ok {
		n, err := s.ReapCount(ctx)
		if err != nil {
			return ReapResult{}, err
		}
		out.SharedCells = n
		return out, nil
	}
	if s, ok := p.launcher.(interface{ Reap(context.Context) error }); ok {
		if err := s.Reap(ctx); err != nil {
			return ReapResult{}, err
		}
	}
	return out, nil
}

func (l *Isle) Status(ctx context.Context) (SharedStats, error) {
	if l.cfg.Shared == nil {
		return SharedStats{Healthy: true}, nil
	}
	return l.cfg.Shared.Status(ctx)
}
