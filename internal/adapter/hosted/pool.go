// Package hosted runs hosted plugins: npm packages in magpie's community
// plugin format, loaded by berth's Bun host (host.mjs) in cells.
//
// A cell is one install's running plugin. Installs never share a cell: a
// plugin reads its credentials from its environment and keeps module
// state, so a cell shared between tenants, or between plugins, would leak
// one's secrets or data to another. A cell is keyed by the install and
// stamped with what it loaded: the version, the options and the
// credentials. A changed stamp replaces the cell; an idle one is reaped.
//
// Cells run on a Launcher: local Bun processes, for development and tests,
// or isle sandboxes in production.
package hosted

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/luminyra/berth/internal/application/plugins"
	"github.com/luminyra/berth/internal/domain/plugin"
	"github.com/luminyra/dock"
	"github.com/luminyra/errs"
)

// HostTimeout is how long the host gives a tool, as magpie's host does.
const HostTimeout = 55 * time.Second

// Spec is what a cell loads.
type Spec struct {
	// Key names the cell: an install's ID, or "inspect" for a package
	// loaded without an install.
	Key string
	// Stamp changes when what the cell loaded changes.
	Stamp   string
	Package plugins.Package
	// Env holds the credentials, by environment variable.
	Env     map[string]string
	Options map[string]any
	// Network lists the hosts the plugin may reach.
	Network []string
}

// Cell is one install's running plugin.
type Cell interface {
	// Tools are the tools the plugin gave when it loaded.
	Tools() []plugin.Tool
	// Call runs a tool, args being a JSON object.
	Call(ctx context.Context, tool string, args json.RawMessage, agent string) (*dock.Result, error)
	// Alive reports whether the cell can still take calls.
	Alive() bool
	Close() error
}

// Launcher starts cells.
type Launcher interface {
	Launch(ctx context.Context, s Spec) (Cell, error)
}

// PoolConfig configures a Pool.
type PoolConfig struct {
	// MaxCells bounds the running cells; the least recently used goes
	// first. Zero is 200.
	MaxCells int
	// Idle is how long an unused cell lives. Zero is ten minutes.
	Idle   time.Duration
	Logger *slog.Logger
}

// Pool keeps the cells of installs.
type Pool struct {
	launcher Launcher
	cfg      PoolConfig

	mu    sync.Mutex
	cells map[string]*slot
}

type slot struct {
	mu    sync.Mutex // held while launching
	stamp string
	cell  Cell
	used  time.Time
}

var _ plugins.Inspector = (*Pool)(nil)

