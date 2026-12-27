package hosted

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os/exec"
	"strings"
	"testing"
	"time"
)

type stalledInput struct {
	io.WriteCloser
	started chan struct{}
}

func (w stalledInput) Write(b []byte) (int, error) {
	close(w.started)
	return w.WriteCloser.Write(b)
}

// A host that does not read its stdin must not hold up queued requests
// beyond their own deadlines or survive a cancelled partial write.
func TestBlockedProcessCell(t *testing.T) {
	cmd := exec.CommandContext(t.Context(), "sleep", "60")
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Skip("no sleep command:", err)
	}
	started := make(chan struct{})
	c := &processCell{cmd: cmd, stdin: stalledInput{in, started}, pending: map[int64]chan reply{}, done: make(chan struct{})}
	waited := make(chan struct{})
	go func() { _ = cmd.Wait(); c.exit(); close(waited) }()
	defer func() { _ = cmd.Process.Kill(); <-waited }()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := c.request(ctx, "call", strings.Repeat("x", 1<<20))
		done <- err
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("request did not reach stdin")
	}
	queued, stop := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer stop()
	// Avoid hanging the test if cancellation stops working.
	watchdog := time.AfterFunc(5*time.Second, func() { _ = cmd.Process.Kill() })
	defer watchdog.Stop()
	if _, err := c.request(queued, "call", nil); !errors.Is(err, context.DeadlineExceeded) || !c.Alive() {
		t.Fatalf("queued request: %v, alive %t", err, c.Alive())
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) || c.Alive() {
			t.Fatalf("writing request: %v, alive %t", err, c.Alive())
		}
	case <-time.After(3 * time.Second):
		t.Fatal("write did not return after cancellation")
	}
}

func testCell(t *testing.T) *processCell {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Skip("no sleep command:", err)
	}
	c := &processCell{cmd: cmd, pending: map[int64]chan reply{}, done: make(chan struct{}), log: slog.New(slog.DiscardHandler)}
	go func() { _ = cmd.Wait(); c.exit() }()
	t.Cleanup(func() { _ = cmd.Process.Kill() })
	return c
}

// A line longer than the limit stops the host: the cell is dead at once,
// rather than alive with nobody reading its answers.
func TestReadStopsHostOnLongLine(t *testing.T) {
	c := testCell(t)
	c.read(io.MultiReader(strings.NewReader(`{"id":1,"result":"`), strings.NewReader(strings.Repeat("x", maxLine+1))))
	select {
	case <-c.done:
	case <-time.After(5 * time.Second):
		t.Fatal("the host still runs")
	}
	if c.Alive() {
		t.Fatal("the cell is alive")
	}
}

// A host that answers an ID twice does not stall the reader.
func TestReadIgnoresRepeatedAnswers(t *testing.T) {
	c := testCell(t)
	ch := make(chan reply, 1)
	c.pending[7] = ch
	const line = "{\"id\":7,\"result\":\"ok\"}\n"
	done := make(chan struct{})
	go func() {
		c.read(strings.NewReader(strings.Repeat(line, 3)))
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the reader stalled on a repeated answer")
	}
	if r := <-ch; string(r.result) != `"ok"` {
		t.Fatalf("reply %+v", r)
	}
	if !c.Alive() {
		t.Fatal("a readable host was stopped")
	}
}
