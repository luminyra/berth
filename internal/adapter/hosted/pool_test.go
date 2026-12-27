package hosted_test

import (
	"context"
	"encoding/json"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/luminyra/berth/internal/adapter/hosted"
	"github.com/luminyra/berth/internal/application/plugins"
	"github.com/luminyra/berth/internal/domain/plugin"
	"github.com/luminyra/dock"
)

// fakeCell is a cell whose calls wait for hold, when set.
type fakeCell struct {
	stamp  string
	hold   chan struct{}
	called chan struct{}
	closed atomic.Bool
}

func (c *fakeCell) Tools() []plugin.Tool { return nil }

func (c *fakeCell) Event(context.Context, json.RawMessage) error { return nil }

func (c *fakeCell) Call(ctx context.Context, _ string, _ json.RawMessage, _ string) (*dock.Result, error) {
	if c.closed.Load() {
		return nil, context.Canceled
	}
	if c.called != nil {
		close(c.called)
	}
	if c.hold != nil {
		<-c.hold
	}
	if c.closed.Load() {
		return dock.ErrorResult("closed midway"), nil
	}
	return dock.TextResult(c.stamp), nil
}

func (c *fakeCell) Alive() bool  { return !c.closed.Load() }
func (c *fakeCell) Close() error { c.closed.Store(true); return nil }

// fakeLauncher launches fake cells, each after launch is let through
// when it is set.
type fakeLauncher struct {
	launching chan struct{}
	release   chan struct{}
	next      func(s hosted.Spec) *fakeCell
	cells     []*fakeCell
}

func (l *fakeLauncher) Launch(ctx context.Context, s hosted.Spec) (hosted.Cell, error) {
	if l.launching != nil {
		l.launching <- struct{}{}
		<-l.release
	}
	c := &fakeCell{stamp: s.Stamp}
	if l.next != nil {
		c = l.next(s)
	}
	l.cells = append(l.cells, c)
	return c, nil
}

func closePool(t *testing.T, pool *hosted.Pool) {
	t.Helper()
	if err := pool.Close(); err != nil {
		t.Error(err)
	}
}

func fakeTarget(stamp string) plugins.Target {
	return target(plugins.Package{}, stamp)
}

// A cell whose stamp changes while a call uses it keeps running until the
// call ends: the next call starts a fresh cell, and the old one closes
// afterwards.
func TestPoolKeepsCellsInUse(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		first := &fakeCell{stamp: "a", hold: make(chan struct{}), called: make(chan struct{})}
		l := &fakeLauncher{next: func(s hosted.Spec) *fakeCell {
			if s.Stamp == "a" {
				return first
			}
			return &fakeCell{stamp: s.Stamp}
		}}
		pool := hosted.NewPool(l, hosted.PoolConfig{})
		defer closePool(t, pool)

		done := make(chan *dock.Result)
		go func() {
			res, err := pool.Call(t.Context(), fakeTarget("a"), "tool", nil)
			if err != nil {
				t.Error(err)
			}
			done <- res
		}()
		<-first.called
		res, err := pool.Call(t.Context(), fakeTarget("b"), "tool", nil)
		if err != nil || res.Content[0].Text != "b" {
			t.Fatalf("the new cell's call: %+v, %v", res, err)
		}
		if first.closed.Load() {
			t.Fatal("the old cell closed while a call used it")
		}
		close(first.hold)
		if res := <-done; res.IsError || res.Content[0].Text != "a" {
			t.Fatalf("the old cell's call: %+v", res)
		}
		synctest.Wait()
		if !first.closed.Load() {
			t.Fatal("the old cell outlived its last call")
		}
	})
}

// waitBlocked waits until a goroutine's stack holds both frames, such as
// a function and the lock it waits for.
func waitBlocked(t *testing.T, frames ...string) {
	t.Helper()
	buf := make([]byte, 1<<20)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		for g := range strings.SplitSeq(string(buf[:runtime.Stack(buf, true)]), "\n\n") {
			if !slices.ContainsFunc(frames, func(f string) bool { return !strings.Contains(g, f) }) {
				return
			}
		}
		runtime.Gosched()
	}
	t.Fatalf("no goroutine blocked in %v", frames)
}

// Closing the pool while a cell starts neither deadlocks nor leaves the
// cell running. (Mutex waits are not durable blocking for synctest, so
// this test runs outside a bubble.)
func TestPoolCloseWhileLaunching(t *testing.T) {
	l := &fakeLauncher{launching: make(chan struct{}), release: make(chan struct{})}
	pool := hosted.NewPool(l, hosted.PoolConfig{})
	started := make(chan struct{})
	go func() { _, _ = pool.Tools(t.Context(), fakeTarget("a")); close(started) }()
	<-l.launching
	closed := make(chan error, 1)
	go func() { closed <- pool.Close() }()
	waitBlocked(t, "hosted.(*Pool).Close", "sync.(*Mutex).Lock")
	close(l.release)
	select {
	case err := <-closed:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Close deadlocked with a starting cell")
	}
	<-started
	if len(l.cells) != 1 || !l.cells[0].closed.Load() {
		t.Fatalf("cells after Close: %d", len(l.cells))
	}
	if _, err := pool.Tools(t.Context(), fakeTarget("a")); err == nil {
		t.Fatal("a closed pool started a cell")
	}
}
