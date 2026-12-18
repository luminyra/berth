package hosted

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/luminyra/berth/internal/domain/plugin"
	"github.com/luminyra/dock"
	"github.com/luminyra/isle"
)

// IsleConfig configures cells in isle sandboxes.
type IsleConfig struct {
	Provider isle.Provider
	Executor isle.Executor
	// Template and Image are the sandbox's: an image with Bun and berth's
	// host at HostPath, and no secrets.
	Template, Image string
	CPU, MemoryMiB  int
	// Lifetime bounds a sandbox. Zero is one hour.
	Lifetime time.Duration
	// Network is the network capability to require, "restricted" by
	// default: a provider that cannot restrict egress is refused. Set it
	// to "-" to require none, only where the network is restricted some
	// other way.
	Network string
	// HostPath is the host script's path in the image. Zero is
	// /opt/berth/host.mjs.
	HostPath string
	// Bun is the command that runs it. Zero is bun.
	Bun string
	// CellURL is where sandboxes reach berth's cell API, such as
	// http://berth-internal:8091/cell.
	CellURL string
	Tickets *Tickets
	Logger  *slog.Logger
}

// Isle launches cells in isle sandboxes, one sandbox per install. Each
// call runs `bun host.mjs job <url> <ticket>` in the sandbox: the host
// fetches its job, the package, credentials and call, from berth's cell
// API with a one-time ticket, so no secret is in the image, the sandbox's
// labels or the command.
type Isle struct{ cfg IsleConfig }

// NewIsle returns a launcher of isle cells.
func NewIsle(cfg IsleConfig) (*Isle, error) {
	if cfg.Provider == nil || cfg.Executor == nil || cfg.Tickets == nil || cfg.CellURL == "" || cfg.Image == "" || cfg.Template == "" {
		return nil, errors.New("hosted: isle cells need a provider, an executor, tickets, a cell URL, a template and an image")
	}
	if cfg.Lifetime <= 0 {
		cfg.Lifetime = time.Hour
	}
	if cfg.Network == "" {
		cfg.Network = "restricted"
	}
	if cfg.Network == "-" {
		cfg.Network = ""
	}
	if cfg.HostPath == "" {
		cfg.HostPath = "/opt/berth/host.mjs"
	}
	if cfg.Bun == "" {
		cfg.Bun = "bun"
	}
	if cfg.CPU <= 0 {
		cfg.CPU = 1
	}
	if cfg.MemoryMiB < 128 {
		cfg.MemoryMiB = 512
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	return &Isle{cfg: cfg}, nil
}

// Launch creates the install's sandbox, or finds the one a lost response
// left, and loads the package in it once to list its tools.
func (l *Isle) Launch(ctx context.Context, s Spec) (Cell, error) {
	sum := sha256.Sum256([]byte(s.Key + "\x00" + s.Stamp))
	request := "berth-" + hex.EncodeToString(sum[:20])
	inst, err := l.cfg.Provider.FindByRequest(ctx, request)
	if errors.Is(err, isle.ErrMissing) {
		inst, err = l.cfg.Provider.Create(ctx, isle.Spec{
			Request: request, Template: l.cfg.Template, Image: l.cfg.Image, CPU: l.cfg.CPU, MemoryMiB: l.cfg.MemoryMiB,
			Expires: time.Now().Add(l.cfg.Lifetime), Require: isle.Capabilities{Commands: true, Network: l.cfg.Network},
		})
	}
	if err != nil {
		return nil, fmt.Errorf("sandbox: %w", err)
	}
	c := &isleCell{l: l, id: inst.ID, spec: s, expires: time.Now().Add(l.cfg.Lifetime)}
	raw, err := c.run(ctx, Job{Inspect: true})
	if err != nil {
		_ = c.Close()
		return nil, err
	}
	var loaded struct {
		Tools []hostTool `json:"tools"`
	}
	if err := json.Unmarshal(raw, &loaded); err != nil {
		_ = c.Close()
		return nil, err
	}
	c.tools = toolsOf(loaded.Tools)
	return c, nil
}

type isleCell struct {
	l       *Isle
	id      string
	spec    Spec
	tools   []plugin.Tool
	expires time.Time
	closed  sync.Once
}

func (c *isleCell) Tools() []plugin.Tool { return c.tools }

func (c *isleCell) Alive() bool { return time.Until(c.expires) > HostTimeout+time.Minute }

func (c *isleCell) Call(ctx context.Context, tool string, args json.RawMessage, agent string) (*dock.Result, error) {
	ms := HostTimeout.Milliseconds()
	if d, ok := ctx.Deadline(); ok {
		ms = min(ms, time.Until(d).Milliseconds())
	}
	raw, err := c.run(ctx, Job{Tool: tool, Args: args, MS: ms, Agent: agent})
	if err != nil {
		return nil, err
	}
	var r hostResult
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, err
	}
	return r.dock(), nil
}

