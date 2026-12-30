//go:build integration

package e2e

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/luminyra/berth/internal/domain/plugin"
	"github.com/luminyra/berth/internal/testkit"
)

// An operator adds a magpie registry as a source: berth resolves the
// packages it lists on npm, checks each tarball's sha512 integrity,
// and holds the versions of an untrusted source for review.
func TestMarketSync(t *testing.T) {
	e := startHosted(t)
	userToken := e.ward.token(t, user, map[string]any{"sid": "s1"})
	tgz := testkit.Calc(t)
	var reg *httptest.Server
	reg = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/registry.json":
			_ = json.NewEncoder(w).Encode(map[string]any{"version": 1, "plugins": []map[string]any{
				{"package": "@magpie-community/tools-calc", "name": "Calc", "kind": "tools", "summary": "Exact arithmetic"},
				// Its npm tarball is not what npm's integrity says.
				{"package": "@magpie-community/tools-forged", "name": "Forged", "kind": "tools"},
				{"package": "@magpie-community/provider-x", "name": "X", "providers": []string{"x"}},
				{"package": "@magpie-community/theme-x", "name": "Theme", "kind": "theme"},
			}})
		case strings.HasPrefix(r.URL.EscapedPath(), "/npm/"):
			name := strings.TrimPrefix(r.URL.Path, "/npm/")
			integrity := plugin.Integrity(tgz)
			if strings.HasSuffix(name, "forged") {
				integrity = "sha512-" + base64.StdEncoding.EncodeToString(make([]byte, 64))
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"dist-tags": map[string]string{"latest": "0.1.0"},
				"versions": map[string]any{"0.1.0": map[string]any{"dist": map[string]string{
					"tarball": reg.URL + "/tarballs/" + strings.ReplaceAll(name, "/", "-") + "-0.1.0.tgz", "integrity": integrity,
				}}},
			})
		case strings.HasPrefix(r.URL.Path, "/tarballs/"):
			_, _ = w.Write(tgz)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(reg.Close)

	var src struct {
		ID string `json:"id"`
	}
	e.call("POST", "/v1/admin/sources", e.operator, map[string]any{"url": reg.URL + "/registry.json", "npmUrl": reg.URL + "/npm"}, 200, &src)
	var synced struct {
		Added   []string `json:"added"`
		Skipped []string `json:"skipped"`
	}
	e.call("POST", "/v1/admin/sources/"+src.ID+":sync", e.operator, map[string]any{}, 200, &synced)
	if strings.Join(synced.Added, ",") != "calc@0.1.0" || len(synced.Skipped) != 3 {
		t.Fatalf("sync: %+v", synced)
	}
	if !strings.Contains(strings.Join(synced.Skipped, "\n"), "tools-forged: BERTH_INTEGRITY") {
		t.Fatalf("the forged tarball was not refused for its integrity: %v", synced.Skipped)
	}
	// A second sync adds nothing.
	e.call("POST", "/v1/admin/sources/"+src.ID+":sync", e.operator, map[string]any{}, 200, &synced)
	if len(synced.Added) != 0 {
		t.Fatalf("second sync: %+v", synced)
	}

	// Pending review, users see nothing; approved, they see calc.
	var catalog struct {
		Plugins []struct {
			ID string `json:"id"`
		} `json:"plugins"`
	}
	e.call("GET", "/v1/plugins", userToken, nil, 200, &catalog)
	if len(catalog.Plugins) != 0 {
		t.Fatalf("unreviewed catalog: %+v", catalog)
	}
	e.call("POST", "/v1/admin/plugins/calc/versions/0.1.0:review", e.operator, map[string]any{"review": "REVIEW_APPROVED"}, 200, nil)
	e.call("GET", "/v1/plugins", userToken, nil, 200, &catalog)
	if len(catalog.Plugins) != 1 || catalog.Plugins[0].ID != "calc" {
		t.Fatalf("catalog: %+v", catalog)
	}

	// The app forbids it: users no longer see it, and cannot install it.
	e.call("PUT", "/v1/admin/app/plugins/calc", e.admin, map[string]any{"allowed": false}, 200, nil)
	e.call("GET", "/v1/plugins", userToken, nil, 200, &catalog)
	if len(catalog.Plugins) != 0 {
		t.Fatalf("forbidden catalog: %+v", catalog)
	}
	e.call("POST", "/v1/installs", userToken, map[string]any{"pluginId": "calc", "scope": "SCOPE_USER"}, 403, nil)
}
