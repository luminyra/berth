package hosted

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync/atomic"
	"time"

	"github.com/luminyra/berth/internal/domain/plugin"
	"github.com/luminyra/dock"
	"github.com/luminyra/isle"
)

// IsleConfig configures cells in isle sandboxes.
type IsleConfig struct {
	Provider isle.Provider
	Shared   *SharedCells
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

// A restricted cell can receive jobs without network access to berth.
type restrictedProvider interface {
	isle.EgressChecker
	isle.Files
}

// Isle launches one sandbox per install. Providers with per-instance
// policies receive jobs over their file API. Other providers use tickets.
type Isle struct {
	cfg        IsleConfig
	restricted restrictedProvider
}

// NewIsle returns a launcher of isle cells.
func NewIsle(cfg IsleConfig) (*Isle, error) {
	if cfg.Provider == nil || cfg.Executor == nil || cfg.Image == "" || cfg.Template == "" {
		return nil, errors.New("hosted: isle cells need a provider, an executor, a template and an image")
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
	l := &Isle{cfg: cfg}
	if cfg.Network == "restricted" {
		l.restricted, _ = cfg.Provider.(restrictedProvider)
	}
	if l.restricted == nil && (cfg.Tickets == nil || cfg.CellURL == "") {
		return nil, errors.New("hosted: ticket delivery needs tickets and a cell URL")
	}
	return l, nil
}

// Launch creates the install's sandbox, or finds the one a lost response
// left, and loads the package in it once to list its tools.
func (l *Isle) Launch(ctx context.Context, s Spec) (Cell, error) {
	sum := sha256.Sum256([]byte(strings.Join([]string{s.Key, s.Stamp, l.cfg.Image, l.cfg.Template, l.cfg.Network}, "\x00")))
	key := "berth-" + hex.EncodeToString(sum[:20])
	spec := l.sandbox(s, key, time.Now().Add(l.cfg.Lifetime))
	c := &isleCell{l: l, spec: s, expires: spec.Expires, policy: spec.Egress}
	if l.cfg.Shared != nil && s.Key != "inspect" {
		c.key = key
	} else {
		// Inspections have no installed owner. Never let two temporary
		// inspections of the same package delete each other's instance.
		if s.Key == "inspect" {
			spec.Request = "inspect-" + rand.Text()
		}
		inst, err := l.start(ctx, spec)
		if err != nil {
			return nil, err
		}
		c.id = inst.ID
	}
	raw, err := c.run(ctx, Job{Inspect: true})
	if err != nil {
		return nil, errors.Join(err, c.close(ctx))
	}
	c.tools, err = loadedTools(raw, s.Package.RequireEvents)
	if err != nil {
		return nil, errors.Join(err, c.close(ctx))
	}
	return c, nil
}

func (l *Isle) sandbox(s Spec, request string, expires time.Time) isle.Spec {
	spec := isle.Spec{
		Request: request, Template: l.cfg.Template, Image: l.cfg.Image, CPU: l.cfg.CPU, MemoryMiB: l.cfg.MemoryMiB,
		Expires: expires, Require: isle.Capabilities{Commands: true, Network: l.cfg.Network},
	}
	if l.restricted != nil {
		spec.Require = isle.Capabilities{Commands: true, Files: true, Egress: true}
		spec.Egress = &isle.Egress{Allow: s.Network, Deny: isle.Internal()}
	}
	return spec
}

func (l *Isle) start(ctx context.Context, spec isle.Spec) (isle.Instance, error) {
	inst, err := l.cfg.Provider.FindByRequest(ctx, spec.Request)
	if errors.Is(err, isle.ErrMissing) {
		inst, err = l.cfg.Provider.Create(ctx, spec)
	}
	if err != nil {
		return isle.Instance{}, fmt.Errorf("sandbox: %w", err)
	}
	// OpenSandbox may return an instance before the agent and sidecar
	// accept requests. Poll only a read, never an upload or a command.
	if l.restricted != nil {
		ready, cancel := context.WithTimeout(ctx, 12*time.Second)
		defer cancel()
		for {
			_, err := l.restricted.List(ready, inst.ID, "/dev/shm")
			if err == nil {
				break
			}
			select {
			case <-ready.Done():
				cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
				defer stop()
				return isle.Instance{}, errors.Join(fmt.Errorf("sandbox not ready: %w", err), l.remove(cleanup, inst.ID))
			case <-time.After(150 * time.Millisecond):
			}
		}
	}
	return inst, nil
}

type isleCell struct {
	key     string // shared handle, resolved anew for each job
	l       *Isle
	id      string
	spec    Spec
	policy  *isle.Egress
	tools   []plugin.Tool
	expires time.Time
	closed  atomic.Bool
}

func (c *isleCell) Tools() []plugin.Tool { return c.tools }

func (c *isleCell) Alive() bool {
	return !c.closed.Load() && time.Until(c.expires) > HostTimeout+time.Minute
}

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

// execute verifies the live policy before handing over any credentials,
// including on a recovered instance. Never retry a failed command.
func (c *isleCell) execute(ctx context.Context, j Job) (string, error) {
	if c.closed.Load() {
		return "", isle.ErrMissing
	}
	cmd := quote(c.l.cfg.Bun) + " " + quote(c.l.cfg.HostPath)
	if p := c.l.restricted; p != nil {
		if err := p.CheckEgress(ctx, c.id, *c.policy); err != nil {
			// A cancelled policy read proves nothing about the sandbox.
			// Reject this job and verify the policy again on the next one.
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return "", err
			}
			return "", errors.Join(err, c.close(ctx))
		}
		header, err := json.Marshal(j.payload())
		if err != nil {
			return "", err
		}
		file := "/dev/shm/berth-" + rand.Text()
		body := io.MultiReader(bytes.NewReader(append(header, '\n')), bytes.NewReader(j.Spec.Package.Tarball))
		err = p.Upload(ctx, c.id, file, body)
		if err == nil {
			var out string
			out, err = c.l.cfg.Executor.Exec(ctx, c.id, cmd+" job-file "+quote(file))
			if err == nil {
				return out, nil // the host unlinks the job before loading the plugin
			}
		}
		// An interrupted upload or failed launch can leave a partial job.
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if removeErr := p.Remove(cleanup, c.id, file); removeErr != nil && !errors.Is(removeErr, isle.ErrMissing) {
			return "", errors.Join(err, removeErr, c.close(ctx))
		}
		return "", err
	}
	ticket, err := c.l.cfg.Tickets.Issue(ctx, j)
	if err != nil {
		return "", err
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()
		if err := c.l.cfg.Tickets.revoke(cleanup, ticket); err != nil {
			c.l.cfg.Logger.Warn("revoke sandbox ticket", "error", err)
		}
	}()
	url := strings.TrimSuffix(c.l.cfg.CellURL, "/") + "/jobs/" + ticket
	return c.l.cfg.Executor.Exec(ctx, c.id, cmd+" job "+quote(url)+" "+quote(ticket))
}

// run hands a job to the sandbox and returns the host's result.
func (c *isleCell) run(ctx context.Context, j Job) (json.RawMessage, error) {
	if c.key != "" {
		if c.closed.Load() {
			return nil, isle.ErrMissing
		}
		return c.sharedRun(ctx, j)
	}
	return c.runBound(ctx, j)
}

// runBound uses an instance owned by this handle or reserved for this job.
func (c *isleCell) runBound(ctx context.Context, j Job) (json.RawMessage, error) {
	j.Spec = c.spec
	stdout, err := c.execute(ctx, j)
	if err != nil {
		if errors.Is(err, isle.ErrMissing) {
			// A later call may launch a replacement. Do not replay this job.
			c.closed.Store(true)
		}
		return nil, fmt.Errorf("sandbox command: %w", err)
	}
	line := strings.TrimSpace(stdout)
	if _, last, ok := strings.CutLast(line, "\n"); ok {
		line = last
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
	return c.close(context.Background())
}

func (c *isleCell) close(ctx context.Context) error {
	if c.closed.Swap(true) || c.key != "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	return c.l.remove(ctx, c.id)
}

// quote quotes s for a POSIX shell.
func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// Job is one run of the host in a sandbox.
type Job struct {
	Spec    Spec
	Inspect bool
	Event   json.RawMessage
	Tool    string
	Args    json.RawMessage
	MS      int64
	Agent   string
}

func (j Job) payload() map[string]any {
	return map[string]any{
		"integrity": j.Spec.Package.Integrity, "env": nonNilMap(j.Spec.Env),
		"options": j.Spec.Options, "network": j.Spec.Network, "inspect": j.Inspect,
		"tool": j.Tool, "args": j.Args, "ms": j.MS, "agent": j.Agent, "event": j.Event,
	}
}

func nonNilMap(m map[string]string) map[string]string {
	if m == nil {
		return map[string]string{}
	}
	return m
}