// run hands a job to the sandbox and returns the host's result.
func (c *isleCell) run(ctx context.Context, j Job) (json.RawMessage, error) {
	j.Spec = c.spec
	ticket := c.l.cfg.Tickets.Issue(j)
	cmd := strings.Join([]string{c.l.cfg.Bun, quote(c.l.cfg.HostPath), "job", quote(strings.TrimSuffix(c.l.cfg.CellURL, "/") + "/jobs/" + ticket), quote(ticket)}, " ")
	stdout, err := c.l.cfg.Executor.Exec(ctx, c.id, cmd)
	c.l.cfg.Tickets.Revoke(ticket)
	if err != nil {
		return nil, fmt.Errorf("sandbox command: %w", err)
	}
	line := strings.TrimSpace(stdout)
	if i := strings.LastIndexByte(line, '\n'); i >= 0 {
		line = line[i+1:]
	}
	var out struct {
		Result json.RawMessage           `json:"result"`
		Error  *struct{ Message string } `json:"error"`
		Logs   []struct{ Level, Message string }
	}
	if err := json.Unmarshal([]byte(line), &out); err != nil {
		return nil, fmt.Errorf("the host's answer did not read: %w", err)
	}
	for _, l := range out.Logs {
		c.l.cfg.Logger.Info("plugin log", slog.String("cell", c.spec.Key), slog.String("level", l.Level), slog.String("message", l.Message))
	}
	if out.Error != nil {
		return nil, errors.New(out.Error.Message)
	}
	return out.Result, nil
}

func (c *isleCell) Close() error {
	var err error
	c.closed.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		err = c.l.cfg.Provider.Delete(ctx, c.id)
		if errors.Is(err, isle.ErrMissing) {
			err = nil
		}
	})
	return err
}

// quote quotes s for a POSIX shell.
func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// Job is one run of the host in a sandbox.
type Job struct {
	Spec    Spec
	Inspect bool
	Tool    string
	Args    json.RawMessage
	MS      int64
	Agent   string
}

// Tickets are the one-time tickets with which sandboxes fetch their jobs.
// They live in the memory of the berth replica that issued them, which is
// the one that waits for the command's answer.
type Tickets struct {
	ttl time.Duration
	mu  sync.Mutex
	m   map[string]*ticket
}

type ticket struct {
	job      Job
	expires  time.Time
	spec     bool // the job was fetched
	tarball  bool // the package was fetched
	finished bool
}

// NewTickets returns a ticket store whose tickets live for ttl, at most.
func NewTickets(ttl time.Duration) *Tickets {
	if ttl <= 0 {
		ttl = 2 * time.Minute
	}
	return &Tickets{ttl: ttl, m: map[string]*ticket{}}
}

// Issue returns a new ticket for j.
func (t *Tickets) Issue(j Job) string {
	id := rand.Text() + rand.Text()
	t.mu.Lock()
	defer t.mu.Unlock()
	now := time.Now()
	for k, v := range t.m {
		if now.After(v.expires) {
			delete(t.m, k)
		}
	}
	t.m[id] = &ticket{job: j, expires: now.Add(t.ttl)}
	return id
}

// Revoke ends a ticket.
func (t *Tickets) Revoke(id string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.m, id)
}

// take returns a ticket's job for the part asked, once.
func (t *Tickets) take(id string, tarball bool) (Job, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	v, ok := t.m[id]
	if !ok || time.Now().After(v.expires) {
		return Job{}, false
	}
	if tarball {
		if v.tarball || !v.spec {
			return Job{}, false
		}
		v.tarball = true
	} else {
		if v.spec {
			return Job{}, false
		}
		v.spec = true
	}
	return v.job, true
}

// Handler serves the cell API under prefix: GET {prefix}/jobs/{ticket} is
// a job, GET {prefix}/jobs/{ticket}/package its tarball, each once, with
// the ticket as the bearer token too. Serve it on berth's internal
// listener, which only sandboxes reach.
func (t *Tickets) Handler(prefix string) http.Handler {
	prefix = strings.TrimSuffix(prefix, "/")
	mux := http.NewServeMux()
	auth := func(r *http.Request) (string, bool) {
		id := r.PathValue("ticket")
		return id, r.Header.Get("Authorization") == "Bearer "+id
	}
	mux.HandleFunc("GET "+prefix+"/jobs/{ticket}", func(w http.ResponseWriter, r *http.Request) {
		id, ok := auth(r)
		if !ok {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		j, ok := t.take(id, false)
		if !ok {
			http.Error(w, "no such job", http.StatusNotFound)
			return
		}
		s := j.Spec
		body := map[string]any{
			"package_url": id + "/package", "integrity": s.Package.Integrity, "env": nonNilMap(s.Env),
			"options": s.Options, "network": s.Network, "inspect": j.Inspect, "tool": j.Tool, "args": j.Args,
			"ms": j.MS, "agent": j.Agent,
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(body)
	})
	mux.HandleFunc("GET "+prefix+"/jobs/{ticket}/package", func(w http.ResponseWriter, r *http.Request) {
		id, ok := auth(r)
		if !ok {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		j, ok := t.take(id, true)
		if !ok {
			http.Error(w, "no such package", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/gzip")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(j.Spec.Package.Tarball)
	})
	return mux
}

func nonNilMap(m map[string]string) map[string]string {
	if m == nil {
		return map[string]string{}
	}
	return m
}
