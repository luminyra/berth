package hosted

import (
	"bufio"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/luminyra/berth/internal/domain/plugin"
	"github.com/luminyra/dock"
)

// HostScript is berth's Bun host.
//
//go:embed host.mjs
var HostScript []byte

// ProcessConfig configures local process cells.
type ProcessConfig struct {
	// Bun is the bun executable; empty finds it on PATH.
	Bun string
	// Dir is where cells unpack packages and keep their files; empty is a
	// directory under os.TempDir.
	Dir string
	// LoadTimeout bounds loading a package. Zero is 30 seconds.
	LoadTimeout time.Duration
	Logger      *slog.Logger
}

// Processes launches cells as local Bun processes, one per install, with
// a stripped environment that holds only the install's credentials, and
// each in its own working directory.
//
// A process is not a sandbox: it shares the host's file system, network
// and kernel. Use it for development and tests, and isle cells where
// plugins come from anyone but the operator.
type Processes struct {
	cfg  ProcessConfig
	host string
	once sync.Once
	err  error
}

// NewProcesses returns a launcher of local processes.
func NewProcesses(cfg ProcessConfig) *Processes {
	if cfg.Bun == "" {
		cfg.Bun = "bun"
	}
	if cfg.Dir == "" {
		cfg.Dir = filepath.Join(os.TempDir(), "berth-cells")
	}
	if cfg.LoadTimeout <= 0 {
		cfg.LoadTimeout = 30 * time.Second
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	return &Processes{cfg: cfg}
}

func (p *Processes) prepare() error {
	p.once.Do(func() {
		if p.cfg.Bun, p.err = exec.LookPath(p.cfg.Bun); p.err != nil {
			return
		}
		// Resolve paths before starting any cell in its own working directory.
		if p.cfg.Bun, p.err = filepath.Abs(p.cfg.Bun); p.err != nil {
			return
		}
		if p.cfg.Dir, p.err = filepath.Abs(p.cfg.Dir); p.err != nil {
			return
		}
		if p.err = os.MkdirAll(p.cfg.Dir, 0o700); p.err != nil {
			return
		}
		p.host = filepath.Join(p.cfg.Dir, "host.mjs")
		p.err = os.WriteFile(p.host, HostScript, 0o600)
	})
	return p.err
}

// Launch unpacks the package and starts its host.
func (p *Processes) Launch(ctx context.Context, s Spec) (Cell, error) {
	if err := p.prepare(); err != nil {
		return nil, err
	}
	pkgDir, err := p.unpack(s)
	if err != nil {
		return nil, err
	}
	work, err := os.MkdirTemp(p.cfg.Dir, "cell-")
	if err != nil {
		return nil, err
	}
	// A cell outlives its first request. The pool stops it on retirement.
	cmd := &exec.Cmd{Path: p.cfg.Bun, Args: []string{p.cfg.Bun, p.host, "serve"}, Dir: work}
	env := []string{"HOME=" + work, "TMPDIR=" + work, "PATH=" + os.Getenv("PATH"), "NODE_ENV=production"}
	for k, v := range s.Env {
		env = append(env, k+"="+v)
	}
	cmd.Env = env
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	cmd.Stderr = &logWriter{log: p.cfg.Logger, key: s.Key}
	if err := cmd.Start(); err != nil {
		_ = os.RemoveAll(work)
		return nil, fmt.Errorf("start bun: %w", err)
	}
	c := &processCell{cmd: cmd, stdin: stdin, work: work, pending: map[int64]chan reply{}, done: make(chan struct{}), log: p.cfg.Logger.With(slog.String("cell", s.Key))}
	go c.read(stdout)
	go func() { _ = cmd.Wait(); c.exit() }()

	lctx, cancel := context.WithTimeout(ctx, p.cfg.LoadTimeout)
	defer cancel()
	options := s.Options
	if options == nil {
		options = map[string]any{}
	}
	network := s.Network
	if network == nil {
		network = []string{}
	}
	raw, err := c.request(lctx, "load", map[string]any{"dir": pkgDir, "options": options, "network": network})
	if err != nil {
		_ = c.Close()
		return nil, fmt.Errorf("load: %w", err)
	}
	c.tools, err = loadedTools(raw, s.Package.RequireEvents)
	if err != nil {
		_ = c.Close()
		return nil, fmt.Errorf("load: %w", err)
	}
	return c, nil
}

// unpack extracts a package once per integrity, from its checked tarball.
func (p *Processes) unpack(s Spec) (string, error) {
	sum := sha256.Sum256([]byte(s.Package.Integrity))
	dir := filepath.Join(p.cfg.Dir, "pkg-"+hex.EncodeToString(sum[:16]))
	if _, err := os.Stat(filepath.Join(dir, "package.json")); err == nil {
		return dir, nil
	}
	if err := plugin.CheckIntegrity(s.Package.Tarball, s.Package.Integrity); err != nil {
		return "", err
	}
	a, err := plugin.ReadArchive(s.Package.Tarball)
	if err != nil {
		return "", err
	}
	tmp, err := os.MkdirTemp(p.cfg.Dir, "unpack-")
	if err != nil {
		return "", err
	}
	for _, f := range slices.Sorted(maps.Keys(a.Files)) {
		path := filepath.Join(tmp, filepath.FromSlash(f))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return "", err
		}
		if err := os.WriteFile(path, a.Files[f], 0o600); err != nil {
			return "", err
		}
	}
	if err := os.Rename(tmp, dir); err != nil {
		_ = os.RemoveAll(tmp)
		if _, statErr := os.Stat(filepath.Join(dir, "package.json")); statErr == nil {
			return dir, nil // another launch unpacked it first
		}
		return "", err
	}
	return dir, nil
}

