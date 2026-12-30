package plugin

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestNames(t *testing.T) {
	for pkg, want := range map[string]string{
		"@magpie-community/tools-calc":  "calc",
		"@magpie-community/page-usage":  "usage",
		"magpie-search-mix":             "search-mix",
		"@guotree/magpie-websearch":     "websearch",
		"@x/9lives":                     "p-9lives",
		"@x/A__B":                       "a-b",
		"@x/" + string(make([]byte, 0)): "",
	} {
		if got := IDFromPackage(pkg); got != want {
			t.Errorf("IDFromPackage(%q) = %q, want %q", pkg, got, want)
		}
	}
	if got := IDFromPackage("@x/abcdefghijklmnopqrstuvwxyz0123456789"); len(got) > 32 || !ValidID(got) {
		t.Errorf("long id %q", got)
	}
	if q := Qualified("calc", "eval"); q != "calc__eval" {
		t.Fatal(q)
	}
	if p, tool, ok := Split("my-plugin__do__it"); !ok || p != "my-plugin" || tool != "do__it" {
		t.Fatal(p, tool, ok)
	}
	for _, bad := range []string{"calc", "Calc__x", "calc__", "__x"} {
		if _, _, ok := Split(bad); ok {
			t.Errorf("Split(%q) ok", bad)
		}
	}
	if !ValidEvent("message.created") || !ValidEvent("message.*") || ValidEvent("Message") || ValidEvent("a..b") {
		t.Error("event types")
	}
	if !ValidVersion("1.2.3-beta.1") || ValidVersion("") || ValidVersion("../x") {
		t.Error("versions")
	}
}

func TestPermissions(t *testing.T) {
	for _, s := range []string{"", "allow", "ask", "deny"} {
		p, err := ParsePermission(s)
		if err != nil || p.String() != s {
			t.Errorf("%q: %v %v", s, p, err)
		}
		b, _ := p.MarshalText()
		var q Permission
		if q.UnmarshalText(b) != nil || q != p {
			t.Errorf("text %q", s)
		}
	}
	if _, err := ParsePermission("maybe"); err == nil {
		t.Error("maybe accepted")
	}
	cases := []struct {
		r    Rules
		want Permission
	}{
		{Rules{}, Ask},
		{Rules{Default: Allow}, Allow},
		{Rules{Version: Deny, Default: Allow}, Deny},
		{Rules{Install: Allow, Version: Ask}, Allow},
		{Rules{App: Ask, Install: Allow}, Ask},
		{Rules{App: Ask, Install: Deny}, Deny},
		{Rules{App: Deny, Install: Allow}, Deny},
		{Rules{App: Allow, Version: Ask}, Allow},
		{Rules{App: Allow, Install: Ask}, Ask},
	}
	for _, c := range cases {
		if got := c.r.Decide(); got != c.want {
			t.Errorf("%+v: %v, want %v", c.r, got, c.want)
		}
	}
}

const calcPackage = `{
  "name": "@magpie-community/tools-calc",
  "version": "0.1.0",
  "description": "Exact arithmetic",
  "type": "module",
  "main": "./index.mjs"
}`

const usagePackage = `{
  "name": "@magpie-community/page-usage",
  "version": "0.1.1",
  "files": ["page", "README.md"],
  "magpie": {
    "page": {"title": "Usage glance", "titles": {"zh": "用量速览"}, "file": "page/index.html", "icon": "page/icon.svg"},
    "permissions": ["usage:summary"],
    "options": {"period": "today"}
  }
}`

