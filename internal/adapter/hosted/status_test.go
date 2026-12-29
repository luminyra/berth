package hosted

import (
	"testing"
	"time"
)

func TestPoolStatusIsAggregateAndReportsRuntime(t *testing.T) {
	p := NewPool(nil, PoolConfig{Runtime: "process", Isolation: "process", Network: "host", MaxCells: 7, Idle: 23 * time.Second})
	got, err := p.Status(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if got.Mode != "process" || got.Isolation != "process" || got.Network != "host" {
		t.Fatalf("runtime policy = %#v", got)
	}
	if got.MaxCells != 7 || got.IdleSeconds != 23 || got.LocalCells != 0 || got.ActiveCalls != 0 || got.Shared != nil {
		t.Fatalf("aggregate status = %#v", got)
	}
}

func TestReapStatusDoesNotInventSharedState(t *testing.T) {
	p := NewPool(nil, PoolConfig{Runtime: "process", Idle: time.Hour})
	got, err := p.ReapStatus(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if got.LocalCells != 0 || got.SharedCells != 0 {
		t.Fatalf("reap result = %#v", got)
	}
}
