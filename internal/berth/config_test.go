package berth

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/luminyra/seal"
	"github.com/luminyra/seal/safe"
)

// load reads a configuration from TOML.
func load(t *testing.T, data string) (Config, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "berth.toml")
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	return Load([]string{"-config", path}, func(string) (string, bool) { return "", false }, &out)
}

func valid(t *testing.T) string {
	_, record, err := seal.GenerateAPIKey("berth")
	if err != nil {
		t.Fatal(err)
	}
	return `
[[apps]]
id = "app-1"
plugins = "open"
admin_keys = [{ name = "backend", id = "` + record.ID + `", hash = "` + strings.Repeat("ab", 32) + `" }]
webhook = { enabled = true, url = "https://app.test/hooks", secrets = ["whsec_MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw"] }

[auth]
issuer = "https://ward.test"

[database]
url = "postgres://localhost/berth"

[http]
public_url = "https://berth.test"

[pages]
public_url = "https://pages.berth.test"

[secrets]
keyring = "1:` + safe.GenerateKey() + `"
bridge_key = "` + base64.StdEncoding.EncodeToString(make([]byte, 32)) + `"

[storage]
dir = "/tmp/berth"
`
}

func TestLoad(t *testing.T) {
	cfg, err := load(t, valid(t))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Hosted.Runtime != "off" || cfg.Limits.PerMinute != 120 || cfg.Pages.Addr != ":8081" || len(cfg.Keys()) != 1 {
		t.Fatalf("defaults: %+v", cfg)
	}
	if k := cfg.Keys()[0]; k.Tenant != "app-1" || k.Subject != "backend" {
		t.Fatalf("key %+v", k)
	}
	if eps := appEndpoints(cfg); len(eps) != 1 || eps["app-1"].URL != "https://app.test/hooks" || len(eps["app-1"].Secrets) != 1 {
		t.Fatalf("endpoints %+v", eps)
	}
}

func TestIsleDelivery(t *testing.T) {
	data := valid(t) + `
[hosted]
runtime = "isle"
[hosted.isle]
origin = "https://sandbox.test"
api_key = "fixture"
image = "berth-host:test"
`
	cfg, err := load(t, data)
	if err != nil || cfg.Hosted.Isle.usesTickets() {
		t.Fatalf("restricted delivery without a cell URL: %v", err)
	}
	if _, err := load(t, data+"[internal]\ndisabled = true\n"); err != nil {
		t.Fatalf("restricted cells need no callback listener: %v", err)
	}
	data += "network = \"-\"\n"
	if _, err := load(t, data); err == nil || !strings.Contains(err.Error(), "cell_url") {
		t.Fatalf("ticket delivery without a cell URL: %v", err)
	}
	cfg, err = load(t, data+"cell_url = \"http://berth:9100/cell\"\n")
	if err != nil || !cfg.Hosted.Isle.usesTickets() {
		t.Fatalf("ticket delivery with a cell URL: %v", err)
	}
	if _, err := load(t, data+"cell_url = \"http://berth:9100/cell\"\n[internal]\ndisabled = true\n"); err == nil || !strings.Contains(err.Error(), "internal.disabled") {
		t.Fatalf("ticket delivery without a listener: %v", err)
	}
}

func TestDisabledWebhook(t *testing.T) {
	// A webhook not enabled is not checked, so a half-filled one loads, and
	// nothing is sent to it.
	enabled := `webhook = { enabled = true, url = "https://app.test/hooks", secrets = ["whsec_MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw"] }`
	for _, w := range []string{
		`webhook = { url = "ftp://x", secrets = ["whsec_x"] }`,
		`webhook = { enabled = false, url = "https://app.test/hooks" }`,
		`webhook = {}`,
		``,
	} {
		cfg, err := load(t, strings.Replace(valid(t), enabled, w, 1))
		if err != nil {
			t.Fatalf("%q: %v", w, err)
		}
		if eps := appEndpoints(cfg); len(eps) != 0 {
			t.Errorf("%q: endpoints %+v", w, eps)
		}
	}
	// Enabled, the same settings are checked.
	_, err := load(t, strings.Replace(valid(t), enabled, `webhook = { enabled = true, url = "ftp://x", secrets = ["whsec_x"] }`, 1))
	if err == nil || !strings.Contains(err.Error(), "apps[0].webhook.url") || !strings.Contains(err.Error(), "apps[0].webhook.secrets[0]") {
		t.Errorf("enabled webhook: %v", err)
	}
	_, err = load(t, strings.Replace(valid(t), enabled, `webhook = { enabled = true }`, 1))
	if err == nil || !strings.Contains(err.Error(), "apps[0].webhook.url") || !strings.Contains(err.Error(), "apps[0].webhook.secrets") {
		t.Errorf("empty enabled webhook: %v", err)
	}
}

func TestValidate(t *testing.T) {
	for field, edit := range map[string]func(string) string{
		"pages.public_url": func(s string) string {
			return strings.Replace(s, `public_url = "https://pages.berth.test"`, `public_url = "https://berth.test"`, 1)
		},
		"apps[0].plugins": func(s string) string { return strings.Replace(s, `plugins = "open"`, `plugins = "maybe"`, 1) },
		"secrets.bridge_key": func(s string) string {
			return strings.Replace(s, base64.StdEncoding.EncodeToString(make([]byte, 32)), "AAAA", 1)
		},
		"storage":        func(s string) string { return strings.Replace(s, `dir = "/tmp/berth"`, ``, 1) },
		"hosted.runtime": func(s string) string { return s + "\n[hosted]\nruntime = \"docker\"\n" },
		"hosted.isle":    func(s string) string { return s + "\n[hosted]\nruntime = \"isle\"\n" },
		"apps[0].webhook.secrets[0]": func(s string) string {
			return strings.Replace(s, "whsec_MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw", "whsec_x", 1)
		},
		"apps[0].admin_keys[0].hash": func(s string) string { return strings.Replace(s, strings.Repeat("ab", 32), "zz", 1) },
		"apps[0].return_urls[0]": func(s string) string {
			return strings.Replace(s, `plugins = "open"`, `plugins = "open"`+"\nreturn_urls = [\"https://user@app.test/\"]", 1)
		},
	} {
		t.Run(field, func(t *testing.T) {
			_, err := load(t, edit(valid(t)))
			if err == nil || !strings.Contains(err.Error(), field) {
				t.Fatalf("got %v, want an error of %s", err, field)
			}
		})
	}
}
