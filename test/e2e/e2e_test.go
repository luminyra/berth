//go:build integration

// Package e2e runs berth against PostgreSQL as an app would use it: an
// operator imports magpie-community's calc package as a hosted plugin and
// adds a small remote MCP server as a remote plugin; a user installs both
// with ward's access token; and the user's AI agent, a ward machine, calls
// their tools through the aggregated MCP endpoint and the per-plugin one.
// Hosted plugins run as local Bun processes: the isle runtime needs a
// sandbox service, which these tests do not have.
package e2e

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/luminyra/berth/internal/berth"
	"github.com/luminyra/berth/internal/domain/plugin"
	"github.com/luminyra/berth/internal/testkit"
	"github.com/luminyra/cask/casktest"
	"github.com/luminyra/dock"
	"github.com/luminyra/seal"
	"github.com/luminyra/seal/safe"
)

const (
	issuer = "https://ward.test"
	appID  = "app-1"
	user   = "0190a1b2-0000-7000-8000-000000000001"
	agent  = "machine_0190a1b2-0000-7000-8000-0000000000a1"
)

type logBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *logBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// ward signs access tokens and serves their keys.
type ward struct {
	signer *seal.Signer
	url    string
}

func startWard(t *testing.T) *ward {
	key, err := seal.GenerateKey("EdDSA")
	if err != nil {
		t.Fatal(err)
	}
	ring, err := seal.NewKeyRing(key)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := seal.NewSigner(seal.SignerConfig{Issuer: issuer, Keys: ring, Type: "at+jwt"})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle("GET /.well-known/jwks.json", ring.Handler(time.Minute))
	s := httptest.NewServer(mux)
	t.Cleanup(s.Close)
	return &ward{signer: signer, url: s.URL}
}

func (w *ward) token(t *testing.T, subject string, extra map[string]any) string {
	tok, err := w.signer.Sign(context.Background(), seal.Token{Subject: subject, Audience: []string{appID}, TTL: time.Hour, Extra: extra})
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

// remoteServer is a small MCP server: greet, which runs, and wipe, which
// its manifest says needs approval.
func remoteServer(t *testing.T) (string, *int) {
	srv, err := dock.NewServer(dock.Options{Name: "demo", Version: "1.0.0", Identity: dock.Static(dock.Principal{Subject: "berth"})})
	if err != nil {
		t.Fatal(err)
	}
	wiped := new(int)
	var mu sync.Mutex
	type greetIn struct {
		Name string `json:"name"`
	}
	err = srv.Add(
		dock.NewTool("greet", dock.Spec{Description: "Greets someone.", Input: dock.Object(dock.Required("name", dock.String()))}, func(_ context.Context, in greetIn) (*dock.Result, error) {
			return dock.TextResult("hello, " + in.Name), nil
		}),
		dock.NewTool("wipe", dock.Spec{Description: "Wipes a folder.", Input: dock.Object(dock.Required("folder", dock.String()))}, func(ctx context.Context, in struct {
			Folder string `json:"folder"`
		}) (*dock.Result, error) {
			if in.Folder == "/slow" { // runs until berth gives up on it
				<-ctx.Done()
				return nil, ctx.Err()
			}
			mu.Lock()
			defer mu.Unlock()
			*wiped++
			return dock.TextResult("wiped " + in.Folder), nil
		}),
	)
	if err != nil {
		t.Fatal(err)
	}
	s := httptest.NewServer(srv)
	t.Cleanup(s.Close)
	return s.URL, wiped
}

type env struct {
	t        *testing.T
	ward     *ward
	api      string
	pages    string
	operator string
	admin    string
	log      *logBuffer
}

func start(t *testing.T) *env {
	bun, err := exec.LookPath("bun")
	if err != nil {
		t.Skip("bun is not installed")
	}
	w := startWard(t)
	keys := map[string][2]string{}
	for _, name := range []string{"operator", "admin"} {
		key, record, err := seal.GenerateAPIKey("berth")
		if err != nil {
			t.Fatal(err)
		}
		keys[name] = [2]string{key, fmt.Sprintf(`{ name = %q, id = %q, hash = "%x" }`, name, record.ID, record.Hash)}
	}
	bridge := make([]byte, 32)
	for i := range bridge {
		bridge[i] = byte(i + 1)
	}
	// The pages' public URL must be known before they listen: take a free
	// port, which berth listens on.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	pagesAddr := l.Addr().String()
	_ = l.Close()
	l, err = net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	httpAddr := l.Addr().String()
	_ = l.Close()
	dir := t.TempDir()
	config := fmt.Sprintf(`
operators = [%[1]s]

[[apps]]
id = %[2]q
plugins = "open"
default_permission = "allow"
return_urls = ["https://app.test/"]
admin_keys = [%[3]s]

[auth]
issuer = %[4]q
jwks_url = "%[5]s/.well-known/jwks.json"

[database]
url = %[6]q

[http]
addr = %[7]q
public_url = "http://%[7]s"

[grpc]
addr = "127.0.0.1:0"

[internal]
addr = "127.0.0.1:0"

[pages]
addr = %[8]q
public_url = "http://%[8]s"

[secrets]
keyring = %[9]q
bridge_key = %[10]q

[storage]
dir = %[11]q

[hosted]
runtime = "process"
bun = %[12]q
dir = %[13]q

[network]
# The remote MCP server of the test listens on loopback.
allow = ["127.0.0.0/8"]

[log]
level = "debug"
`, keys["operator"][1], appID, keys["admin"][1], issuer, w.url, casktest.URL(t, "BERTH_TEST_DATABASE_URL"), httpAddr, pagesAddr,
		"1:"+safe.GenerateKey(), base64.StdEncoding.EncodeToString(bridge), filepath.Join(dir, "blobs"), bun, filepath.Join(dir, "cells"))
	path := filepath.Join(dir, "berth.toml")
	if err := os.WriteFile(path, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	e := &env{t: t, ward: w, operator: keys["operator"][0], admin: keys["admin"][0], log: &logBuffer{}}
	ctx, cancel := context.WithCancel(context.Background())
	started := make(chan map[string]net.Addr, 1)
	done := make(chan error, 1)
	go func() {
		done <- berth.Run(ctx, []string{"-config", path}, berth.Options{Version: "test", Log: e.log, Lookup: func(string) (string, bool) { return "", false },
			Started: func(a map[string]net.Addr) { started <- a }})
	}()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("berth: %v", err)
		}
		if t.Failed() {
			t.Log(e.log.String())
		}
	})
	select {
	case a := <-started:
		e.api, e.pages = "http://"+a["http"].String(), "http://"+a["pages"].String()
	case err := <-done:
		done <- nil
		t.Fatalf("berth did not start: %v\n%s", err, e.log.String())
	case <-time.After(30 * time.Second):
		t.Fatalf("berth did not start\n%s", e.log.String())
	}
	return e
}

