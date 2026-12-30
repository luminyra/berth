package console_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"testing"

	pluginv1 "github.com/luminyra/berth/api/gen/go/berth/plugin/v1"
	"github.com/luminyra/berth/sdk/go/console"
)

const token = "ward.user.session"

// Each exchange checks each wire contract exactly once, including query
// escaping and the absence of a body on read-only calls.
type exchange struct {
	body, response string
	status         int
}

func fixture(t *testing.T, routes map[string]exchange) *console.Client {
	t.Helper()
	var mu sync.Mutex
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.Method + " " + r.RequestURI
		mu.Lock()
		want, ok := routes[key]
		delete(routes, key)
		mu.Unlock()
		if !ok {
			t.Errorf("unexpected call: %s", key)
			w.WriteHeader(404)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+token {
			t.Errorf("%s missing user authorization", key)
		}
		data, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		if want.body == "" {
			if len(data) > 0 || r.Header.Get("Content-Type") != "" {
				t.Errorf("%s unexpected body %q", key, data)
			}
		} else {
			var got, expected any
			if r.Header.Get("Content-Type") != "application/json" || json.Unmarshal(data, &got) != nil ||
				json.Unmarshal([]byte(want.body), &expected) != nil || !reflect.DeepEqual(got, expected) {
				t.Errorf("%s body = %s, want %s", key, data, want.body)
			}
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(want.status)
		_, _ = io.WriteString(w, want.response)
	}))
	t.Cleanup(func() {
		s.Close()
		for key := range routes {
			t.Errorf("missing call: %s", key)
		}
	})
	c, err := console.New(s.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestSessionAndRunner(t *testing.T) {
	c := fixture(t, map[string]exchange{
		"GET /v1/console/me":                       {"", `{"appId":"shop","userId":"u","organizationId":"o","organizationRoles":["ops"],"admin":false,"operator":true,"canEnroll":true}`, 200},
		"GET /v1/console/enrollments?app_id=a%2Bb": {"", `{"app_id":"a+b","enabled":false,"can_enroll":true}`, 200},
		"POST /v1/console/enrollments":             {`{"app_id":"a+b"}`, `{"app_id":"a+b","enabled":true,"can_enroll":false}`, 201},
		"GET /v1/console/hosted":                   {"", `{"mode":"isle","idle_seconds":60,"local_cells":3,"active_calls":4,"shared":{"busy_cells":5,"jobs":1,"healthy":true}}`, 200},
		"POST /v1/console/hosted:reap":             {`{}`, `{"local_cells":1,"shared_cells":2}`, 200},
	})
	ctx := t.Context()
	me, err := c.Me(ctx, token)
	if err != nil || me.UserID != "u" || me.AppID != "shop" || me.OrganizationID != "o" || me.OrganizationRoles[0] != "ops" ||
		me.Admin || !me.Operator || !me.CanEnroll {
		t.Fatalf("Me: %+v, %v", me, err)
	}
	before, err := c.GetEnrollment(ctx, token, "a+b")
	if err != nil || before.AppID != "a+b" || before.Enabled || !before.CanEnroll {
		t.Fatalf("GetEnrollment: %+v, %v", before, err)
	}
	after, err := c.Enroll(ctx, token, "a+b")
	if err != nil || after.AppID != "a+b" || !after.Enabled || after.CanEnroll {
		t.Fatalf("Enroll: %+v, %v", after, err)
	}
	s, err := c.Hosted(ctx, token)
	if err != nil || s.IdleSeconds != 60 || s.ActiveCalls != 4 || s.Shared == nil || !s.Shared.Healthy || s.Shared.BusyCells != 5 {
		t.Fatalf("Hosted: %+v, %v", s, err)
	}
	n, err := c.ReapHosted(ctx, token)
	if err != nil || n.LocalCells != 1 || n.SharedCells != 2 {
		t.Fatalf("ReapHosted: %+v, %v", n, err)
	}
}

func TestMarket(t *testing.T) {
	c := fixture(t, map[string]exchange{
		"POST /v1/console/sources":                              {`{"url":"https://registry.example","trusted":true}`, `{"id":"src"}`, 200},
		"GET /v1/console/sources":                               {"", `{"sources":[{"id":"src","syncTime":"2026-09-19T00:00:00Z"}]}`, 200},
		"POST /v1/console/sources/src:sync":                     {`{}`, `{"added":["clocks@1"]}`, 200},
		"DELETE /v1/console/sources/src":                        {"", "", 204},
		"POST /v1/console/plugins:import":                       {`{"tarball":"AQIDBA==","approve":true}`, `{"pluginId":"clocks"}`, 200},
		"POST /v1/console/plugins:addRemote":                    {`{"pluginId":"remote","manifestJson":"{}"}`, `{"pluginId":"remote"}`, 200},
		"GET /v1/console/plugins":                               {"", `{"plugins":[{"id":"clocks","extra":1}]}`, 200},
		"GET /v1/console/plugins/clocks/versions":               {"", `{"versions":[{"version":"1+rc1"}]}`, 200},
		"POST /v1/console/plugins/clocks/versions/1+rc1:review": {`{"pluginId":"clocks","version":"1+rc1","review":"REVIEW_APPROVED","note":"ok"}`, `{"review":"REVIEW_APPROVED"}`, 200},
	})
	ctx := t.Context()
	source, err := c.AddSource(ctx, token, &pluginv1.AddSourceRequest{Url: "https://registry.example", Trusted: true})
	if err != nil || source.GetId() != "src" {
		t.Fatalf("AddSource: %v, %v", source, err)
	}
	sources, err := c.ListSources(ctx, token)
	if err != nil || len(sources.Sources) != 1 || sources.Sources[0].SyncTime.AsTime().Year() != 2026 {
		t.Fatalf("ListSources: %v, %v", sources, err)
	}
	sync, err := c.SyncSource(ctx, token, source.Id)
	if err != nil || len(sync.Added) != 1 || sync.Added[0] != "clocks@1" {
		t.Fatalf("SyncSource: %v, %v", sync, err)
	}
	if err := c.RemoveSource(ctx, token, source.Id); err != nil {
		t.Fatal(err)
	}
	v, err := c.ImportPackage(ctx, token, &pluginv1.ImportPackageRequest{Tarball: []byte{1, 2, 3, 4}, Approve: true})
	if err != nil || v.GetPluginId() != "clocks" {
		t.Fatalf("ImportPackage: %v, %v", v, err)
	}
	remote, err := c.AddRemotePlugin(ctx, token, &pluginv1.AddRemotePluginRequest{PluginId: "remote", ManifestJson: "{}"})
	if err != nil || remote.GetPluginId() != "remote" {
		t.Fatalf("AddRemotePlugin: %v, %v", remote, err)
	}
	catalog, err := c.ListCatalog(ctx, token)
	if err != nil || len(catalog.Plugins) != 1 || catalog.Plugins[0].Id != "clocks" {
		t.Fatalf("ListCatalog: %v, %v", catalog, err)
	}
	versions, err := c.ListVersions(ctx, token, "clocks")
	if err != nil || len(versions.Versions) != 1 || versions.Versions[0].Version != "1+rc1" {
		t.Fatalf("ListVersions: %v, %v", versions, err)
	}
	updated, err := c.ReviewVersion(ctx, token, &pluginv1.ReviewVersionRequest{
		PluginId: "clocks", Version: "1+rc1", Review: pluginv1.Review_REVIEW_APPROVED, Note: "ok",
	})
	if err != nil || updated.GetReview() != pluginv1.Review_REVIEW_APPROVED {
		t.Fatalf("ReviewVersion: %v, %v", updated, err)
	}
}

func TestApp(t *testing.T) {
	c := fixture(t, map[string]exchange{
		"PUT /v1/console/app/plugins/clocks": {`{"pluginId":"clocks","allowed":true,"toolPermissions":{"set":"PERMISSION_ASK"}}`, `{"allowed":true}`, 200},
		"GET /v1/console/app/plugins":        {"", `{"plugins":[{"pluginId":"clocks"}]}`, 200},
		"GET /v1/console/app/approvals":      {"", `{"paginationSupported":true}`, 200},
		"GET /v1/console/app/approvals?callerId=ag%26x&cursor=c%2B%2F%3D&limit=7&state=APPROVAL_STATE_PENDING": {"", `{"approvals":[{"id":"ap"}],"nextCursor":"next"}`, 200},
		"POST /v1/console/app/approvals/ap:decide":                                                             {`{"approve":true,"reason":"verified"}`, `{"decidedBy":"u","state":"APPROVAL_STATE_DONE"}`, 200},
		"GET /v1/console/app/audit?actorId=a&cursor=c&installId=i&limit=9":                                     {"", `{"events":[{"id":"e"}],"nextCursor":"d"}`, 200},
	})
	ctx := t.Context()
	policy, err := c.SetAppPlugin(ctx, token, &pluginv1.SetAppPluginRequest{
		PluginId: "clocks", Allowed: true, ToolPermissions: map[string]pluginv1.Permission{"set": pluginv1.Permission_PERMISSION_ASK},
	})
	if err != nil || !policy.GetAllowed() {
		t.Fatalf("SetAppPlugin: %v, %v", policy, err)
	}
	policies, err := c.ListAppPlugins(ctx, token)
	if err != nil || len(policies.Plugins) != 1 || policies.Plugins[0].PluginId != "clocks" {
		t.Fatalf("ListAppPlugins: %v, %v", policies, err)
	}
	first, err := c.ListAppApprovals(ctx, token, nil)
	if err != nil || !first.GetPaginationSupported() {
		t.Fatalf("ListAppApprovals: %v, %v", first, err)
	}
	page, err := c.ListAppApprovals(ctx, token, &pluginv1.ListAppApprovalsRequest{
		CallerId: "ag&x", Cursor: "c+/=", Limit: 7, State: pluginv1.ApprovalState_APPROVAL_STATE_PENDING,
	})
	if err != nil || page.NextCursor != "next" || len(page.Approvals) != 1 {
		t.Fatalf("ListAppApprovals: %v, %v", page, err)
	}
	ap, err := c.DecideAppApproval(ctx, token, page.Approvals[0].Id, true, "verified")
	if err != nil || ap.DecidedBy != "u" || ap.State != pluginv1.ApprovalState_APPROVAL_STATE_DONE {
		t.Fatalf("DecideAppApproval: %v, %v", ap, err)
	}
	audit, err := c.ListAudit(ctx, token, &pluginv1.ListAuditRequest{ActorId: "a", Cursor: "c", InstallId: "i", Limit: 9})
	if err != nil || audit.NextCursor != "d" || len(audit.Events) != 1 || audit.Events[0].Id != "e" {
		t.Fatalf("ListAudit: %v, %v", audit, err)
	}
}
