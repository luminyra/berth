//go:build integration

package e2e

import (
	"encoding/base64"
	"net/http"
	"testing"

	"github.com/luminyra/seal/pass"
)

// gatewaySecret signs the identity headers of the gateway in front, which
// the other services behind it hold as well.
const gatewaySecret = "Z2F0ZXdheS1zZWNyZXQtb2YtdGhlLWUyZS10ZXN0cy4="

// A gateway may say who a user of an app is, but not that they run the
// console: only ward's access token gives its roles.
func TestConsoleTakesNoGatewayIdentity(t *testing.T) {
	e := start(t)
	key, err := base64.StdEncoding.DecodeString(gatewaySecret)
	if err != nil {
		t.Fatal(err)
	}
	gateway, err := pass.NewSigner(pass.SignerConfig{Secret: key})
	if err != nil {
		t.Fatal(err)
	}
	roles := []string{"berth_admin", "berth_operator"}
	get := func(path, token string) int {
		t.Helper()
		req := request(t, http.MethodGet, e.api+path, nil)
		if err := gateway.Write(pass.HeaderCarrier(req.Header), pass.Identity{Issuer: issuer, Subject: user, App: appID, Roles: roles}); err != nil {
			t.Fatal(err)
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		return res.StatusCode
	}
	if got := get("/v1/plugins", ""); got != http.StatusOK {
		t.Errorf("a user whom the gateway knows: %d", got)
	}
	for _, path := range []string{"/v1/console/me", "/v1/console/plugins", "/v1/console/app/plugins", "/v1/console/hosted"} {
		if got := get(path, ""); got != http.StatusUnauthorized {
			t.Errorf("GET %s with the gateway's word alone: %d", path, got)
		}
	}
	// With a token beside the headers, the token's roles count.
	if got := get("/v1/console/plugins", e.ward.token(t, user, nil)); got != http.StatusForbidden {
		t.Errorf("a user without the role: %d", got)
	}
	if got := get("/v1/console/plugins", e.ward.token(t, user, map[string]any{"roles": []string{"berth_operator"}})); got != http.StatusOK {
		t.Errorf("an operator: %d", got)
	}
}