// maxLine bounds a line the host writes, such as a tool's answer.
const maxLine = 16 << 20

type reply struct {
	result json.RawMessage
	err    error
}

type processCell struct {
	cmd   *exec.Cmd
	stdin io.WriteCloser
	work  string
	tools []plugin.Tool
	log   *slog.Logger

	writing chan struct{}
	mu      sync.Mutex
	next    int64
	pending map[int64]chan reply
	dead    atomic.Bool
	done    chan struct{}
	closing sync.Once
}

func (c *processCell) Tools() []plugin.Tool { return c.tools }

func (c *processCell) Alive() bool { return !c.dead.Load() }

func (c *processCell) Call(ctx context.Context, tool string, args json.RawMessage, agent string) (*dock.Result, error) {
	if len(args) == 0 {
		args = json.RawMessage("{}")
	}
	ms := HostTimeout.Milliseconds()
	if d, ok := ctx.Deadline(); ok {
		ms = min(ms, time.Until(d).Milliseconds())
	}
	raw, err := c.request(ctx, "call", map[string]any{"name": tool, "args": args, "ms": ms, "agent": agent})
	if err != nil {
		return nil, err
	}
	var r hostResult
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, err
	}
	return r.dock(), nil
}

func (c *processCell) request(ctx context.Context, method string, params any) (json.RawMessage, error) {
	if c.dead.Load() {
		return nil, errors.New("the plugin's host exited")
	}
	c.mu.Lock()
	if c.writing == nil {
		c.writing = make(chan struct{}, 1)
	}
	c.next++
	id := c.next
	ch := make(chan reply, 1)
	c.pending[id] = ch
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
	}()
	line, err := json.Marshal(map[string]any{"id": id, "method": method, "params": params})
	if err != nil {
		return nil, err
	}
	if err := c.write(ctx, append(line, '\n')); err != nil {
		return nil, err
	}
	select {
	case r := <-ch:
		return r.result, r.err
	case <-c.done:
		return nil, errors.New("the plugin's host exited")
	case <-ctx.Done():
		return nil, context.Cause(ctx)
	}
}

// Waiting writers can leave independently. Once a write has started, a
// cancelled partial JSON line makes the stream unusable. Stop the host to
// unblock the pipe and let the pool replace it on the next request.
func (c *processCell) write(ctx context.Context, line []byte) error {
	select {
	case c.writing <- struct{}{}:
		defer func() { <-c.writing }()
	case <-ctx.Done():
		return context.Cause(ctx)
	case <-c.done:
		return errors.New("the plugin's host exited")
	}
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	stop := context.AfterFunc(ctx, func() {
		c.exit()
		_ = c.cmd.Process.Kill()
	})
	_, err := c.stdin.Write(line)
	if !stop() {
		return context.Cause(ctx)
	}
	if err != nil {
		return fmt.Errorf("the plugin's host is gone: %w", err)
	}
	return nil
}

func (c *processCell) read(r io.Reader) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), maxLine)
	for sc.Scan() {
		var m struct {
			ID      int64                     `json:"id"`
			Result  json.RawMessage           `json:"result"`
			Error   *struct{ Message string } `json:"error"`
			Event   string                    `json:"event"`
			Level   string                    `json:"level"`
			Message string                    `json:"message"`
		}
		if json.Unmarshal(sc.Bytes(), &m) != nil {
			continue
		}
		if m.Event == "log" {
			c.log.Info("plugin log", slog.String("level", m.Level), slog.String("message", m.Message))
			continue
		}
		c.mu.Lock()
		ch := c.pending[m.ID]
		c.mu.Unlock()
		if ch == nil {
			continue
		}
		r := reply{result: m.Result}
		if m.Error != nil {
			r = reply{err: errors.New(m.Error.Message)}
		}
		// A host that answers an ID twice must not stall the reader: the
		// first answer is the one that counts.
		select {
		case ch <- r:
		default:
		}
	}
	// The host still runs but its answers no longer read, such as after a
	// line longer than the limit: end it, so that calls fail at once and
	// the pool replaces the cell, instead of each waiting for its deadline.
	if err := sc.Err(); err != nil {
		c.log.Warn("the plugin's host answered unreadably; stopping it", slog.Any("error", err))
		if c.cmd != nil && c.cmd.Process != nil {
			_ = c.cmd.Process.Kill()
		}
		c.exit()
	}
}

func (c *processCell) exit() {
	if c.dead.CompareAndSwap(false, true) {
		close(c.done)
	}
}

func (c *processCell) Close() error {
	c.closing.Do(func() {
		_ = c.stdin.Close()
		select {
		case <-c.done:
		case <-time.After(2 * time.Second):
			_ = c.cmd.Process.Kill()
			<-c.done
		}
		_ = os.RemoveAll(c.work)
	})
	return nil
}

// logWriter passes a host's stderr to the log.
type logWriter struct {
	log *slog.Logger
	key string
}

func (w *logWriter) Write(b []byte) (int, error) {
	w.log.Warn("plugin host stderr", slog.String("cell", w.key), slog.String("output", string(b[:min(len(b), 4000)])))
	return len(b), nil
}
