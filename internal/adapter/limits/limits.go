// Package limits bounds each caller's tool calls with resil's keyed token
// buckets, in the process: with several replicas, each bounds its share.
package limits

import (
	"context"

	"github.com/luminyra/berth/internal/application/plugins"
	"github.com/luminyra/resil"
)

// Keyed limits calls per key.
type Keyed struct{ L *resil.KeyedLimiter }

var _ plugins.Limiter = Keyed{}

func (k Keyed) Allow(_ context.Context, key string) bool { return k.L.Allow(key) }
