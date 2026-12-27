package hosted_test

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/luminyra/berth/internal/adapter/hosted"
	"github.com/luminyra/berth/internal/application/plugins"
	"github.com/luminyra/berth/internal/domain/plugin"
	"github.com/luminyra/berth/internal/testkit"
)

// Concurrent jobs share an extracted package, but never a working
// directory. Both a thrown event and a successful event must clean up.
func TestJobWorkdirs(t *testing.T) {
	needBun(t)
	dir := t.TempDir()
	host := filepath.Join(dir, "host.mjs")
	if err := os.WriteFile(host, hosted.HostScript, 0o600); err != nil {
		t.Fatal(err)
	}
	pkg := signalsPackage(t)
	t.Run("concurrent", func(t *testing.T) {
		for _, tc := range []struct{ name, text, want string }{
			{"success", "hello", `"delivered":true`},
			{"error", "other", "unexpected event"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				job := filepath.Join(dir, "job-"+tc.name)
				header, err := json.Marshal(map[string]any{
					"integrity": pkg.Integrity,
					"event":     map[string]any{"id": tc.name, "app_id": "app", "data": map[string]string{"text": tc.text}},
				})
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(job, append(append(header, '\n'), pkg.Tarball...), 0o600); err != nil {
					t.Fatal(err)
				}
				cmd := exec.CommandContext(t.Context(), "bun", host, "job-file", job)
				cmd.Env = append(os.Environ(), "TMPDIR="+dir)
				out, err := cmd.CombinedOutput()
				if err != nil || !bytes.Contains(out, []byte(tc.want)) {
					t.Fatalf("job result %s, %v", out, err)
				}
			})
		}
	})
	files, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 2 || files[0].Name() != "berth-packages" || files[1].Name() != "host.mjs" {
		t.Errorf("expected only the package cache and host script, got %v", files)
	}
}

func signalsPackage(t *testing.T) plugins.Package {
	t.Helper()
	tgz := testkit.Pack(t, filepath.Join(testkit.Root(), "testdata", "signals"))
	return plugins.Package{PluginID: "signals", Version: "1.0.0", Integrity: plugin.Integrity(tgz), Tarball: tgz, RequireEvents: true}
}

func checkEvents(t *testing.T, cell hosted.Cell) {
	t.Helper()
	ctx := t.Context()
	if err := cell.Event(ctx, json.RawMessage(`{"id":"first","app_id":"app","type":"message.created","data":{}}`)); err == nil {
		t.Fatal("a failed event was acknowledged")
	}
	if err := cell.Event(ctx, json.RawMessage(`{"id":"second","app_id":"app","type":"invoice.paid","data":{"text":"hello"}}`)); err != nil {
		t.Fatal(err)
	}
}

func TestTicketEvents(t *testing.T) {
	needBun(t)
	host := filepath.Join(t.TempDir(), "host.mjs")
	if err := os.WriteFile(host, hosted.HostScript, 0o600); err != nil {
		t.Fatal(err)
	}
	tickets := hosted.NewTickets(0)
	api := httptest.NewServer(tickets.Handler("/cell"))
	defer api.Close()
	provider := &localIsle{network: "restricted", made: map[string]string{}}
	launcher, err := hosted.NewIsle(hosted.IsleConfig{Provider: provider, Executor: provider, Template: "berth", Image: "berth-host:dev",
		HostPath: host, CellURL: api.URL + "/cell", Tickets: tickets})
	if err != nil {
		t.Fatal(err)
	}
	cell, err := launcher.Launch(t.Context(), hosted.Spec{Key: "events", Package: signalsPackage(t)})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := cell.Close(); err != nil {
			t.Error(err)
		}
	}()
	checkEvents(t, cell)
	for _, cmd := range provider.cmds {
		if strings.Contains(cmd, "hello") || strings.Contains(cmd, "invoice.paid") {
			t.Fatal("the event appeared on the command line")
		}
	}
}

func TestInspectRejectsMissingEventHook(t *testing.T) {
	needBun(t)
	pool := hosted.NewPool(hosted.NewProcesses(hosted.ProcessConfig{Dir: t.TempDir()}), hosted.PoolConfig{})
	defer closePool(t, pool)
	pkg := calcPackage(t)
	pkg.RequireEvents = true
	if _, err := pool.Inspect(t.Context(), pkg); err == nil || !strings.Contains(err.Error(), "event hook") {
		t.Fatalf("missing event hook: %v", err)
	}
}
