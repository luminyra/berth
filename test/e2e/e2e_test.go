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
	"errors"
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
	tok, err := w.signer.Sign(t.Context(), seal.Token{Subject: subject, Audience: []string{appID}, TTL: time.Hour, Extra: extra})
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
	testCtx := t.Context()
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
			if in.Folder == "/slow" {
				// The MCP call can outlive the client. Release it before
				// httptest.Server.Close waits for the tool's own deadline.
				select {
				case <-ctx.Done():
					return nil, ctx.Err()
				case <-testCtx.Done():
					return nil, testCtx.Err()
				}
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
	grpcAddr string
	config   string
	operator string
	admin    string
	log      *logBuffer
}

func start(t *testing.T) *env       { return startConfigured(t, false, "", "") }
func startHosted(t *testing.T) *env { return startConfigured(t, true, "", "") }

func startConfigured(t *testing.T, requireHosted bool, controller, additional string) *env {
	bun, err := exec.LookPath("bun")
	runtime := "off"
	if err == nil {
		runtime = "process"
	} else if requireHosted {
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
	l, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	pagesAddr := l.Addr().String()
	_ = l.Close()
	l, err = (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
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
console_admin_role = "berth_admin"
console_operator_role = "berth_operator"
default_permission = "allow"
return_urls = ["https://app.test/"]
admin_keys = [%[3]s]
%[14]s
%[15]s

[auth]
issuer = %[4]q
jwks_url = "%[5]s/.well-known/jwks.json"
gateway_secrets = [%[17]q]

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
runtime = %[16]q
bun = %[12]q
dir = %[13]q

[network]
# The remote MCP server of the test listens on loopback.
allow = ["127.0.0.0/8"]

[log]
level = "debug"
`, keys["operator"][1], appID, keys["admin"][1], issuer, w.url, casktest.URL(t, "BERTH_TEST_DATABASE_URL"), httpAddr, pagesAddr,
		"1:"+safe.GenerateKey(), base64.StdEncoding.EncodeToString(bridge), filepath.Join(dir, "blobs"), bun, filepath.Join(dir, "cells"), controller, additional, runtime, gatewaySecret)
	e := &env{t: t, ward: w, operator: keys["operator"][0], admin: keys["admin"][0], log: &logBuffer{}, config: config}
	return runConfigured(t, e)
}

func runConfigured(t *testing.T, e *env) *env {
	path := filepath.Join(t.TempDir(), "berth.toml")
	if err := os.WriteFile(path, []byte(e.config), 0o600); err != nil {
		t.Fatal(err)
	}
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
		e.api, e.pages, e.grpcAddr = "http://"+a["http"].String(), "http://"+a["pages"].String(), a["grpc"].String()
	case err := <-done:
		done <- nil
		t.Fatalf("berth did not start: %v\n%s", err, e.log.String())
	case <-time.After(30 * time.Second):
		t.Fatalf("berth did not start\n%s", e.log.String())
	}
	return e
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func request(t *testing.T, method, url string, body io.Reader) *http.Request {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, url, body)
	if err != nil {
		t.Fatal(err)
	}
	return req
}

func readBody(res *http.Response) ([]byte, error) {
	b, err := io.ReadAll(res.Body)
	return b, errors.Join(err, res.Body.Close())
}

// call makes an API call and decodes the answer into out, failing unless
// it has status want.
func (e *env) call(method, path, token string, body any, want int, out any) {
	e.t.Helper()
	var r io.Reader
	if body != nil {
		r = bytes.NewReader(mustJSON(e.t, body))
	}
	req := request(e.t, method, e.api+path, r)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	data, err := readBody(res)
	if err != nil {
		e.t.Fatal(err)
	}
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
	body := mustJSON(e.t, map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	req := request(e.t, http.MethodPost, e.api+path, bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	data, err := readBody(res)
	if err != nil {
		e.t.Fatal(err)
	}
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
	e := startHosted(t)
	remoteURL, wiped := remoteServer(t)
	userToken := e.ward.token(t, user, map[string]any{"sid": "s1"})
	agentToken := e.ward.token(t, agent, map[string]any{"machine_kind": "agent", "owner_id": user})

	adminToken := e.ward.token(t, user, map[string]any{"sid": "s2", "roles": []string{"berth_admin"}})
	operatorToken := e.ward.token(t, user, map[string]any{"sid": "s3", "roles": []string{"berth_operator"}})
	var me struct {
		Admin, Operator bool
		AppID, UserID   string
	}
	e.call("GET", "/v1/console/me", adminToken, nil, 200, &me)
	if !me.Admin || me.Operator || me.AppID != appID || me.UserID != user {
		t.Fatalf("unexpected console identity %+v", me)
	}
	e.call("GET", "/v1/console/me", "bad", nil, 401, nil)
	e.call("GET", "/v1/console/me", agentToken, nil, 403, nil)
	e.call("GET", "/v1/console/app/plugins", userToken, nil, 403, nil)
	e.call("GET", "/v1/console/app/plugins", adminToken, nil, 200, nil)
	e.call("GET", "/v1/console/plugins", adminToken, nil, 403, nil)
	e.call("GET", "/v1/console/app/plugins", operatorToken, nil, 403, nil)
	e.call("GET", "/v1/console/plugins", operatorToken, nil, 200, nil)
	e.call("POST", "/v1/console/app/events", adminToken, nil, 404, nil)
	e.call("GET", "/v1/admin/plugins", operatorToken, nil, 403, nil)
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

	manifest := mustJSON(t, map[string]any{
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
	var offer struct {
		ChecksExpectedVersion bool
		Version               struct{ Version string }
	}
	e.call("GET", "/v1/plugins/calc", userToken, nil, 200, &offer)
	if !offer.ChecksExpectedVersion || offer.Version.Version != version.Version {
		t.Fatalf("offer %+v", offer)
	}
	e.call("POST", "/v1/installs", userToken, map[string]any{"pluginId": "calc", "expectedVersion": "0.0.1"}, 409, nil)
	var calc, demo install
	e.call("POST", "/v1/installs", userToken, map[string]any{"pluginId": "calc", "scope": "SCOPE_USER", "expectedVersion": offer.Version.Version}, 200, &calc)
	e.call("POST", "/v1/installs", userToken, map[string]any{"pluginId": "demo", "scope": "SCOPE_USER"}, 200, &demo)
	// A manifest with just reviewed names must not hide remote schemas.
	var ownerTools struct {
		Tools []struct{ Name, Description, InputSchemaJSON, Permission string }
	}
	e.call("GET", "/v1/installs/"+demo.ID+"/tools", userToken, nil, 200, &ownerTools)
	if len(ownerTools.Tools) != 2 || ownerTools.Tools[1].Name != "demo__wipe" || ownerTools.Tools[1].Permission != "PERMISSION_ASK" ||
		ownerTools.Tools[1].Description != "Wipes a folder." || !strings.Contains(ownerTools.Tools[1].InputSchemaJSON, `"folder"`) {
		t.Fatalf("owner tool metadata: %+v", ownerTools)
	}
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
	receipt := "/v1/machine/approvals/" + approvals.Approvals[0].ID
	var status struct {
		State, Tool string
		Result      json.RawMessage
	}
	e.call("GET", receipt, userToken, nil, 404, nil)
	other := e.ward.token(t, "machine_0190a1b2-0000-7000-8000-0000000000a2", map[string]any{"machine_kind": "agent", "owner_id": user})
	e.call("GET", receipt, other, nil, 404, nil)
	e.call("GET", receipt, agentToken, nil, 200, &status)
	if status.State != "pending" || status.Tool != "demo__wipe" || status.Result != nil {
		t.Fatalf("unexpected pending receipt: %+v", status)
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
	for range 2 {
		e.call("GET", receipt, agentToken, nil, 200, &status)
		if status.State != "done" || !strings.Contains(string(status.Result), "wiped /tmp/x") || *wiped != 1 {
			t.Fatalf("bad receipt %+v, wiped %d", status, *wiped)
		}
	}
	// The agent asking again gets the result, without a second run.
	r = e.callTool("/mcp", agentToken, "demo__wipe", map[string]any{"folder": "/tmp/x"})
	if !strings.Contains(r.text(), "wiped /tmp/x") || *wiped != 1 {
		t.Fatalf("demo__wipe again: %+v, wiped %d", r, *wiped)
	}

	// A console admin cannot attribute their decision to another user.
	if r := e.callTool("/mcp", agentToken, "demo__wipe", map[string]any{"folder": "/denied"}); !strings.Contains(r.text(), "approval") {
		t.Fatalf("expected approval: %+v", r)
	}
	e.call("GET", "/v1/console/app/approvals?state=APPROVAL_STATE_PENDING", adminToken, nil, 200, &approvals)
	if len(approvals.Approvals) != 1 {
		t.Fatalf("admin approvals %+v", approvals)
	}
	var denied struct{ DecidedBy string }
	e.call("POST", "/v1/console/app/approvals/"+approvals.Approvals[0].ID+":decide", adminToken, map[string]any{"approve": false, "decidedBy": "someone-else"}, 200, &denied)
	if denied.DecidedBy != user || *wiped != 1 {
		t.Fatalf("admin denial %+v, wiped %d", denied, *wiped)
	}

	// The generated HTTP transcoder must bind callerId and state. The
	// application console shares the keyset contract but not personal cursors.
	var firstPage, secondPage, emptyPage struct {
		Approvals []struct {
			ID    string
			State string
		}
		NextCursor          string
		PaginationSupported bool
	}
	e.call("GET", "/v1/approvals?all=true&callerId="+agent+"&limit=1", userToken, nil, 200, &firstPage)
	e.call("GET", "/v1/approvals?all=true&callerId="+agent+"&limit=1&cursor="+firstPage.NextCursor, userToken, nil, 200, &secondPage)
	if len(firstPage.Approvals) != 1 || firstPage.NextCursor == "" || !firstPage.PaginationSupported || len(secondPage.Approvals) != 1 || secondPage.NextCursor != "" || !secondPage.PaginationSupported || firstPage.Approvals[0].ID == secondPage.Approvals[0].ID {
		t.Fatalf("HTTP approval pages: %+v %+v", firstPage, secondPage)
	}
	e.call("GET", "/v1/console/app/approvals?callerId=absent", adminToken, nil, 200, &emptyPage)
	if len(emptyPage.Approvals) != 0 || !emptyPage.PaginationSupported {
		t.Fatalf("absent caller: %+v", emptyPage)
	}
	e.call("GET", "/v1/approvals?state=APPROVAL_STATE_DENIED&callerId="+agent, userToken, nil, 200, &approvals)
	if len(approvals.Approvals) != 1 || approvals.Approvals[0].State != "APPROVAL_STATE_DENIED" {
		t.Fatalf("state binding: %+v", approvals)
	}
	e.call("GET", "/v1/console/app/approvals?callerId="+agent+"&cursor="+firstPage.NextCursor, adminToken, nil, 400, nil)
	e.call("GET", "/v1/console/app/approvals?callerId="+agent, userToken, nil, 403, nil)

	var refusal struct {
		State  string
		Result json.RawMessage
	}
	e.call("GET", "/v1/machine/approvals/"+approvals.Approvals[0].ID, agentToken, nil, 200, &refusal)
	if refusal.State != "denied" || refusal.Result != nil {
		t.Fatal("unexpected refusal", refusal)
	}
	// Only the requesting machine may withdraw a pending call. A stale
	// owner or admin view must not be able to execute it afterwards.
	e.call("POST", receipt+":cancel", agentToken, nil, 409, nil)
	if r := e.callTool("/mcp", agentToken, "demo__wipe", map[string]any{"folder": "/cancelled"}); !strings.Contains(r.text(), "approval") {
		t.Fatalf("expected pending call: %+v", r)
	}
	e.call("GET", "/v1/approvals?state=APPROVAL_STATE_PENDING", userToken, nil, 200, &approvals)
	if len(approvals.Approvals) != 1 {
		t.Fatalf("pending before cancellation: %+v", approvals)
	}
	withdrawn := approvals.Approvals[0].ID
	machinePath := "/v1/machine/approvals/" + withdrawn
	for _, unauthorized := range []string{other, userToken} {
		e.call("POST", machinePath+":cancel", unauthorized, nil, 404, nil)
	}
	for range 2 {
		var reply struct{ State, Tool string }
		e.call("POST", machinePath+":cancel", agentToken, nil, 200, &reply)
		if reply.State != "cancelled" || reply.Tool != "demo__wipe" {
			t.Fatalf("cancel response: %+v", reply)
		}
	}
	e.call("GET", machinePath, agentToken, nil, 200, &refusal)
	if refusal.State != "cancelled" || refusal.Result != nil {
		t.Fatal("unexpected cancellation receipt", refusal)
	}
	e.call("GET", "/v1/approvals?state=APPROVAL_STATE_PENDING", userToken, nil, 200, &approvals)
	if len(approvals.Approvals) != 0 {
		t.Fatalf("pending after cancellation: %+v", approvals)
	}
	e.call("POST", "/v1/approvals/"+withdrawn+":decide", userToken, map[string]any{"approve": true}, 400, nil)
	e.call("POST", "/v1/console/app/approvals/"+withdrawn+":decide", adminToken, map[string]any{"approve": true}, 400, nil)
	e.call("GET", "/v1/console/app/approvals?state=APPROVAL_STATE_CANCELLED", adminToken, nil, 200, &approvals)
	if len(approvals.Approvals) != 1 || approvals.Approvals[0].ID != withdrawn || approvals.Approvals[0].State != "APPROVAL_STATE_CANCELLED" || *wiped != 1 {
		t.Fatalf("late decision after cancellation: %+v, wiped %d", approvals, *wiped)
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
	req := request(t, http.MethodPost, e.api+"/v1/approvals/"+slow+":decide", strings.NewReader(`{"approve":true}`))
	req.Header.Set("Authorization", "Bearer "+userToken)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Grpc-Timeout", "1S")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if err := res.Body.Close(); err != nil {
		t.Fatal(err)
	}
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

	// Revocation also removes access to a previously completed receipt.
	e.call("PATCH", "/v1/installs/"+demo.ID, userToken, map[string]any{"agents": map[string]bool{agent: false}, "revision": demo.Revision}, 200, &demo)
	e.call("GET", receipt, agentToken, nil, 404, nil)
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
			Action, ActorKind, ActorID, ResourceID string
		} `json:"events"`
	}
	e.call("GET", "/v1/admin/app/audit", e.admin, nil, 200, &trail)
	cancellations := 0
	for _, event := range trail.Events {
		if event.Action == "approval.cancel" && event.ResourceID == withdrawn {
			if event.ActorKind != "agent" || event.ActorID != agent {
				t.Fatalf("unexpected cancellation actor: %+v", event)
			}
			cancellations++
		}
	}
	if cancellations != 1 {
		t.Fatalf("got %d audit entries for one cancelled call", cancellations)
	}
}
