package hosted_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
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
	egress  bool
	made    map[string]string
	deleted []string
	cmds    []string
}

func (l *localIsle) Capabilities(context.Context) (isle.Capabilities, error) {
	return isle.Capabilities{Isolation: "container", Network: l.network, Commands: true, Files: l.egress, Egress: l.egress}, nil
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
	tgt := target(pkg, "a")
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

type jobFile struct{ id, path string }

// policyIsle can lose egress enforcement or interrupt a file transfer.
type policyIsle struct {
	*localIsle
	isle.Files
	created             []isle.Spec
	checked             []string
	policy              isle.Egress
	uploaded, removed   []jobFile
	checkErr, uploadErr error
}

func (p *policyIsle) Create(ctx context.Context, s isle.Spec) (isle.Instance, error) {
	p.created = append(p.created, s)
	return p.localIsle.Create(ctx, s)
}

func (p *policyIsle) CheckEgress(_ context.Context, id string, e isle.Egress) error {
	p.checked = append(p.checked, id)
	p.policy = e
	return p.checkErr
}

func (p *policyIsle) List(context.Context, string, string) ([]isle.FileInfo, error) {
	return nil, nil
}

func (p *policyIsle) Upload(_ context.Context, id, path string, _ io.Reader) error {
	p.uploaded = append(p.uploaded, jobFile{id, path})
	return p.uploadErr
}

func (p *policyIsle) Remove(_ context.Context, id, path string) error {
	p.removed = append(p.removed, jobFile{id, path})
	return nil
}

func (p *policyIsle) Exec(_ context.Context, _ string, cmd string) (string, error) {
	p.cmds = append(p.cmds, cmd)
	return `{"result":{"tools":[]}}`, nil
}

func newPolicyIsle(t *testing.T) (*policyIsle, *hosted.Isle) {
	t.Helper()
	p := &policyIsle{localIsle: &localIsle{egress: true, made: map[string]string{}}}
	launcher, err := hosted.NewIsle(hosted.IsleConfig{Provider: p, Executor: p, Template: "berth", Image: "berth-host:dev"})
	if err != nil {
		t.Fatal(err)
	}
	return p, launcher
}

func TestIsleRejectsUnverifiedEgress(t *testing.T) {
	t.Parallel()
	p, launcher := newPolicyIsle(t)
	p.checkErr = isle.ErrUnenforced
	s := hosted.Spec{Key: "i1", Network: []string{"api.example.com"}}
	matches := func(e *isle.Egress) bool {
		return e != nil && !e.Public && slices.Equal(e.Allow, s.Network) && slices.Equal(e.Deny, isle.Internal())
	}
	// localIsle keeps the request after Delete, so the second launch
	// recovers the instance through FindByRequest instead of creating it.
	for attempt := 1; attempt <= 2; attempt++ {
		cell, err := launcher.Launch(t.Context(), s)
		if cell != nil || !errors.Is(err, isle.ErrUnenforced) {
			t.Fatalf("launch %d: cell %v, error %v", attempt, cell, err)
		}
		if len(p.created) != 1 || p.created[0].Require.Network != "" || !matches(p.created[0].Egress) {
			t.Fatalf("unexpected sandbox creation: %+v", p.created)
		}
		id := p.made[p.created[0].Request]
		if id == "" || len(p.checked) != attempt || p.checked[attempt-1] != id || !matches(&p.policy) {
			t.Fatalf("launch %d: checked %v with policy %+v", attempt, p.checked, p.policy)
		}
		if !slices.Equal(p.deleted, p.checked) || len(p.uploaded) != 0 || len(p.cmds) != 0 {
			t.Fatalf("launch %d: deleted %v, uploads %d, commands %d", attempt, p.deleted, len(p.uploaded), len(p.cmds))
		}
	}
}

func TestIsleClosesOnLostEgress(t *testing.T) {
	t.Parallel()
	p, launcher := newPolicyIsle(t)
	cell, err := launcher.Launch(t.Context(), hosted.Spec{Key: "i1"})
	if err != nil {
		t.Fatal(err)
	}
	if !cell.Alive() || len(p.checked) != 1 || len(p.uploaded) != 1 || len(p.cmds) != 1 {
		t.Fatal("expected a live cell after inspection")
	}
	p.checkErr = isle.ErrUnenforced
	if _, err := cell.Call(t.Context(), "eval", json.RawMessage(`{}`), "agent"); !errors.Is(err, isle.ErrUnenforced) {
		t.Fatalf("call after losing egress enforcement: %v", err)
	}
	p.checkErr = nil
	if _, err := cell.Call(t.Context(), "eval", json.RawMessage(`{}`), "agent"); !errors.Is(err, isle.ErrMissing) {
		t.Fatalf("call on the retired cell: %v", err)
	}
	if cell.Alive() || !slices.Equal(p.deleted, p.checked[:1]) || len(p.checked) != 2 || p.checked[1] != p.checked[0] {
		t.Fatalf("alive %t, checked %v, deleted %v", cell.Alive(), p.checked, p.deleted)
	}
	if len(p.uploaded) != 1 || len(p.cmds) != 1 {
		t.Fatalf("expected only inspection, got %d uploads and %d commands", len(p.uploaded), len(p.cmds))
	}
}

func TestIsleRemovesInterruptedUpload(t *testing.T) {
	t.Parallel()
	p, launcher := newPolicyIsle(t)
	p.uploadErr = io.ErrUnexpectedEOF
	cell, err := launcher.Launch(t.Context(), hosted.Spec{Key: "i1"})
	if cell != nil || !errors.Is(err, p.uploadErr) {
		t.Fatalf("launch with interrupted upload: cell %v, error %v", cell, err)
	}
	if len(p.uploaded) != 1 || p.uploaded[0].path == "" || !slices.Equal(p.removed, p.uploaded) || len(p.cmds) != 0 {
		t.Fatalf("uploaded %v, removed %v, commands %d", p.uploaded, p.removed, len(p.cmds))
	}
}

func TestTicketsOnce(t *testing.T) {
	tickets := hosted.NewTickets(0)
	api := httptest.NewServer(tickets.Handler("/cell"))
	defer api.Close()
	id, err := tickets.Issue(t.Context(), hosted.Job{Spec: hosted.Spec{Package: calcPackage(t)}})
	if err != nil {
		t.Fatal(err)
	}
	get := func(path, auth string) int {
		req := httptest.NewRequestWithContext(t.Context(), "GET", api.URL+path, nil)
		req.RequestURI = ""
		if auth != "" {
			req.Header.Set("Authorization", "Bearer "+auth)
		}
		res, err := api.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		if err := res.Body.Close(); err != nil {
			t.Fatal(err)
		}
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