// NewPool returns a pool of cells on launcher.
func NewPool(launcher Launcher, cfg PoolConfig) *Pool {
	if cfg.MaxCells <= 0 {
		cfg.MaxCells = 200
	}
	if cfg.Idle <= 0 {
		cfg.Idle = 10 * time.Minute
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	return &Pool{launcher: launcher, cfg: cfg, cells: map[string]*slot{}}
}

// Inspect loads a package without credentials or options and lists its
// tools.
func (p *Pool) Inspect(ctx context.Context, pkg plugins.Package) ([]plugin.Tool, error) {
	c, err := p.launcher.Launch(ctx, Spec{Key: "inspect", Stamp: pkg.Integrity, Package: pkg})
	if err != nil {
		return nil, err
	}
	defer c.Close()
	return c.Tools(), nil
}

// Call runs a tool of a hosted install, starting its cell when needed.
func (p *Pool) Call(ctx context.Context, t plugins.Target, tool string, args json.RawMessage) (*dock.Result, error) {
	c, err := p.cell(ctx, t)
	if err != nil {
		return nil, err
	}
	return c.Call(ctx, tool, args, t.Agent)
}

// Tools lists the tools a hosted install's cell gives.
func (p *Pool) Tools(ctx context.Context, t plugins.Target) ([]plugin.Tool, error) {
	c, err := p.cell(ctx, t)
	if err != nil {
		return nil, err
	}
	return c.Tools(), nil
}

func (p *Pool) cell(ctx context.Context, t plugins.Target) (Cell, error) {
	key := t.Install.ID()
	var s *slot
	for {
		p.mu.Lock()
		got, ok := p.cells[key]
		if !ok {
			got = &slot{}
			p.cells[key] = got
		}
		p.mu.Unlock()
		got.mu.Lock()
		p.mu.Lock()
		current := p.cells[key] == got
		p.mu.Unlock()
		if current {
			s = got
			break
		}
		got.mu.Unlock() // evicted meanwhile
	}
	defer s.mu.Unlock()
	if s.cell != nil && (s.stamp != t.Stamp || !s.cell.Alive()) {
		_ = s.cell.Close()
		s.cell = nil
	}
	if s.cell == nil {
		if t.Package == nil {
			return nil, errs.Wrap(plugin.ErrUnsupported, "not a hosted plugin")
		}
		pkg, err := t.Package(ctx)
		if err != nil {
			return nil, err
		}
		c, err := p.launcher.Launch(ctx, Spec{Key: key, Stamp: t.Stamp, Package: pkg, Env: Env(t.Manifest, t.Credentials),
			Options: t.Install.Options, Network: t.Manifest.Network})
		if err != nil {
			return nil, errs.Wrap(plugin.ErrUnavailable, "the plugin did not start: "+err.Error(),
				errs.Public.Attr("The plugin did not start. Try again, or ask the app's operator."))
		}
		s.cell, s.stamp = c, t.Stamp
		p.evict(key)
	}
	s.used = time.Now()
	return s.cell, nil
}

// evict closes the least recently used cells above MaxCells, never keep.
func (p *Pool) evict(keep string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for len(p.cells) > p.cfg.MaxCells {
		var oldest string
		var at time.Time
		for k, s := range p.cells {
			if k == keep || !s.mu.TryLock() {
				continue
			}
			used := s.used
			s.mu.Unlock()
			if oldest == "" || used.Before(at) {
				oldest, at = k, used
			}
		}
		if oldest == "" {
			return
		}
		p.closeLocked(oldest)
	}
}

func (p *Pool) closeLocked(key string) {
	s := p.cells[key]
	delete(p.cells, key)
	go func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.cell != nil {
			_ = s.cell.Close()
			s.cell = nil
		}
	}()
}

// Reap closes the cells idle for longer than the pool's Idle, and returns
// how many it closed.
func (p *Pool) Reap(context.Context) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := 0
	for k, s := range p.cells {
		if !s.mu.TryLock() {
			continue
		}
		idle := time.Since(s.used) > p.cfg.Idle
		s.mu.Unlock()
		if idle {
			p.closeLocked(k)
			n++
		}
	}
	return n
}

// Close closes every cell.
func (p *Pool) Close() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	var failures []error
	for k, s := range p.cells {
		s.mu.Lock()
		if s.cell != nil {
			failures = append(failures, s.cell.Close())
		}
		s.mu.Unlock()
		delete(p.cells, k)
	}
	return errors.Join(failures...)
}

// Env is the environment of a plugin's credentials: each under its env
// name, or its name in upper case.
func Env(m *plugin.Manifest, creds map[string]string) map[string]string {
	env := make(map[string]string, len(creds))
	for _, c := range m.Credentials {
		v, ok := creds[c.Name]
		if !ok {
			continue
		}
		env[EnvName(c)] = v
	}
	return env
}

// EnvName is the environment variable of a credential.
func EnvName(c plugin.Credential) string {
	if c.Env != "" {
		return c.Env
	}
	return strings.ToUpper(strings.NewReplacer("-", "_", ".", "_").Replace(c.Name))
}

// hostResult is what the host answers a call.
type hostResult struct {
	Text    string `json:"text"`
	IsError bool   `json:"isError"`
}

func (r hostResult) dock() *dock.Result {
	res := &dock.Result{Content: []dock.Content{dock.Text(r.Text)}, IsError: r.IsError}
	if !r.IsError && strings.HasPrefix(strings.TrimSpace(r.Text), "{") && json.Valid([]byte(r.Text)) {
		res.Structured = []byte(r.Text)
	}
	return res
}

// hostTool is a tool as the host lists it.
type hostTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Schema      json.RawMessage `json:"schema"`
}

func toolsOf(list []hostTool) []plugin.Tool {
	out := make([]plugin.Tool, 0, len(list))
	for _, t := range list {
		schema := t.Schema
		if len(schema) == 0 || string(schema) == "null" {
			schema = json.RawMessage(`{"type":"object","properties":{}}`)
		}
		out = append(out, plugin.Tool{Name: t.Name, Description: t.Description, Input: schema})
	}
	return out
}
