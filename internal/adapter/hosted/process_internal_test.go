package hosted

import (
	"encoding/json"
	"io"
	"log/slog"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func testCell(t *testing.T) *processCell {
	t.Helper()
	cmd := exec.Command("sleep", "60")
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
	line, _ := json.Marshal(map[string]any{"id": 7, "result": "ok"})
	done := make(chan struct{})
	go func() {
		c.read(strings.NewReader(string(line) + "\n" + string(line) + "\n" + string(line) + "\n"))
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
