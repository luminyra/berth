package hosted_test

import (
	"context"
	"encoding/json"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/luminyra/berth/internal/adapter/hosted"
	"github.com/luminyra/berth/internal/application/plugins"
	"github.com/luminyra/berth/internal/domain/plugin"
	"github.com/luminyra/berth/internal/testkit"
	"github.com/luminyra/writ"
)

func needBun(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("bun"); err != nil {
		t.Skip("bun is not installed")
	}
}

func calcPackage(t *testing.T) plugins.Package {
	tgz := testkit.Calc(t)
	return plugins.Package{PluginID: "calc", Version: "0.1.0", Integrity: plugin.Integrity(tgz), Tarball: tgz}
}

func TestInspectCalc(t *testing.T) {
	needBun(t)
	pool := hosted.NewPool(hosted.NewProcesses(hosted.ProcessConfig{Dir: t.TempDir()}), hosted.PoolConfig{})
	defer pool.Close()
	tools, err := pool.Inspect(t.Context(), calcPackage(t))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range tools {
		names = append(names, tool.Name)
		if !json.Valid(tool.Input) {
			t.Errorf("%s: schema %s", tool.Name, tool.Input)
		}
	}
	if strings.Join(names, ",") != "eval,convert,date" {
		t.Fatalf("tools = %v", names)
	}
}

func target(t *testing.T, pkg plugins.Package, stamp string) plugins.Target {
	in := &plugin.Install{Root: writ.NewRoot("install-1"), PluginID: "calc", Version: "0.1.0", Options: map[string]any{}}
	m := &plugin.Manifest{ID: "calc", Runtime: plugin.Hosted}
	return plugins.Target{Install: in, Manifest: m, Stamp: stamp, Package: func(context.Context) (plugins.Package, error) { return pkg, nil }}
}

func TestCallCalc(t *testing.T) {
	needBun(t)
	pool := hosted.NewPool(hosted.NewProcesses(hosted.ProcessConfig{Dir: t.TempDir()}), hosted.PoolConfig{Idle: time.Millisecond})
	defer pool.Close()
	pkg := calcPackage(t)
	res, err := pool.Call(t.Context(), target(t, pkg, "a"), "eval", json.RawMessage(`{"expression":"0.1+0.2"}`))
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError || !strings.Contains(res.Content[0].Text, "3/10") {
		t.Fatalf("result = %+v", res)
	}
	res, err = pool.Call(t.Context(), target(t, pkg, "a"), "eval", json.RawMessage(`{"expression":"1/"}`))
	if err != nil || !res.IsError {
		t.Fatalf("bad expression: %+v, %v", res, err)
	}
	res, err = pool.Call(t.Context(), target(t, pkg, "b"), "nope", nil)
	if err != nil || !res.IsError {
		t.Fatalf("unknown tool: %+v, %v", res, err)
	}
	time.Sleep(5 * time.Millisecond)
	if n := pool.Reap(t.Context()); n != 1 {
		t.Fatalf("reaped %d", n)
	}
}
