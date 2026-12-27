//go:build integration

package plugins_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/luminyra/berth/internal/adapter/blobs"
	"github.com/luminyra/berth/internal/adapter/ids"
	"github.com/luminyra/berth/internal/adapter/persistence"
	"github.com/luminyra/berth/internal/adapter/persistence/migrations"
	"github.com/luminyra/berth/internal/adapter/webhooks"
	"github.com/luminyra/berth/internal/application/plugins"
	"github.com/luminyra/berth/internal/domain/plugin"
	"github.com/luminyra/cask"
	"github.com/luminyra/cask/casktest"
	"github.com/luminyra/dock"
	"github.com/luminyra/hail"
)

const databaseEnv = "BERTH_TEST_DATABASE_URL"

type noSeal struct{}

func (noSeal) Seal(plain, _ string) string           { return plain }
func (noSeal) Open(sealed, _ string) (string, error) { return sealed, nil }

type echo struct{ calls atomic.Int64 }

func (*echo) Tools(context.Context, plugins.Target) ([]plugin.Tool, error) { return nil, nil }

func (e *echo) Call(_ context.Context, _ plugins.Target, tool string, _ json.RawMessage) (*dock.Result, error) {
	e.calls.Add(1)
	return dock.TextResult("ran " + tool), nil
}

// fixture is a service on a database of its own, whose reads it counts.
type fixture struct {
	service *plugins.Service
	store   *persistence.Store
	queue   *hail.Queue
	runtime echo
	reads   atomic.Int64
	events  atomic.Int64
}