// call makes an API call and decodes the answer into out, failing unless
// it has status want.
func (e *env) call(method, path, token string, body any, want int, out any) {
	e.t.Helper()
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			e.t.Fatal(err)
		}
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, e.api+path, r)
	if err != nil {
		e.t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer res.Body.Close()
	data, _ := io.ReadAll(res.Body)
	if res.StatusCode != want {
		e.t.Fatalf("%s %s: status %d, want %d: %s", method, path, res.StatusCode, want, data)
	}
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			e.t.Fatalf("%s %s: %v: %s", method, path, err, data)
		}
	}
}

// mcpResult is MCP's CallToolResult.
type mcpResult struct {
	Content []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
	Structured json.RawMessage `json:"structuredContent"`
	IsError    bool            `json:"isError"`
}

func (r mcpResult) text() string {
	var parts []string
	for _, c := range r.Content {
		parts = append(parts, c.Text)
	}
	return strings.Join(parts, "\n")
}

// mcp sends one JSON-RPC request to an MCP endpoint, statelessly.
func (e *env) mcp(path, token, method string, params any) json.RawMessage {
	e.t.Helper()
	body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	req, _ := http.NewRequest(http.MethodPost, e.api+path, bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer res.Body.Close()
	data, _ := io.ReadAll(res.Body)
	if res.StatusCode != http.StatusOK {
		e.t.Fatalf("%s %s: status %d: %s", path, method, res.StatusCode, data)
	}
	var answer struct {
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(data, &answer); err != nil {
		e.t.Fatalf("%s %s: %v: %s", path, method, err, data)
	}
	if answer.Error != nil {
		e.t.Fatalf("%s %s: error %d %s", path, method, answer.Error.Code, answer.Error.Message)
	}
	return answer.Result
}

func (e *env) tools(path, token string) []string {
	e.t.Helper()
	var list struct {
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(e.mcp(path, token, "tools/list", map[string]any{}), &list); err != nil {
		e.t.Fatal(err)
	}
	var names []string
	for _, t := range list.Tools {
		names = append(names, t.Name)
	}
	return names
}

func (e *env) callTool(path, token, name string, args any) mcpResult {
	e.t.Helper()
	var r mcpResult
	if err := json.Unmarshal(e.mcp(path, token, "tools/call", map[string]any{"name": name, "arguments": args}), &r); err != nil {
		e.t.Fatal(err)
	}
	return r
}

type install struct {
	ID       string `json:"id"`
	PluginID string `json:"pluginId"`
	Version  string `json:"version"`
	Revision string `json:"revision"`
}

func TestAgentCallsHostedAndRemotePlugins(t *testing.T) {
	e := start(t)
	remoteURL, wiped := remoteServer(t)
	userToken := e.ward.token(t, user, map[string]any{"sid": "s1"})
	agentToken := e.ward.token(t, agent, map[string]any{"machine_kind": "agent", "owner_id": user})

	// The operator imports calc as a hosted plugin, from its npm tarball,
	// and adds the remote server.
	tgz := testkit.Calc(t)
	var version struct {
		PluginID  string `json:"pluginId"`
		Version   string `json:"version"`
		Integrity string `json:"integrity"`
		Review    string `json:"review"`
		Tools     []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	e.call("POST", "/v1/admin/plugins:import", e.operator, map[string]any{
		"pluginId": "calc", "tarball": base64.StdEncoding.EncodeToString(tgz), "integrity": plugin.Integrity(tgz), "approve": true,
	}, 200, &version)
	if version.PluginID != "calc" || version.Version != "0.1.0" || len(version.Tools) != 3 || version.Review != "REVIEW_APPROVED" {
		t.Fatalf("imported %+v", version)
	}
	// A tarball whose integrity is not the one given is refused.
	e.call("POST", "/v1/admin/plugins:import", e.operator, map[string]any{
		"pluginId": "calc2", "tarball": base64.StdEncoding.EncodeToString(tgz), "integrity": "sha512-" + base64.StdEncoding.EncodeToString(make([]byte, 64)),
	}, 400, nil)

	manifest, _ := json.Marshal(map[string]any{
		"name": "Demo", "version": "1.0.0", "url": remoteURL,
		// The declared tools pin the set; wipe waits for the owner.
		"tools": []map[string]any{{"name": "greet"}, {"name": "wipe", "permission": "ask"}},
	})
	e.call("POST", "/v1/admin/plugins:addRemote", e.operator, map[string]any{"pluginId": "demo", "version": "1.0.0", "manifestJson": string(manifest), "approve": true}, 200, nil)
	// An app's admin key cannot run the market.
	e.call("POST", "/v1/admin/plugins:addRemote", e.admin, map[string]any{"pluginId": "demo2", "version": "1.0.0", "manifestJson": string(manifest)}, 403, nil)

	// The user sees both and installs both.
	var catalog struct {
		Plugins []struct {
			ID string `json:"id"`
		} `json:"plugins"`
	}
	e.call("GET", "/v1/plugins", userToken, nil, 200, &catalog)
	if len(catalog.Plugins) != 2 {
		t.Fatalf("catalog %+v", catalog)
	}
	var calc, demo install
	e.call("POST", "/v1/installs", userToken, map[string]any{"pluginId": "calc", "scope": "SCOPE_USER"}, 200, &calc)
	e.call("POST", "/v1/installs", userToken, map[string]any{"pluginId": "demo", "scope": "SCOPE_USER"}, 200, &demo)
	// The agent may not install for its owner.
	e.call("POST", "/v1/installs", agentToken, map[string]any{"pluginId": "calc", "scope": "SCOPE_USER"}, 403, nil)

	// The agent sees every tool through the aggregated endpoint, prefixed.
	names := e.tools("/mcp", agentToken)
	for _, want := range []string{"calc__eval", "calc__convert", "calc__date", "demo__greet", "demo__wipe"} {
		if !strings.Contains(strings.Join(names, " "), want) {
			t.Fatalf("tools %v lack %s", names, want)
		}
	}
	// The hosted plugin runs.
	r := e.callTool("/mcp", agentToken, "calc__eval", map[string]any{"expression": "0.1+0.2"})
	if r.IsError || !strings.Contains(r.text()+string(r.Structured), "3/10") {
		t.Fatalf("calc__eval: %+v", r)
	}
	// A tool error is the model's to read.
	if r := e.callTool("/mcp", agentToken, "calc__eval", map[string]any{"expression": "1/"}); !r.IsError {
		t.Fatalf("calc__eval of 1/: %+v", r)
	}
	// The remote plugin runs, through the per-plugin endpoint too, with
	// bare names.
	if r := e.callTool("/mcp", agentToken, "demo__greet", map[string]any{"name": "Ada"}); r.text() != "hello, Ada" {
		t.Fatalf("demo__greet: %+v", r)
	}
	if names := e.tools("/mcp/plugins/demo", agentToken); strings.Join(names, ",") != "greet,wipe" {
		t.Fatalf("demo's tools %v", names)
	}
	if r := e.callTool("/mcp/plugins/demo", agentToken, "greet", map[string]any{"name": "Grace"}); r.text() != "hello, Grace" {
		t.Fatalf("greet: %+v", r)
	}

	// wipe needs the owner's approval: the call waits, and runs once when
	// the user approves it.
	r = e.callTool("/mcp", agentToken, "demo__wipe", map[string]any{"folder": "/tmp/x"})
	if !strings.Contains(r.text(), "approval") || *wiped != 0 {
		t.Fatalf("demo__wipe: %+v", r)
	}
	var approvals struct {
		Approvals []struct {
			ID    string `json:"id"`
			Tool  string `json:"tool"`
			State string `json:"state"`
		} `json:"approvals"`
	}
	e.call("GET", "/v1/approvals?state=APPROVAL_STATE_PENDING", userToken, nil, 200, &approvals)
	if len(approvals.Approvals) != 1 || approvals.Approvals[0].Tool != "wipe" {
		t.Fatalf("approvals %+v", approvals)
	}
	// The agent cannot approve its own call.
	e.call("POST", "/v1/approvals/"+approvals.Approvals[0].ID+":decide", agentToken, map[string]any{"approve": true}, 403, nil)
	var decided struct {
		State      string `json:"state"`
		ResultJSON string `json:"resultJson"`
	}
	e.call("POST", "/v1/approvals/"+approvals.Approvals[0].ID+":decide", userToken, map[string]any{"approve": true}, 200, &decided)
	if decided.State != "APPROVAL_STATE_DONE" || !strings.Contains(decided.ResultJSON, "wiped /tmp/x") || *wiped != 1 {
		t.Fatalf("decided %+v, wiped %d", decided, *wiped)
	}
	// The agent asking again gets the result, without a second run.
	r = e.callTool("/mcp", agentToken, "demo__wipe", map[string]any{"folder": "/tmp/x"})
	if !strings.Contains(r.text(), "wiped /tmp/x") || *wiped != 1 {
		t.Fatalf("demo__wipe again: %+v, wiped %d", r, *wiped)
	}

	// A decider that gives up while the approved call runs does not leave
	// the approval running: its outcome is kept all the same.
	if r := e.callTool("/mcp", agentToken, "demo__wipe", map[string]any{"folder": "/slow"}); !strings.Contains(r.text(), "approval") {
		t.Fatalf("demo__wipe /slow: %+v", r)
	}
	e.call("GET", "/v1/approvals?state=APPROVAL_STATE_PENDING", userToken, nil, 200, &approvals)
	if len(approvals.Approvals) != 1 {
		t.Fatalf("approvals %+v", approvals)
	}
	slow := approvals.Approvals[0].ID
	req, _ := http.NewRequest("POST", e.api+"/v1/approvals/"+slow+":decide", strings.NewReader(`{"approve":true}`))
	req.Header.Set("Authorization", "Bearer "+userToken)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Grpc-Timeout", "1S")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode == http.StatusOK {
		t.Fatalf("a decision past its deadline: %d", res.StatusCode)
	}
	// The gateway answers at the deadline; the decision ends just after.
	state := ""
	for deadline := time.Now().Add(10 * time.Second); state != "APPROVAL_STATE_FAILED" && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		e.call("GET", "/v1/approvals?all=true", userToken, nil, 200, &approvals)
		for _, a := range approvals.Approvals {
			if a.ID == slow {
				state = a.State
			}
		}
	}
	if state != "APPROVAL_STATE_FAILED" {
		t.Fatalf("the abandoned decision's approval: %+v", approvals)
	}

	// The user denies calc's convert, and turns the install off for the
	// agent: its tools disappear.
	e.call("PATCH", "/v1/installs/"+calc.ID, userToken, map[string]any{"toolPermissions": map[string]string{"convert": "PERMISSION_DENY"}, "revision": calc.Revision}, 200, &calc)
	if r := e.callTool("/mcp", agentToken, "calc__convert", map[string]any{"value": "1", "from": "km", "to": "m"}); !r.IsError {
		t.Fatalf("denied calc__convert: %+v", r)
	}
	e.call("PATCH", "/v1/installs/"+calc.ID, userToken, map[string]any{"agents": map[string]bool{agent: false}, "revision": calc.Revision}, 200, &calc)
	if names := e.tools("/mcp", agentToken); strings.Contains(strings.Join(names, " "), "calc__") {
		t.Fatalf("tools after disabling calc for the agent: %v", names)
	}

	// The app's backend reads the audit trail.
	var trail struct {
		Events []struct {
			Action string `json:"action"`
		} `json:"events"`
	}
	e.call("GET", "/v1/admin/app/audit", e.admin, nil, 200, &trail)
	if len(trail.Events) == 0 {
		t.Fatal("no audit events")
	}
}
