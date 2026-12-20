package hosted_test

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/luminyra/berth/internal/adapter/hosted"
	"github.com/luminyra/isle"
)

// localIsle is an isle provider whose sandboxes are local shells: it runs
// the commands berth gives a sandbox, so the cell API, tickets and the
// host's job mode are tested without a sandbox service.
type localIsle struct {
	mu      sync.Mutex
	network string
	made    map[string]string
	deleted []string
	cmds    []string
}

func (l *localIsle) Capabilities(context.Context) (isle.Capabilities, error) {
	return isle.Capabilities{Isolation: "container", Network: l.network, Commands: true}, nil
}

func (l *localIsle) Create(ctx context.Context, s isle.Spec) (isle.Instance, error) {
	c, _ := l.Capabilities(ctx)
	if err := s.Validate(c); err != nil {
		return isle.Instance{}, err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	id := "sbx-" + s.Request[len(s.Request)-8:]
	l.made[s.Request] = id
	return isle.Instance{ID: id, Request: s.Request, State: "running"}, nil
}

func (l *localIsle) Get(context.Context, string) (isle.Instance, error) {
	return isle.Instance{}, isle.ErrMissing
}

func (l *localIsle) FindByRequest(_ context.Context, r string) (isle.Instance, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if id, ok := l.made[r]; ok {
		return isle.Instance{ID: id, Request: r}, nil
	}
	return isle.Instance{}, isle.ErrMissing
}

func (l *localIsle) Delete(_ context.Context, id string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.deleted = append(l.deleted, id)
	return nil
}

func (l *localIsle) Exec(ctx context.Context, _ string, cmd string) (string, error) {
	l.mu.Lock()
	l.cmds = append(l.cmds, cmd)
	l.mu.Unlock()
	out, err := exec.CommandContext(ctx, "sh", "-c", cmd).Output()
	return string(out), err
}

func TestIsleCells(t *testing.T) {
	needBun(t)
	dir := t.TempDir()
	host := filepath.Join(dir, "host.mjs")
	if err := os.WriteFile(host, hosted.HostScript, 0o600); err != nil {
		t.Fatal(err)
	}
	tickets := hosted.NewTickets(0)
	api := httptest.NewServer(tickets.Handler("/cell"))
	defer api.Close()
	sbx := &localIsle{network: "restricted", made: map[string]string{}}
	launcher, err := hosted.NewIsle(hosted.IsleConfig{Provider: sbx, Executor: sbx, Template: "berth", Image: "berth-host:dev",
		HostPath: host, CellURL: api.URL + "/cell", Tickets: tickets})
	if err != nil {
		t.Fatal(err)
	}
	pool := hosted.NewPool(launcher, hosted.PoolConfig{})
	pkg := calcPackage(t)
	tgt := target(t, pkg, "a")
	tgt.Credentials = map[string]string{}
	res, err := pool.Call(t.Context(), tgt, "convert", json.RawMessage(`{"value":"1","from":"GiB","to":"MiB"}`))
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError || !strings.Contains(res.Content[0].Text, "1024") {
		t.Fatalf("result = %+v", res)
	}
	for _, c := range sbx.cmds {
		if strings.Contains(c, "sha512") {
			t.Fatalf("a command carries the job: %s", c)
		}
	}
	if err := pool.Close(); err != nil {
		t.Fatal(err)
	}
	if len(sbx.deleted) != 1 {
		t.Fatalf("deleted = %v", sbx.deleted)
	}

	// A provider that cannot restrict egress is refused.
	open := &localIsle{network: "", made: map[string]string{}}
	launcher, _ = hosted.NewIsle(hosted.IsleConfig{Provider: open, Executor: open, Template: "berth", Image: "berth-host:dev",
		HostPath: host, CellURL: api.URL + "/cell", Tickets: tickets})
	if _, err := launcher.Launch(t.Context(), hosted.Spec{Key: "k", Package: pkg}); err == nil {
		t.Fatal("launched without a restricted network")
	}
}

func TestTicketsOnce(t *testing.T) {
	tickets := hosted.NewTickets(0)
	api := httptest.NewServer(tickets.Handler("/cell"))
	defer api.Close()
	id := tickets.Issue(hosted.Job{Spec: hosted.Spec{Package: calcPackage(t)}})
	get := func(path, auth string) int {
		req := httptest.NewRequest("GET", api.URL+path, nil)
		req.RequestURI = ""
		if auth != "" {
			req.Header.Set("Authorization", "Bearer "+auth)
		}
		res, err := api.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	if c := get("/cell/jobs/"+id+"/package", id); c != 404 {
		t.Fatalf("package before job: %d", c)
	}
	if c := get("/cell/jobs/"+id+"x", id); c != 404 {
		t.Fatalf("unknown ticket: %d", c)
	}
	if c := get("/cell/jobs/"+id, id); c != 200 {
		t.Fatalf("job: %d", c)
	}
	if c := get("/cell/jobs/"+id, id); c != 404 {
		t.Fatalf("job twice: %d", c)
	}
	if c := get("/cell/jobs/"+id+"/package", id); c != 200 {
		t.Fatalf("package: %d", c)
	}
	if c := get("/cell/jobs/"+id+"/package", id); c != 404 {
		t.Fatalf("package twice: %d", c)
	}
}