func newFixture(t testing.TB) *fixture {
	t.Helper()
	f := &fixture{}
	db, err := cask.Open("pgx", cask.PoolConfig{URL: casktest.URL(t, databaseEnv)}, cask.Config{
		Dialect: cask.Postgres,
		Hook: func(ctx context.Context, s cask.Statement) (context.Context, func(error)) {
			if strings.HasPrefix(s.SQL, "SELECT") {
				f.reads.Add(1)
			}
			return ctx, func(error) {}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.Migrate(t.Context(), migrations.FS); err != nil {
		t.Fatal(err)
	}
	if f.queue, err = hail.NewQueue(db.Pool(), hail.QueueConfig{Table: "berth_webhooks", TxOf: db.TxOf}); err != nil {
		t.Fatal(err)
	}
	if err := f.queue.CreateTables(t.Context()); err != nil {
		t.Fatal(err)
	}
	f.store = persistence.New(db)
	q := webhooks.Queue{Q: f.queue}
	f.service, err = plugins.New(plugins.Options{
		Store: f.store, Blobs: blobs.Dir(t.TempDir()), Sealer: noSeal{}, Runtime: &f.runtime, IDs: ids.V7{}, Hooks: q, Notifier: q,
		HostedEvent: func(context.Context, plugins.Target, json.RawMessage) error { f.events.Add(1); return nil },
		Apps:        map[string]plugins.AppPolicy{"app": {Open: true, DefaultPermission: plugin.Allow}}, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// add stores a hosted plugin with tools and a hook, and installs it for u1.
func (f *fixture) add(t testing.TB, id string, tools ...string) {
	t.Helper()
	m := &plugin.Manifest{ID: id, Name: id, Runtime: plugin.Hosted, Version: "1.0.0", Events: []string{"message.*"}}
	for _, name := range tools {
		m.Tools = append(m.Tools, plugin.Tool{Name: name, Description: "Does " + name, Input: json.RawMessage(`{"type":"object","properties":{"q":{"type":"string","description":"what to do"}}}`)})
	}
	if err := f.store.AddVersion(t.Context(), plugin.Version{PluginID: id, Version: m.Version, Review: plugin.Approved, Manifest: m, CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if err := f.store.SaveInstall(t.Context(), plugin.NewInstall("i-"+id, "app", plugin.UserScope, "u1", id, m.Version, nil, true, "u1", time.Now())); err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) fill(t testing.TB, n int) {
	for i := range n {
		tools := make([]string, 10)
		for j := range tools {
			tools[j] = fmt.Sprintf("tool%d", j)
		}
		id := fmt.Sprintf("plugin%02d", i)
		f.add(t, id, tools...)
		if err := f.store.SaveAppPlugin(t.Context(), plugin.AppPlugin{App: "app", PluginID: id, Allowed: true}); err != nil {
			t.Fatal(err)
		}
	}
}

var user = plugins.Caller{App: "app", User: "u1"}

// names lists the tools a caller's server serves.
func (f *fixture) names(t testing.TB, pluginID string) []string {
	t.Helper()
	srv, err := f.service.Server(t.Context(), user, pluginID)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "application/json, text/event-stream")
	w := httptest.NewRecorder()
	srv.ServeHTTP(w, r)
	var answer struct {
		Result struct {
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &answer); err != nil {
		t.Fatalf("%v: %s", err, w.Body)
	}
	var out []string
	for _, tool := range answer.Result.Tools {
		out = append(out, tool.Name)
	}
	return out
}

// A tool that dock refuses is left out, and the others are served.
func TestServerSkipsARefusedTool(t *testing.T) {
	f := newFixture(t)
	f.add(t, "calc", "convert", "bad name", "eval", "eval")
	f.add(t, "notes", "list")
	if got := f.names(t, ""); !slices.Equal(got, []string{"calc__convert", "calc__eval", "notes__list"}) {
		t.Fatalf("tools %q", got)
	}
}

// Plugins that the app forbids, versions not approved and switched-off
// installs serve nothing and get no events.
func TestServedPlugins(t *testing.T) {
	f := newFixture(t)
	for _, id := range []string{"allowed", "forbidden", "off", "open", "rejected"} {
		f.add(t, id, "run")
	}
	ctx := t.Context()
	off, err := f.store.Install(ctx, "i-off")
	if err != nil {
		t.Fatal(err)
	}
	disabled := false
	off.Apply(plugin.Change{Enabled: &disabled}, "u1", time.Now())
	for _, err := range []error{
		f.store.SaveInstall(ctx, off),
		f.store.SaveAppPlugin(ctx, plugin.AppPlugin{App: "app", PluginID: "allowed", Allowed: true}),
		f.store.SaveAppPlugin(ctx, plugin.AppPlugin{App: "app", PluginID: "forbidden"}),
		f.store.SaveAppPlugin(ctx, plugin.AppPlugin{App: "other", PluginID: "open"}),
		f.store.SetReview(ctx, "rejected", "1.0.0", plugin.Rejected, ""),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	if got := f.names(t, ""); !slices.Equal(got, []string{"allowed__run", "open__run"}) {
		t.Fatalf("tools %q", got)
	}
	if got := f.names(t, "open"); !slices.Equal(got, []string{"run"}) {
		t.Fatalf("open's tools %q", got)
	}
	event := plugins.AppEvent{App: "app", Type: "message.created", Users: []string{"u1"}}
	if _, n, err := f.service.PublishEvent(ctx, event); err != nil || n != 2 {
		t.Fatalf("queued %d, %v; want 2", n, err)
	}
	event.Type = "user.created"
	if _, n, err := f.service.PublishEvent(ctx, event); err != nil || n != 0 {
		t.Fatalf("queued %d of a type no hook takes, %v", n, err)
	}
}

// What a request reads does not grow with the installs.
func TestReadsDoNotGrow(t *testing.T) {
	f := newFixture(t)
	f.fill(t, 5)
	for name, run := range map[string]func() error{
		"Server": func() error { _, err := f.service.Server(t.Context(), user, ""); return err },
		"PublishEvent": func() error {
			_, _, err := f.service.PublishEvent(t.Context(), plugins.AppEvent{App: "app", Type: "message.created", Users: []string{"u1"}})
			return err
		},
	} {
		f.reads.Store(0)
		if err := run(); err != nil {
			t.Fatal(err)
		}
		if n := f.reads.Load(); n != 3 {
			t.Errorf("%s made %d queries for 5 installs, want 3", name, n)
		}
	}
}

func BenchmarkServe(b *testing.B) {
	for _, n := range []int{1, 10, 40} {
		f := newFixture(b)
		f.fill(b, n)
		b.Run(fmt.Sprintf("Server/%d", n), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if _, err := f.service.Server(b.Context(), user, ""); err != nil {
					b.Fatal(err)
				}
			}
		})
		b.Run(fmt.Sprintf("PublishEvent/%d", n), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if _, _, err := f.service.PublishEvent(b.Context(), plugins.AppEvent{App: "app", Type: "message.created", Users: []string{"u1"}}); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