func TestParsePackage(t *testing.T) {
	m, err := ParsePackage([]byte(calcPackage), Listing{Name: "Calc"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if m.ID != "calc" || m.Name != "Calc" || m.Summary != "Exact arithmetic" || m.Runtime != Hosted || m.Version != "0.1.0" || m.Dependencies {
		t.Fatalf("%+v", m)
	}
	if err := m.SetTools([]Tool{{Name: "eval"}, {Name: "date", Input: json.RawMessage(`{"type":"object"}`)}}); err != nil {
		t.Fatal(err)
	}
	if m.Tools[0].Name != "date" || string(m.Tools[1].Input) == "" || m.Kind() != "tools" {
		t.Fatalf("%+v", m.Tools)
	}
	if _, ok := m.Tool("eval"); !ok {
		t.Error("eval missing")
	}
	if m.SetTools([]Tool{{Name: "a b"}}) == nil {
		t.Error("bad tool name accepted")
	}

	has := func(name string) bool { return name == "page/index.html" }
	u, err := ParsePackage([]byte(usagePackage), Listing{}, has)
	if err != nil {
		t.Fatal(err)
	}
	if p, ok := u.Page("main"); !ok || p.File != "page/index.html" || p.Dir() != "page" || u.Permissions[0] != "usage:summary" || u.Options["period"] != "today" || u.Kind() != "page" {
		t.Fatalf("%+v", u)
	}
	if _, err := ParsePackage([]byte(usagePackage), Listing{}, func(string) bool { return false }); !errors.Is(err, ErrManifest) {
		t.Fatalf("missing page file: %v", err)
	}

	withBerth := `{"name":"@acme/search","version":"1.0.0","dependencies":{"zod":"^3"},
	  "berth":{"id":"acme-search","tools":{"search":{"permission":"ask","read_only":true}},"default_permission":"allow",
	  "credentials":[{"name":"api_key","label":"API key","env":"ACME_KEY","required":true}],
	  "network":["api.acme.dev"],"events":["message.created"]}}`
	b, err := ParsePackage([]byte(withBerth), Listing{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if b.ID != "acme-search" || !b.Dependencies || b.Credentials[0].Kind != SecretCredential || b.DefaultPermission != Allow {
		t.Fatalf("%+v", b)
	}
	_ = b.SetTools([]Tool{{Name: "search"}})
	if b.Tools[0].Permission != Ask || !b.Tools[0].ReadOnly {
		t.Fatalf("rules not applied: %+v", b.Tools)
	}
	if c, ok := b.Credential("api_key"); !ok || c.Env != "ACME_KEY" {
		t.Fatal("credential")
	}

	for name, raw := range map[string]string{
		"not json":     `{`,
		"no version":   `{"name":"x"}`,
		"bad id":       `{"name":"x","version":"1.0.0","berth":{"id":"Bad"}}`,
		"bad env":      `{"name":"x","version":"1.0.0","berth":{"credentials":[{"name":"k","env":"lower"}]}}`,
		"oauth cred":   `{"name":"x","version":"1.0.0","berth":{"credentials":[{"name":"k","kind":"oauth2"}]}}`,
		"dup cred":     `{"name":"x","version":"1.0.0","berth":{"credentials":[{"name":"k"},{"name":"k"}]}}`,
		"page url":     `{"name":"x","version":"1.0.0","berth":{"pages":[{"id":"a","title":"A","url":"https://x"}]}}`,
		"page escape":  `{"name":"x","version":"1.0.0","berth":{"pages":[{"id":"a","title":"A","file":"../a.html"}]}}`,
		"page notitle": `{"name":"x","version":"1.0.0","berth":{"pages":[{"id":"a","file":"a.html"}]}}`,
		"network":      `{"name":"x","version":"1.0.0","berth":{"network":["http://x"]}}`,
		"event":        `{"name":"x","version":"1.0.0","berth":{"events":["Bad"]}}`,
		"tool rule":    `{"name":"x","version":"1.0.0","berth":{"tools":{"a b":{}}}}`,
		"permission":   `{"name":"x","version":"1.0.0","magpie":{"permissions":["a b"]}}`,
	} {
		if _, err := ParsePackage([]byte(raw), Listing{}, nil); !errors.Is(err, ErrManifest) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestHostedEventKind(t *testing.T) {
	m := Manifest{Runtime: Hosted, Events: []string{"message.*"}}
	if got := m.Kind(); got != "events" {
		t.Errorf("event-only plugin: %q", got)
	}
	m.Tools = []Tool{{Name: "list"}}
	if got := m.Kind(); got != "tools" {
		t.Errorf("tool plugin with a subscription: %q", got)
	}
}

func TestParseRemote(t *testing.T) {
	hookSecret := "whsec_" + strings.Repeat("A", 32)
	raw := `{"id":"weather","name":"Weather","version":"1.0.0","url":"https://mcp.example.com/mcp",
	  "auth":{"type":"header","header":"X-Api-Key","credential":"key"},
	  "credentials":[{"name":"key","label":"Key","required":true}],
	  "tools":[{"name":"forecast","description":"d","inputSchema":{"type":"object"},"permission":"ask"}],
	  "pages":[{"id":"main","title":"Weather","url":"https://weather.example.com/page"}],
	  "hooks":{"url":"https://weather.example.com/hooks","secret":"` + hookSecret + `","events":["message.created"]}}`
	m, secret, err := ParseRemote([]byte(raw), Listing{}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if secret != hookSecret || m.Hooks.URL == "" || m.Events[0] != "message.created" || m.Tools[0].Permission != Ask || m.NeedsSignIn() || m.Kind() != "tools,page" {
		t.Fatalf("%+v", m)
	}
	out, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if containsSecret(out) {
		t.Fatal("the manifest keeps the secret")
	}
	explicit, _, err := ParseRemote([]byte(raw), Listing{ID: "listed"}, "override", "2.0.0")
	if err != nil || explicit.ID != "override" || explicit.Version != "2.0.0" {
		t.Fatalf("explicit id and version: %+v, %v", explicit, err)
	}
	o, _, err := ParseRemote([]byte(`{"id":"gh","version":"1","url":"http://127.0.0.1:1/mcp","auth":{"type":"oauth2"}}`), Listing{Name: "GitHub"}, "", "")
	if err != nil || !o.NeedsSignIn() || o.Name != "GitHub" || o.Server.Auth.OAuth == nil {
		t.Fatalf("%+v %v", o, err)
	}
	for name, raw := range map[string]string{
		"unknown":      `{"id":"a","version":"1","url":"https://x/mcp","nope":1}`,
		"trailing":     `{"id":"a","version":"1","url":"https://x/mcp"} {}`,
		"no url":       `{"id":"a","version":"1"}`,
		"ftp":          `{"id":"a","version":"1","url":"ftp://x"}`,
		"auth type":    `{"id":"a","version":"1","url":"https://x","auth":{"type":"magic"}}`,
		"bearer cred":  `{"id":"a","version":"1","url":"https://x","auth":{"type":"bearer","credential":"k"}}`,
		"header":       `{"id":"a","version":"1","url":"https://x","auth":{"type":"header","credential":"k","header":"Host"},"credentials":[{"name":"k"}]}`,
		"issuer":       `{"id":"a","version":"1","url":"https://x","auth":{"type":"oauth2","oauth":{"issuer":"x"}}}`,
		"hooks url":    `{"id":"a","version":"1","url":"https://x","hooks":{"url":"x","events":["a"]}}`,
		"hooks events": `{"id":"a","version":"1","url":"https://x","hooks":{"url":"https://x"}}`,
		"tool dup":     `{"id":"a","version":"1","url":"https://x","tools":[{"name":"t"},{"name":"t"}]}`,
		"page http":    `{"id":"a","version":"1","url":"https://x","pages":[{"id":"p","title":"P","url":"http://x"}]}`,
		"page both":    `{"id":"a","version":"1","url":"https://x","pages":[{"id":"p","title":"P","url":"https://x","file":"a.html"}]}`,
		"page none":    `{"id":"a","version":"1","url":"https://x","pages":[{"id":"p","title":"P"}]}`,
	} {
		if _, _, err := ParseRemote([]byte(raw), Listing{}, "", ""); !errors.Is(err, ErrManifest) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func containsSecret(b []byte) bool {
	for i := 0; i+6 <= len(b); i++ {
		if string(b[i:i+6]) == "whsec_" {
			return true
		}
	}
	return false
}

func TestInstall(t *testing.T) {
	now := time.Now()
	in := NewInstall("i1", "app", UserScope, "u1", "calc", "0.1.0", nil, true, "u1", now)
	if events := in.PullEvents(); len(events) != 1 || events[0].EventName() != "install.created" {
		t.Fatalf("%v", events)
	}
	if !in.Serves("") || !in.Serves("machine_a") || in.Tenant() != "app/user/u1" {
		t.Fatal("serves")
	}
	off, on, v := false, true, "0.2.0"
	in.Apply(Change{AgentsDefault: &off, Agents: map[string]bool{"machine_a": true}, Permissions: map[string]Permission{"eval": Deny}, Version: &v, Options: map[string]any{"x": 1}}, "u1", now)
	if in.Serves("machine_b") || !in.Serves("machine_a") || in.Permissions["eval"] != Deny || in.Version != "0.2.0" || in.Options["x"] != 1 {
		t.Fatalf("%+v", in)
	}
	in.Apply(Change{Permissions: map[string]Permission{"eval": Unset}, ClearAgents: []string{"machine_a"}, Enabled: &off}, "u1", now)
	if in.Serves("machine_a") || in.Serves("") || len(in.Permissions) != 0 {
		t.Fatal("cleared")
	}
	in.Apply(Change{Enabled: &on}, "u1", now)
	if (Change{}).Empty() != true || (Change{Enabled: &on}).Empty() {
		t.Error("empty")
	}
	in.Remove("u1", now)
	if events := in.PullEvents(); len(events) != 4 || events[3].EventName() != "install.removed" {
		t.Fatalf("%d events", len(events))
	}
}

func TestApproval(t *testing.T) {
	now := time.Now()
	a := NewApproval("a1", Approval{App: "app", Tool: "eval", Owner: "u1", Caller: "machine_a"}, json.RawMessage(`{}`), now, time.Hour)
	if a.State != ApprovalPending || !a.Live(now, time.Minute) || a.Live(now.Add(2*time.Hour), time.Minute) {
		t.Fatal("pending")
	}
	if err := a.Begin(true, "u1", "", now); err != nil || a.State != ApprovalRunning {
		t.Fatal(err)
	}
	if err := a.Begin(true, "u1", "", now); !errors.Is(err, ErrDecided) {
		t.Fatal("decided twice")
	}
	a.Finish(json.RawMessage(`{"content":[]}`), false, now)
	if a.State != ApprovalDone || !a.Live(now, time.Minute) || a.Live(now.Add(time.Hour), time.Minute) {
		t.Fatal("done")
	}
	a.Finish(nil, true, now)
	if a.State != ApprovalFailed {
		t.Fatal("failed")
	}
	d := NewApproval("a2", Approval{}, nil, now, time.Hour)
	if err := d.Begin(false, "u1", "no", now); err != nil || d.State != ApprovalDenied || d.Reason != "no" {
		t.Fatal("deny")
	}
	e := NewApproval("a3", Approval{}, nil, now, time.Minute)
	if err := e.Begin(true, "u1", "", now.Add(time.Hour)); !errors.Is(err, ErrDecided) || e.State != ApprovalExpired || e.Live(now, time.Hour) {
		t.Fatal("expired")
	}
	if n := len(e.PullEvents()); n != 2 {
		t.Fatalf("%d events", n)
	}
}

func TestCatalog(t *testing.T) {
	v := Version{Review: Approved}
	if !v.Installable() {
		t.Fatal("approved")
	}
	ok := Source{URL: "https://example.com/registry.json", NPMURL: "https://registry.npmjs.org", DistURL: "https://x/index.json"}
	if ok.Validate() != nil {
		t.Fatal("valid source")
	}
	for _, s := range []Source{{}, {URL: "ftp://x"}, {URL: "https://x", NPMURL: "x"}, {URL: "https://x", DistURL: "https://u:p@x"}} {
		if !errors.Is(s.Validate(), ErrInvalid) {
			t.Errorf("%+v accepted", s)
		}
	}
	if !errors.Is(Invalid("f", "m"), ErrInvalid) || SafePath("/x") || !SafePath("a/b.html") {
		t.Fatal("helpers")
	}
}

func TestMisleading(t *testing.T) {
	for args, want := range map[string]string{
		`{"to":"a@example.com"}`:                    "",
		"{\"text\":\"שלום\u200f, 👩\u200d💻\u200e\"}": "",
		"{\"file\":\"a\u202egnp.exe\"}":             "U+202E",
		"{\"a\u2066b\":1}":                          "U+2066",
		"{\"text\":\"a\u2028b\"}":                   "U+2028",
		"{\"text\":\"hi\U000e0041\"}":               "U+E0041",
	} {
		if got := Misleading([]byte(args)); got != want {
			t.Errorf("Misleading(%+q) = %q, want %q", args, got, want)
		}
	}
}
