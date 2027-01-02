//go:build integration

package e2e

import (
	"archive/zip"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/luminyra/seal"
)

func contentZip(t *testing.T, files map[string]string) string {
	t.Helper()
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	for name, data := range files {
		f, err := w.Create("minutes/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write([]byte(data)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(b.Bytes())
}

// A user submits a content plugin, an app's admin reviews it in the console,
// another user installs it, and their agent reads it, until it is suspended.
func TestContentPluginFromSubmissionToMachine(t *testing.T) {
	e := startConfigured(t, false, "", "[[apps]]\nid = \"app-2\"\nplugins = \"open\"\nconsole_admin_role = \"berth_admin\"\n")
	const reader = "0190a1b2-0000-7000-8000-000000000002"
	author := e.ward.token(t, user, map[string]any{"sid": "s1"})
	customer := e.ward.token(t, reader, map[string]any{"sid": "s2"})
	machine := e.ward.token(t, agent, map[string]any{"machine_kind": "agent", "owner_id": reader})
	stranger := e.ward.token(t, agent, map[string]any{"machine_kind": "agent", "owner_id": user})
	admin := e.ward.token(t, user, map[string]any{"sid": "s3", "roles": []string{"berth_admin"}})
	operator := e.ward.token(t, user, map[string]any{"sid": "s4", "roles": []string{"berth_operator"}})
	elsewhere, err := e.ward.signer.Sign(t.Context(), seal.Token{Subject: user, Audience: []string{"app-2"}, TTL: time.Hour, Extra: map[string]any{"sid": "s5", "roles": []string{"berth_admin"}}})
	if err != nil {
		t.Fatal(err)
	}

	// Closed until the app's admin opens it.
	var status struct {
		Publisher       *struct{ ID, Name string }
		SubmissionsOpen bool
		Limits          struct{ MaxPackageBytes, MaxPendingPerPublisher int }
	}
	e.call("GET", "/v1/publisher", author, nil, 200, &status)
	if status.Publisher != nil || status.SubmissionsOpen || status.Limits.MaxPackageBytes != 4<<20 || status.Limits.MaxPendingPerPublisher != 5 {
		t.Fatalf("status %+v", status)
	}
	e.call("PUT", "/v1/publisher", author, map[string]any{"name": "Ann"}, 403, nil)
	settings := map[string]any{"submissionsOpen": true, "reservedWords": []string{"AHA"}, "scriptModules": []string{"numpy"}}
	e.call("PUT", "/v1/console/app/market", author, settings, 403, nil)
	e.call("PUT", "/v1/console/app/market", operator, settings, 403, nil)
	var saved struct {
		MaxPluginsPerPublisher int
		Revision               string
	}
	e.call("PUT", "/v1/console/app/market", admin, settings, 200, &saved)
	e.call("PUT", "/v1/console/app/market", admin, settings, 409, nil) // as read before that
	if saved.MaxPluginsPerPublisher != 20 || saved.Revision != "1" {
		t.Fatalf("settings %+v", saved)
	}

	// Publishing is for users alone, and no request makes one official.
	for _, token := range []string{machine, e.admin, e.operator} {
		e.call("GET", "/v1/publisher", token, nil, 403, nil)
		e.call("PUT", "/v1/publisher", token, map[string]any{"name": "Robot"}, 403, nil)
	}
	e.call("PUT", "/v1/publisher", author, map[string]any{"name": "Aha team"}, 400, nil)
	var publisher struct {
		ID                 string
		Official, Verified bool
	}
	e.call("PUT", "/v1/publisher", author, map[string]any{"name": "Ann", "official": true, "verified": true}, 200, &publisher)
	if publisher.ID == "" || publisher.Official || publisher.Verified {
		t.Fatalf("publisher %+v", publisher)
	}

	type finding struct{ Code, Path, Detail string }
	type version struct {
		PluginID, Version, Review, ReviewNote, Digest, ReleaseNote, ManifestJSON string
		HasScripts                                                               bool
		Files                                                                    []struct {
			Path   string
			Size   int
			Sha256 string
		}
		Publisher              struct{ Name string }
		SubmitTime, ReviewTime string
	}
	type submitted struct {
		Version  *version
		Findings []finding
	}
	skill := "---\nname: minutes\ndescription: Writes minutes.\n---\nRead references/terms.md.\n"
	bad := map[string]any{"name": "AHA minutes", "summary": "Writes minutes", "version": "1.0.0", "archive": contentZip(t, map[string]string{"SKILL.md": skill, "scripts/a.py": "import numpy, requests\n"})}
	var checked struct {
		Findings []finding
		Files    []struct{ Path string }
	}
	e.call("POST", "/v1/publisher/submissions:check", author, bad, 200, &checked)
	var found []string
	for _, f := range checked.Findings {
		found = append(found, f.Code)
	}
	if strings.Join(found, " ") != "module scripts_need_verified name_reserved" || len(checked.Files) != 2 {
		t.Fatalf("checked %+v", checked)
	}
	var res submitted
	e.call("POST", "/v1/publisher/submissions", author, bad, 200, &res)
	if res.Version != nil || len(res.Findings) != 3 {
		t.Fatalf("a package with findings: %+v", res)
	}
	good := map[string]any{"name": "Minutes", "summary": "Writes minutes", "version": "1.0.0", "releaseNote": "First",
		"files": []map[string]any{{"path": "SKILL.md", "data": []byte(skill)}, {"path": "references/terms.md", "data": []byte("术语\n")}}}
	e.call("POST", "/v1/publisher/submissions", author, good, 200, &res)
	v := res.Version
	if v == nil || v.Review != "REVIEW_PENDING" || len(v.Files) != 2 || v.Digest == "" || v.ReleaseNote != "First" || v.Publisher.Name != "Ann" || v.SubmitTime == "" || v.ReviewTime != "" {
		t.Fatalf("submitted %+v", res)
	}
	id := v.PluginID

	// 4 MiB of files take more than the 4 MiB that other routes accept.
	large := map[string]any{"name": "Large", "summary": "Large", "version": "1.0.0", "files": []map[string]any{{"path": "SKILL.md", "data": []byte(skill)}, {"path": "references/a.txt", "data": bytes.Repeat([]byte("a"), 4<<20-1000)}}}
	e.call("POST", "/v1/publisher/submissions:check", author, large, 200, &checked)
	if len(checked.Findings) != 0 {
		t.Fatalf("large %+v", checked.Findings)
	}
	for path, want := range map[string]int{"/v1/publisher/submissions": 413, "/v1/installs": 413} {
		body := strings.Repeat(" ", 6<<20+1)
		if path == "/v1/installs" {
			body = body[:4<<20+1]
		}
		req := request(t, http.MethodPost, e.api+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+author)
		req.Header.Set("Content-Type", "application/json")
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = r.Body.Close()
		if r.StatusCode != want {
			t.Errorf("%s of %d bytes: %d", path, len(body), r.StatusCode)
		}
	}

	// The review, in the console of this app alone.
	e.call("GET", "/v1/plugins/"+id, customer, nil, 404, nil)
	at := "/v1/console/app/submissions/" + id + "/versions/1.0.0"
	for _, token := range []string{author, operator} {
		e.call("GET", at, token, nil, 403, nil)
	}
	e.call("GET", at, elsewhere, nil, 404, nil)
	var queue struct {
		Submissions []struct {
			Plugin  struct{ ID, Name string }
			Version version
		}
	}
	e.call("GET", "/v1/console/app/submissions?review=REVIEW_PENDING", admin, nil, 200, &queue)
	if len(queue.Submissions) != 1 || queue.Submissions[0].Plugin.Name != "Minutes" || queue.Submissions[0].Version.Digest != v.Digest {
		t.Fatalf("queue %+v", queue)
	}
	e.call("GET", "/v1/console/app/submissions", elsewhere, nil, 200, &queue)
	if len(queue.Submissions) != 0 {
		t.Fatalf("another app's queue %+v", queue)
	}
	var file struct{ Path, Text, Data string }
	e.call("GET", at+"/file?path=references/terms.md", admin, nil, 200, &file)
	if file.Text != "术语\n" {
		t.Fatalf("file %+v", file)
	}
	e.call("GET", at+"/file?path=../terms.md", admin, nil, 404, nil)
	e.call("POST", "/v1/console/plugins/"+id+"/versions/1.0.0:review", operator, map[string]any{"review": "REVIEW_APPROVED"}, 403, nil)
	e.call("POST", at+":review", admin, map[string]any{"review": "REVIEW_APPROVED", "digest": strings.Repeat("0", 64)}, 409, nil)
	e.call("POST", at+":review", admin, map[string]any{"review": "REVIEW_REJECTED", "digest": v.Digest}, 400, nil)
	var reviewed version
	e.call("POST", at+":review", admin, map[string]any{"review": "REVIEW_APPROVED", "digest": v.Digest, "expectedReview": "REVIEW_PENDING", "note": "For now"}, 200, &reviewed)
	if reviewed.Review != "REVIEW_APPROVED" || reviewed.ReviewTime == "" || reviewed.ReviewNote != "For now" {
		t.Fatalf("reviewed %+v", reviewed)
	}
	e.call("POST", at+":review", admin, map[string]any{"review": "REVIEW_APPROVED", "digest": v.Digest}, 409, nil)
	for _, seen := range []string{"REVIEW_PENDING", "REVIEW_UNSPECIFIED"} {
		e.call("POST", at+":review", admin, map[string]any{"review": "REVIEW_REJECTED", "note": "No", "digest": v.Digest, "expectedReview": seen}, 409, nil)
	}
	// The note is for the publisher alone.
	var own struct {
		Submissions []struct{ Versions []version }
	}
	e.call("GET", "/v1/publisher/submissions", author, nil, 200, &own)
	if len(own.Submissions) != 1 || own.Submissions[0].Versions[0].ReviewNote != "For now" {
		t.Fatalf("own %+v", own)
	}
	var offer struct{ Version version }
	e.call("GET", "/v1/plugins/"+id, customer, nil, 200, &offer)
	if offer.Version.Digest != v.Digest || offer.Version.ReviewNote != "" {
		t.Fatalf("offer %+v", offer)
	}
	e.call("POST", "/v1/publisher/submissions/"+id+"/versions/1.0.0:withdraw", author, map[string]any{}, 409, nil)

	// The market.
	type listed struct {
		Plugins []struct {
			ID, Runtime, Kind, LatestVersion string
			Publisher                        struct{ Name string }
		}
	}
	var list listed
	e.call("GET", "/v1/plugins", customer, nil, 200, &list)
	if len(list.Plugins) != 0 {
		t.Fatalf("old clients see %+v", list)
	}
	e.call("GET", "/v1/plugins?runtime=RUNTIME_CONTENT&origin=ORIGIN_COMMUNITY&query=minut", customer, nil, 200, &list)
	if len(list.Plugins) != 1 || list.Plugins[0].ID != id || list.Plugins[0].Runtime != "RUNTIME_CONTENT" || list.Plugins[0].Kind != "content" || list.Plugins[0].Publisher.Name != "Ann" {
		t.Fatalf("market %+v", list)
	}
	list = listed{}
	e.call("GET", "/v1/plugins?runtime=RUNTIME_CONTENT", elsewhere, nil, 200, &list)
	if len(list.Plugins) != 0 {
		t.Fatalf("another app sees %+v", list)
	}
	e.call("GET", "/v1/plugins/"+id+"/file?path=SKILL.md", customer, nil, 200, &file)
	if file.Text != skill {
		t.Fatalf("preview %+v", file)
	}
	e.call("GET", "/v1/plugins/"+id+"/file?path=SKILL.md", elsewhere, nil, 404, nil)

	// The machine reads what its owner installed.
	type contents struct {
		Contents []struct {
			PluginID    string `json:"pluginId"`
			Name        string `json:"name"`
			Description string `json:"description"`
			Version     string `json:"version"`
			Digest      string `json:"digest"`
			Official    *bool  `json:"official"`
			Verified    *bool  `json:"verified"`
			Publisher   string `json:"publisher"`
			HasScripts  *bool  `json:"hasScripts"`
			Files       []struct {
				Path string `json:"path"`
				Size int    `json:"size"`
			} `json:"files"`
		} `json:"contents"`
	}
	read := func(token string) contents {
		t.Helper()
		var raw json.RawMessage
		e.call("GET", "/v1/machine/contents", token, nil, 200, &raw)
		if strings.Contains(string(raw), "null") {
			t.Errorf("contents have a null: %s", raw)
		}
		var c contents
		if err := json.Unmarshal(raw, &c); err != nil {
			t.Fatal(err)
		}
		return c
	}
	if c := read(machine); len(c.Contents) != 0 {
		t.Fatalf("before the install: %+v", c)
	}
	var in install
	e.call("POST", "/v1/installs", customer, map[string]any{"pluginId": id, "expectedVersion": "1.0.0"}, 200, &in)
	c := read(machine)
	if len(c.Contents) != 1 {
		t.Fatalf("contents %+v", c)
	}
	if x := c.Contents[0]; x.PluginID != id || x.Name != "Minutes" || x.Description != "Writes minutes." || x.Version != "1.0.0" || x.Digest != v.Digest ||
		x.Publisher != "Ann" || *x.Official || *x.Verified || *x.HasScripts || len(x.Files) != 2 || x.Files[1].Path != "references/terms.md" || x.Files[1].Size != 7 {
		t.Fatalf("content %+v", x)
	}
	var pkg struct {
		PluginID, Version, Digest string
		Files                     []struct {
			Path string
			Data []byte
		}
	}
	files := "/v1/machine/contents/" + id
	e.call("GET", files+"?digest="+v.Digest, machine, nil, 200, &pkg)
	if pkg.PluginID != id || pkg.Digest != v.Digest || len(pkg.Files) != 2 || string(pkg.Files[0].Data) != skill {
		t.Fatalf("package %+v", pkg)
	}
	var conflict map[string]any
	e.call("GET", files+"?digest=0", machine, nil, 409, &conflict)
	if !strings.Contains(fmt.Sprint(conflict), "BERTH_CONFLICT") {
		t.Errorf("conflict %v", conflict)
	}
	if c := read(stranger); len(c.Contents) != 0 {
		t.Errorf("another owner's machine reads %+v", c)
	}
	e.call("GET", files, stranger, nil, 404, nil)
	e.call("GET", "/v1/machine/contents", customer, nil, 404, nil)
	e.call("GET", "/v1/machine/contents", "", nil, 401, nil)
	if names := e.tools("/mcp", machine); len(names) != 0 {
		t.Errorf("tools %v", names)
	}

	// A version with scripts, from a publisher that the admin verified.
	e.call("PATCH", "/v1/console/app/publishers/"+publisher.ID, admin, map[string]any{"verified": true, "expectedName": "Anne"}, 409, nil)
	e.call("PATCH", "/v1/console/app/publishers/"+publisher.ID, admin, map[string]any{"verified": true, "expectedName": "Ann"}, 200, &publisher)
	if !publisher.Verified || publisher.Official {
		t.Fatalf("publisher %+v", publisher)
	}
	res = submitted{}
	e.call("POST", "/v1/publisher/submissions", author, map[string]any{"pluginId": id, "name": "Minutes", "summary": "Writes minutes", "version": "1.1.0",
		"archive": contentZip(t, map[string]string{"SKILL.md": skill, "scripts/a.py": "import numpy\n"})}, 200, &res)
	if res.Version == nil || !res.Version.HasScripts {
		t.Fatalf("with scripts %+v", res)
	}
	var compare struct{ Previous *version }
	e.call("GET", "/v1/console/app/submissions/"+id+"/versions/1.1.0", admin, nil, 200, &compare)
	if compare.Previous == nil || compare.Previous.Version != "1.0.0" || len(compare.Previous.Files) != 2 {
		t.Fatalf("compare %+v", compare)
	}
	e.call("POST", "/v1/console/app/submissions/"+id+"/versions/1.1.0:review", admin, map[string]any{"review": "REVIEW_APPROVED", "digest": res.Version.Digest}, 200, nil)
	var installs struct {
		Installs []struct {
			Version, LatestVersion                     string
			UpdateAvailable, UpdateAddsScripts, Usable bool
			Plugin                                     struct{ Name string }
		}
	}
	e.call("GET", "/v1/installs", customer, nil, 200, &installs)
	if len(installs.Installs) != 1 {
		t.Fatalf("installs %+v", installs)
	}
	if i := installs.Installs[0]; i.Version != "1.0.0" || i.LatestVersion != "1.1.0" || !i.UpdateAvailable || !i.UpdateAddsScripts || !i.Usable || i.Plugin.Name != "Minutes" {
		t.Fatalf("install %+v", i)
	}
	conflict = nil
	e.call("PATCH", "/v1/installs/"+in.ID, customer, map[string]any{"version": "latest"}, 400, &conflict)
	if !strings.Contains(fmt.Sprint(conflict), "BERTH_CONSENT_REQUIRED") {
		t.Errorf("without consent %v", conflict)
	}
	e.call("PATCH", "/v1/installs/"+in.ID, customer, map[string]any{"version": "latest", "acceptScripts": true}, 200, &in)
	if c := read(machine); in.Version != "1.1.0" || len(c.Contents) != 1 || !*c.Contents[0].HasScripts || !*c.Contents[0].Verified {
		t.Fatalf("updated %+v %+v", in, c)
	}
	e.call("GET", files+"?digest="+v.Digest, machine, nil, 409, nil)

	// A report, and the suspension that follows.
	e.call("POST", "/v1/plugins/"+id+":report", machine, map[string]any{"reason": "broken"}, 403, nil)
	e.call("POST", "/v1/plugins/"+id+":report", customer, map[string]any{"reason": "broken", "note": "It does nothing."}, 200, nil)
	var reports struct {
		Reports []struct{ ID, PluginName, State string }
	}
	e.call("GET", "/v1/console/app/reports?state=REPORT_STATE_OPEN", admin, nil, 200, &reports)
	if len(reports.Reports) != 1 || reports.Reports[0].PluginName != "Minutes" {
		t.Fatalf("reports %+v", reports)
	}
	e.call("POST", "/v1/console/app/content/"+id+":suspend", elsewhere, map[string]any{"suspended": true}, 404, nil)
	e.call("POST", "/v1/console/app/content/"+id+":suspend", admin, map[string]any{"suspended": true, "reason": "Broken"}, 200, nil)
	if c := read(machine); len(c.Contents) != 0 {
		t.Errorf("suspended, it is still read: %+v", c)
	}
	e.call("GET", files, machine, nil, 404, nil)
	e.call("POST", "/v1/console/app/reports/"+reports.Reports[0].ID+":resolve", admin, map[string]any{"note": "Suspended"}, 200, nil)
	e.call("POST", "/v1/console/app/reports/"+reports.Reports[0].ID+":resolve", admin, map[string]any{}, 409, nil)

	// The app publishes with its admin key, and its ID is its own choice.
	res = submitted{}
	official := map[string]any{"pluginId": "o-help", "name": "Help", "summary": "Helps", "version": "1.0.0", "publisherName": "AHA", "files": good["files"]}
	e.call("POST", "/v1/admin/app/official", author, official, 403, nil)
	e.call("POST", "/v1/console/app/official", admin, map[string]any{"pluginId": "help", "name": "Help", "summary": "Helps", "version": "1.0.0", "publisherName": "AHA", "files": good["files"]}, 400, nil)
	e.call("POST", "/v1/console/app/official", admin, official, 200, &res)
	if res.Version == nil || res.Version.PluginID != "o-help" || res.Version.Publisher.Name != "AHA" || res.Version.Review != "REVIEW_PENDING" {
		t.Fatalf("official %+v", res)
	}
	var audit struct {
		Events []struct{ Action, ActorID string }
	}
	e.call("GET", "/v1/admin/app/audit?limit=100", e.admin, nil, 200, &audit)
	actions := map[string]string{}
	for _, x := range audit.Events {
		actions[x.Action] = x.ActorID
	}
	for _, action := range []string{"market.update", "publisher.save", "submission.create", "submission.review", "publisher.update", "report.create", "plugin.suspend", "report.resolve"} {
		if actions[action] == "" {
			t.Errorf("no audit of %s", action)
		}
	}
}
