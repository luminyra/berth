//go:build integration

package hosted_test

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"os"
	"path"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/luminyra/berth/internal/adapter/hosted"
	"github.com/luminyra/berth/internal/adapter/persistence/migrations"
	"github.com/luminyra/cask"
	"github.com/luminyra/cask/casktest"
	"github.com/luminyra/isle"
	"github.com/luminyra/isle/opensandbox"
)

// checkedSandbox forwards to the real provider and remembers which sandbox
// passed the network check. The calculator needs no external connections.
type checkedSandbox struct {
	*opensandbox.Provider
	checkedID string
	verified  bool
}

func (p *checkedSandbox) CheckEgress(ctx context.Context, id string, policy isle.Egress) error {
	if policy.Public || len(policy.Allow) != 0 || !slices.Equal(policy.Deny, isle.Internal()) {
		return errors.New("unexpected outbound access for calc")
	}
	if err := p.Provider.CheckEgress(ctx, id, policy); err != nil {
		return err
	}
	p.checkedID = id
	p.verified = true
	return nil
}

func (p *checkedSandbox) Upload(ctx context.Context, id, filename string, body io.Reader) error {
	if !p.verified || id != p.checkedID {
		return errors.New("job upload without a fresh network check")
	}
	p.verified = false
	return p.Provider.Upload(ctx, id, filename, body)
}

func (p *checkedSandbox) Exec(ctx context.Context, id, command string) (string, error) {
	if id == "" || id != p.checkedID {
		return "", errors.New("command before network verification")
	}
	if strings.Contains(command, "cell.invalid") || strings.Contains(command, "fixture-secret") || strings.Contains(command, "invoice.paid") {
		return "", errors.New("command contains a cell API URL, fixture credential or event")
	}
	return (hosted.Commands{Provider: p.Provider}).Exec(ctx, id, command)
}

// TestOpenSandbox runs the default launcher and the actual host image. The
// placeholder cell API is deliberately unreachable.
func TestOpenSandbox(t *testing.T) {
	image := os.Getenv("BERTH_TEST_HOST_IMAGE")
	if image == "" {
		t.Skip("run sh deploy/test-opensandbox.sh")
	}
	origin := os.Getenv("ISLE_ORIGIN")
	if u, err := url.Parse(origin); err != nil || u.Scheme != "http" || u.Hostname() != "127.0.0.1" || u.User != nil || u.Port() == "" {
		t.Fatal("expected a loopback OpenSandbox fixture")
	}
	provider, err := opensandbox.New(origin, os.Getenv("OPENSANDBOX_SERVER_API_KEY"), "berth-test-"+strings.ToLower(rand.Text()))
	if err != nil {
		t.Fatal(err)
	}
	p := &checkedSandbox{Provider: provider}
	ctx := t.Context()
	dsn := casktest.URL(t, "BERTH_TEST_DATABASE_URL")
	replica := func() *hosted.Isle {
		t.Helper()
		db, err := cask.Open("pgx", cask.PoolConfig{URL: dsn}, cask.Config{Dialect: cask.Postgres})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		if err := db.Migrate(ctx, migrations.FS); err != nil {
			t.Fatal(err)
		}
		l, err := hosted.NewIsle(hosted.IsleConfig{
			Provider: p, Executor: p, Template: "berth", Image: image, Lifetime: 3 * time.Minute,
			CellURL: "http://cell.invalid/cell", Tickets: hosted.NewTickets(0),
			Shared: hosted.NewSharedCells(db.Pool(), hosted.PoolConfig{MaxCells: 1, Idle: time.Microsecond}),
		})
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	first, launcher := replica(), replica()
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
		defer cancel()
		if err := launcher.Reap(cleanup); err != nil {
			t.Error(err)
		}
	}()
	spec := hosted.Spec{Key: "fixture", Package: calcPackage(t), Env: map[string]string{"TEST_TOKEN": "fixture-secret"}}
	initial, err := first.Launch(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	original := p.checkedID
	if err := initial.Close(); err != nil {
		t.Fatal(err)
	}
	cell, err := launcher.Launch(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := cell.Close(); err != nil {
			t.Error(err)
		}
	}()
	result, err := cell.Call(ctx, "eval", json.RawMessage(`{"expression":"0.1+0.2"}`), "agent")
	if err != nil {
		t.Fatal(err)
	}
	if p.checkedID != original {
		t.Fatal("second replica did not reuse the first sandbox")
	}
	if result.IsError || len(result.Content) == 0 || !strings.Contains(result.Content[0].Text, "3/10") {
		t.Fatal("calc in OpenSandbox did not return 3/10")
	}
	checkJobFiles(t, p)
	// A real command longer than OpenSandbox's default foreground timeout.
	if out, err := p.Exec(ctx, original, "sleep 16 && printf ready"); err != nil || out != "ready" {
		t.Fatalf("long command: %q, %v", out, err)
	}
	events, err := launcher.Launch(ctx, hosted.Spec{Key: "events", Package: signalsPackage(t)})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := events.Close(); err != nil {
			t.Error(err)
		}
	}()
	checkEvents(t, events)
	if p.checkedID == original {
		t.Fatal("a different install reused the calculator sandbox")
	}
	checkJobFiles(t, p)
}

func checkJobFiles(t *testing.T, p *checkedSandbox) {
	t.Helper()
	ctx := t.Context()
	files, err := p.List(ctx, p.checkedID, "/dev/shm")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if strings.HasPrefix(path.Base(f.Path), "berth-") {
			t.Error("job file left in sandbox")
		}
	}
}
