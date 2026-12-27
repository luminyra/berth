//go:build integration

package hosted_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/luminyra/berth/internal/adapter/hosted"
	"github.com/luminyra/berth/internal/adapter/persistence/migrations"
	"github.com/luminyra/cask"
	"github.com/luminyra/cask/casktest"
	"github.com/luminyra/isle"
)

// sharedIsle reports which instance served each call and can pause a job
// while another replica tries to evict it.
type sharedIsle struct {
	*localIsle
	isle.Files
	created      int
	checkErr     error
	busy, resume chan struct{}
}

func (*sharedIsle) Capabilities(context.Context) (isle.Capabilities, error) {
	return isle.Capabilities{Commands: true, Files: true, Egress: true, AutoDelete: true}, nil
}

func (p *sharedIsle) Create(ctx context.Context, s isle.Spec) (isle.Instance, error) {
	caps, _ := p.Capabilities(ctx)
	if err := s.Validate(caps); err != nil {
		return isle.Instance{}, err
	}
	if !s.Require.AutoDelete {
		return isle.Instance{}, errors.New("shared sandbox must expire at the provider")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.created++
	id := fmt.Sprintf("cell-%d", p.created)
	p.made[s.Request] = id
	return isle.Instance{ID: id, Request: s.Request, State: isle.StateRunning}, nil
}

func (p *sharedIsle) CheckEgress(context.Context, string, isle.Egress) error      { return p.checkErr }
func (*sharedIsle) Upload(context.Context, string, string, io.Reader) error       { return nil }
func (*sharedIsle) List(context.Context, string, string) ([]isle.FileInfo, error) { return nil, nil }

func (p *sharedIsle) Exec(ctx context.Context, id, _ string) (string, error) {
	p.mu.Lock()
	if slices.Contains(p.deleted, id) {
		p.mu.Unlock()
		return "", isle.ErrMissing
	}
	busy := p.busy
	p.busy = nil
	p.mu.Unlock()
	if busy != nil {
		close(busy)
		select {
		case <-p.resume:
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	return fmt.Sprintf(`{"result":{"tools":[],"text":%q}}`, id), nil
}

func replicaPools(t *testing.T) [2]*sql.DB {
	t.Helper()
	url := casktest.URL(t, "BERTH_TEST_DATABASE_URL")
	var pools [2]*sql.DB
	for i := range pools {
		db, err := cask.Open("pgx", cask.PoolConfig{URL: url}, cask.Config{Dialect: cask.Postgres})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		if err := db.Migrate(t.Context(), migrations.FS); err != nil {
			t.Fatal(err)
		}
		pools[i] = db.Pool()
	}
	return pools
}

func TestSharedCells(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	p := &sharedIsle{localIsle: &localIsle{made: map[string]string{}}, resume: make(chan struct{})}
	var launchers [2]*hosted.Isle
	for i, db := range replicaPools(t) {
		shared := hosted.NewSharedCells(db, hosted.PoolConfig{MaxCells: 1, Idle: time.Microsecond})
		var err error
		launchers[i], err = hosted.NewIsle(hosted.IsleConfig{Provider: p, Executor: p, Template: "berth", Image: "host", Shared: shared})
		if err != nil {
			t.Fatal(err)
		}
	}
	var cells [2]hosted.Cell
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i, l := range launchers {
		wg.Go(func() {
			<-start
			cell, err := l.Launch(ctx, hosted.Spec{Key: "install", Stamp: "v1"})
			if err != nil {
				t.Errorf("launch %d: %v", i, err)
			}
			cells[i] = cell
		})
	}
	close(start)
	wg.Wait()
	if cells[0] == nil || cells[1] == nil || p.created != 1 {
		t.Fatalf("expected two handles to one sandbox, created %d", p.created)
	}
	if err := cells[0].Close(); err != nil {
		t.Fatal(err)
	}

	busy := make(chan struct{})
	p.busy = busy
	done := make(chan error, 1)
	go func() {
		r, err := cells[1].Call(ctx, "run", nil, "")
		if err == nil && r.Content[0].Text != "cell-1" {
			err = fmt.Errorf("expected original instance, got %v", r)
		}
		done <- err
	}()
	select {
	case <-busy:
	case err := <-done:
		t.Fatalf("call exited before reaching sandbox: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	// Losing a policy read must not stop an active job on the other
	// replica. A successful recheck may still use the same instance.
	spec := hosted.Spec{Key: "install", Stamp: "v1"}
	p.checkErr = errors.Join(isle.ErrUnenforced, context.DeadlineExceeded)
	if _, err := launchers[0].Launch(ctx, spec); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("policy check: %v", err)
	}
	p.checkErr = nil
	rechecked, err := launchers[0].Launch(ctx, spec)
	if err != nil || p.created != 1 {
		t.Fatalf("temporary failure lost instance: created %d, %v", p.created, err)
	}
	// A failed enforcement check retires the instance, but only once
	// the other replica releases it.
	p.checkErr = isle.ErrUnenforced
	if _, err := rechecked.Call(ctx, "run", nil, ""); !errors.Is(err, isle.ErrUnenforced) {
		t.Fatalf("failed enforcement: %v", err)
	}
	p.checkErr = nil
	if err := rechecked.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := launchers[0].Launch(ctx, hosted.Spec{Key: "other"}); err == nil {
		t.Error("evicted an active sandbox to make room")
	}
	if err := launchers[0].Reap(ctx); err != nil {
		t.Error(err)
	}
	close(p.resume)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if len(p.deleted) != 0 || p.created != 1 {
		t.Fatalf("busy sandbox: created %d, deleted %v", p.created, p.deleted)
	}
	if err := launchers[0].Reap(ctx); err != nil {
		t.Fatal(err)
	}
	if len(p.deleted) != 1 || p.deleted[0] != "cell-1" {
		t.Fatalf("idle eviction: deleted %v", p.deleted)
	}
	r, err := cells[1].Call(ctx, "run", nil, "")
	if err != nil || p.created != 2 || r.Content[0].Text != "cell-2" {
		t.Fatalf("call through cached handle: created %d, result %v, %v", p.created, r, err)
	}
}

func TestMissingTicketSandbox(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := casktest.Open(t, "BERTH_TEST_DATABASE_URL", migrations.FS)
	p := &sharedIsle{localIsle: &localIsle{made: map[string]string{}}}
	launcher, err := hosted.NewIsle(hosted.IsleConfig{
		Provider: p, Executor: p, Template: "berth", Image: "host",
		Shared:  hosted.NewSharedCells(db.Pool(), hosted.PoolConfig{MaxCells: 1}),
		Network: "-", Tickets: hosted.NewTickets(0), CellURL: "http://localhost/cell",
	})
	if err != nil {
		t.Fatal(err)
	}
	cell, err := launcher.Launch(ctx, hosted.Spec{Key: "install"})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Delete(ctx, "cell-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := cell.Call(ctx, "run", nil, ""); !errors.Is(err, isle.ErrMissing) || p.created != 1 {
		t.Fatalf("lost command must not be retried: created %d, %v", p.created, err)
	}
	r, err := cell.Call(ctx, "run", nil, "")
	if err != nil || p.created != 2 || r.Content[0].Text != "cell-2" {
		t.Fatalf("next call: created %d, result %v, %v", p.created, r, err)
	}
}
