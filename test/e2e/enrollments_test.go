//go:build integration

package e2e

import (
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	pluginv1 "github.com/luminyra/berth/api/gen/go/berth/plugin/v1"
	"github.com/luminyra/seal"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

func TestDelegatedEnrollmentAcrossReplicas(t *testing.T) {
	const path = "/v1/console/enrollments"
	const target = "workload"
	key, record, err := seal.GenerateAPIKey("berth")
	if err != nil {
		t.Fatal(err)
	}
	e := startConfigured(t, false, "enrollment_role=\"enroll\"\nenrollment_targets=[\"workload\",\"existing\"]", fmt.Sprintf("[[apps]]\nid=\"workload\"\nrequires_enrollment=true\nadmin_keys=[{name=\"client\",id=%q,hash=\"%x\"}]\n[[apps]]\nid=\"existing\"\n", record.ID, record.Hash))
	// A second replica reads the same PostgreSQL schema with the same policy.
	config := e.config
	for _, addr := range []string{strings.TrimPrefix(e.api, "http://"), strings.TrimPrefix(e.pages, "http://")} {
		config = strings.Replace(config, "addr = \""+addr+"\"", "addr = \"127.0.0.1:0\"", 1)
	}
	replica := runConfigured(t, &env{t: t, ward: e.ward, log: &logBuffer{}, config: config})
	sign := func(app, subject string, claims map[string]any) string {
		t.Helper()
		tok, err := e.ward.signer.Sign(t.Context(), seal.Token{Subject: subject, Audience: []string{app}, TTL: time.Hour, Extra: claims})
		if err != nil {
			t.Fatal(err)
		}
		return tok
	}
	controller := sign(appID, user, map[string]any{"sid": "s", "roles": []string{"enroll"}})
	client := sign(target, user, map[string]any{"sid": "s"})
	unrelated := sign("existing", user, map[string]any{"sid": "s", "roles": []string{"enroll"}})
	body := map[string]string{"app_id": target}
	var capability struct{ CanEnroll bool }
	e.call("GET", "/v1/console/me", controller, nil, 200, &capability)
	if !capability.CanEnroll {
		t.Fatal("missing delegation")
	}
	for _, token := range []string{e.admin, e.operator, ""} {
		e.call("POST", path, token, body, 401, nil)
	}
	for _, token := range []string{sign(appID, user, map[string]any{"sid": "s", "roles": []string{"berth_admin", "berth_operator"}}), sign(appID, agent, map[string]any{"machine_kind": "agent", "owner_id": user, "roles": []string{"enroll"}}), sign(appID, user, map[string]any{"sid": "s", "org_roles": []string{"enroll"}}), unrelated} {
		e.call("GET", path+"?app_id=workload", token, nil, 403, nil)
		e.call("POST", path, token, body, 403, nil)
	}
	e.call("GET", path+"?app_id=unknown", controller, nil, 403, nil)
	e.call("POST", path, controller, map[string]string{"app_id": "unknown"}, 403, nil)
	e.call("POST", path, controller, map[string]string{"app_id": "existing"}, 409, nil)
	e.call("POST", path, controller, map[string]string{"app_id": target, "operator_role": "x"}, 400, nil)
	type view struct {
		App     string `json:"app_id"`
		Enabled bool   `json:"enabled"`
		Can     bool   `json:"can_enroll"`
	}
	var state view
	e.call("GET", path+"?app_id=existing", controller, nil, 200, &state)
	if !state.Enabled || state.Can {
		t.Fatal(state)
	}
	e.call("GET", path+"?app_id=workload", controller, nil, 200, &state)
	if state.Enabled || !state.Can || state.App != target {
		t.Fatal(state)
	}
	replica.call("GET", "/v1/console/me", client, nil, 403, nil)
	replica.call("GET", "/v1/installs", client, nil, 403, nil)
	replica.call("GET", "/v1/admin/app/plugins", key, nil, 403, nil)
	replica.call("POST", "/mcp", client, nil, 403, nil)
	conn, err := grpc.NewClient(replica.grpcAddr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := conn.Close(); err != nil {
			t.Error(err)
		}
	})
	rpc := pluginv1.NewPluginServiceClient(conn)
	ctx := metadata.AppendToOutgoingContext(t.Context(), "authorization", "Bearer "+client)
	if _, err := rpc.ListPlugins(ctx, &pluginv1.ListPluginsRequest{}); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("before enrollment: %v", err)
	}
	// Race two actual HTTP requests. The original actor record cannot be overwritten.
	var wg sync.WaitGroup
	statuses := make(chan int, 2)
	for _, base := range []string{e.api, replica.api} {
		wg.Go(func() {
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, base+path, strings.NewReader("{\"app_id\":\"workload\"}"))
			if err != nil {
				t.Error(err)
				return
			}
			req.Header.Set("Authorization", "Bearer "+controller)
			req.Header.Set("Content-Type", "application/json")
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Error(err)
				return
			}
			defer func() {
				if err := res.Body.Close(); err != nil {
					t.Error(err)
				}
			}()
			statuses <- res.StatusCode
		})
	}
	wg.Wait()
	close(statuses)
	seen := map[int]int{}
	for code := range statuses {
		seen[code]++
	}
	if seen[201] != 1 || seen[409] != 1 {
		t.Fatal(seen)
	}
	replica.call("GET", path+"?app_id=workload", controller, nil, 200, &state)
	if !state.Enabled || state.Can {
		t.Fatal(state)
	}
	if _, err := rpc.ListPlugins(ctx, &pluginv1.ListPluginsRequest{}); err != nil {
		t.Fatal(err)
	}
	replica.call("GET", "/v1/installs", client, nil, 200, nil)
	replica.call("GET", "/v1/admin/app/plugins", key, nil, 200, nil)
	replica.call("GET", "/v1/console/me", client, nil, 200, nil)
	_ = replica.tools("/mcp", client)
	fresh := runConfigured(t, &env{t: t, ward: e.ward, log: &logBuffer{}, config: config})
	fresh.call("GET", path+"?app_id=workload", controller, nil, 200, &state)
	if !state.Enabled || state.Can {
		t.Fatal("new instance did not restore enrollment", state)
	}
	fresh.call("GET", "/v1/installs", client, nil, 200, nil)

	replica.call("POST", path, client, body, 403, nil)
	replica.call("GET", "/v1/console/plugins", client, nil, 403, nil)
}
