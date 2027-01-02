//go:build integration

package plugins_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/luminyra/berth/internal/adapter/blobs"
	"github.com/luminyra/berth/internal/adapter/ids"
	"github.com/luminyra/berth/internal/adapter/persistence"
	"github.com/luminyra/berth/internal/adapter/persistence/migrations"
	"github.com/luminyra/berth/internal/application/plugins"
	"github.com/luminyra/berth/internal/domain/plugin"
	"github.com/luminyra/cask/casktest"
)

type recorder struct {
	mu      sync.Mutex
	notices []string
	audits  []string
}

func (r *recorder) Notify(_ context.Context, app string, notices ...plugins.Notice) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, n := range notices {
		if strings.HasPrefix(n.Type, "install.") {
			continue
		}
		r.notices = append(r.notices, app+" "+n.Type+" "+string(n.Payload))
	}
	return nil
}

func (r *recorder) Record(_ context.Context, e plugins.AuditEvent) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.audits = append(r.audits, e.App+" "+e.ActorKind+":"+e.ActorID+" "+e.Action)
	return nil
}

// market is a service for two apps, of which one takes submissions.
type market struct {
	*plugins.Service
	*recorder
	t     *testing.T
	store *persistence.Store
	files string
	// ahead is how far the service's clock is ahead.
	ahead time.Duration
}

var (
	admin = plugins.Admin{App: "app", User: "boss"}
	ann   = plugins.Caller{App: "app", User: "ann"}
	bob   = plugins.Caller{App: "app", User: "bob"}
	robot = plugins.Caller{App: "app", User: "bob", Agent: "machine_1"}
)

func newMarket(t *testing.T) *market {
	t.Helper()
	m := &market{t: t, recorder: &recorder{}, files: t.TempDir(), store: persistence.New(casktest.Open(t, databaseEnv, migrations.FS))}
	var err error
	m.Service, err = plugins.New(plugins.Options{
		Store: m.store, Blobs: blobs.Dir(m.files), Sealer: noSeal{}, Runtime: &echo{}, IDs: ids.V7{}, Notifier: m.recorder, Audit: m.recorder,
		Now:  func() time.Time { return time.Now().Add(m.ahead) },
		Apps: map[string]plugins.AppPolicy{"app": {}, "other": {Open: true}}, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	m.settings(plugin.MarketSettings{Open: true, ReservedWords: []string{"AHA"}})
	return m
}

func (m *market) later(d time.Duration) { m.ahead += d }

// packages counts the packages that are stored.
func (m *market) packages() int {
	m.t.Helper()
	n := 0
	if err := filepath.WalkDir(m.files, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			n++
		}
		return err
	}); err != nil {
		m.t.Fatal(err)
	}
	return n
}

func (m *market) settings(s plugin.MarketSettings) {
	m.t.Helper()
	now, err := m.MarketSettings(m.t.Context(), admin.App)
	if err != nil {
		m.t.Fatal(err)
	}
	s.Revision = now.Revision
	if _, err := m.SetMarketSettings(m.t.Context(), plugins.SetMarketSettingsRequest{Admin: admin, Settings: s}); err != nil {
		m.t.Fatal(err)
	}
}

func (m *market) publisher(c plugins.Caller, name string) plugin.Publisher {
	m.t.Helper()
	p, err := m.SavePublisher(m.t.Context(), plugins.SavePublisherRequest{Caller: c, Name: name})
	if err != nil {
		m.t.Fatal(err)
	}
	return p
}

func draft(id, version, body string, scripts ...string) plugins.Submission {
	s := plugins.Submission{PluginID: id, Name: "Minutes", Summary: "Writes minutes", Version: version, ReleaseNote: "New: " + version,
		Files: []plugin.FileData{{Path: "SKILL.md", Data: []byte("---\nname: minutes\ndescription: For meetings.\n---\n" + body)}}}
	for _, x := range scripts {
		s.Files = append(s.Files, plugin.FileData{Path: "scripts/" + x, Data: []byte("import json\n")})
	}
	return s
}

func (m *market) submit(c plugins.Caller, s plugins.Submission) plugin.Version {
	m.t.Helper()
	res, err := m.Submit(m.t.Context(), plugins.SubmitRequest{Caller: c, Submission: s})
	if err != nil || len(res.Findings) > 0 {
		m.t.Fatalf("submit: %+v %v", res.Findings, err)
	}
	return res.Version
}

func (m *market) official(id, version string, scripts ...string) plugin.Version {
	m.t.Helper()
	s := draft(id, version, "official", scripts...)
	s.Name = "Official " + id
	res, err := m.Submit(m.t.Context(), plugins.SubmitRequest{Admin: &admin, PublisherName: "The app", Submission: s})
	if err != nil || len(res.Findings) > 0 {
		m.t.Fatalf("publish: %+v %v", res.Findings, err)
	}
	return res.Version
}

// review decides on a version as v says that it was seen.
func (m *market) review(v plugin.Version, r plugin.Review) error {
	_, err := m.ReviewSubmission(m.t.Context(), plugins.ReviewSubmissionRequest{Admin: admin, PluginID: v.PluginID, Version: v.Version, Review: r, Note: "because", Digest: v.PackageDigest, Seen: v.Review})
	return err
}

func (m *market) approve(v plugin.Version) {
	m.t.Helper()
	if err := m.review(v, plugin.Approved); err != nil {
		m.t.Fatal(err)
	}
}

func (m *market) install(c plugins.Caller, id string, accept bool) *plugin.Install {
	m.t.Helper()
	in, err := m.Install(m.t.Context(), plugins.InstallRequest{Caller: c, PluginID: id, AcceptScripts: accept})
	if err != nil {
		m.t.Fatal(err)
	}
	return in
}

// contents are what the machine reads now, as plugin@version.
func (m *market) contents(c plugins.Caller) string {
	m.t.Helper()
	list, err := m.Contents(m.t.Context(), c)
	if err != nil {
		m.t.Fatal(err)
	}
	var out []string
	for _, v := range list {
		out = append(out, plugins.SubmissionID(v))
	}
	return strings.Join(out, " ")
}

func (m *market) offers(c plugins.Caller, q plugins.MarketQuery) string {
	m.t.Helper()
	q.Runtime = plugin.ContentOnly
	list, _, err := m.ListPlugins(m.t.Context(), c, q)
	if err != nil {
		m.t.Fatal(err)
	}
	var out []string
	for _, p := range list {
		out = append(out, p.ID+"@"+p.Latest)
	}
	return strings.Join(out, " ")
}

func want(t *testing.T, err, target error) {
	t.Helper()
	if !errors.Is(err, target) {
		t.Errorf("error %v, want %v", err, target)
	}
}

func TestSubmissionsAreClosedByDefault(t *testing.T) {
	m := newMarket(t)
	ctx := t.Context()
	m.settings(plugin.MarketSettings{})
	_, err := m.SavePublisher(ctx, plugins.SavePublisherRequest{Caller: ann, Name: "Ann"})
	want(t, err, plugin.ErrForbidden)
	_, err = m.Submit(ctx, plugins.SubmitRequest{Caller: ann, Submission: draft("", "1.0.0", "x")})
	want(t, err, plugin.ErrForbidden)
	_, err = m.CheckSubmission(ctx, ann, draft("", "1.0.0", "x"))
	want(t, err, plugin.ErrForbidden)
	st, err := m.Publisher(ctx, plugins.Caller{App: "other", User: "ann"})
	if err != nil || st.Publisher.ID != "" || st.Settings.Open || st.Settings.MaxPackage != 4<<20 {
		t.Fatalf("an app without settings: %+v %v", st, err)
	}
	// The app itself publishes all the same.
	m.official("o-help", "1.0.0")
}

func TestContentLifecycle(t *testing.T) {
	m := newMarket(t)
	ctx := t.Context()
	_, err := m.Submit(ctx, plugins.SubmitRequest{Caller: ann, Submission: draft("", "1.0.0", "x")})
	want(t, err, plugin.ErrForbidden) // no publisher yet
	_, err = m.SavePublisher(ctx, plugins.SavePublisherRequest{Caller: ann, Name: "A-H-A official"})
	want(t, err, plugin.ErrInvalid)
	pub := m.publisher(ann, "Ann")
	if pub.Official || pub.Verified || m.publisher(ann, "Ann B").ID != pub.ID {
		t.Fatalf("publisher %+v", pub)
	}
	v1 := m.submit(ann, draft("", "1.0.0", "one"))
	id := v1.PluginID
	if !strings.HasPrefix(id, "c-") || v1.Review != plugin.Pending || v1.Publisher.Name != "Ann B" || v1.Manifest.Description != "For meetings." || v1.PackageDigest == "" {
		t.Fatalf("stored %+v", v1)
	}

	// Pending, it is its publisher's and the admins' alone.
	if m.offers(bob, plugins.MarketQuery{}) != "" {
		t.Error("a pending plugin is offered")
	}
	_, _, err = m.GetPlugin(ctx, bob, id)
	want(t, err, plugin.ErrNotFound)
	_, _, err = m.PreviewFile(ctx, bob, id, "SKILL.md")
	want(t, err, plugin.ErrNotFound)
	_, err = m.Install(ctx, plugins.InstallRequest{Caller: bob, PluginID: id})
	want(t, err, plugin.ErrNotApproved)
	if mine, err := m.MySubmissions(ctx, ann); err != nil || len(mine) != 1 || len(mine[0].Versions) != 1 || mine[0].Plugin.Name != "Minutes" {
		t.Fatalf("mine %+v %v", mine, err)
	}
	if theirs, err := m.MySubmissions(ctx, bob); err != nil || len(theirs) != 0 {
		t.Fatalf("bob's %+v %v", theirs, err)
	}
	_, err = m.Withdraw(ctx, plugins.WithdrawRequest{Caller: bob, PluginID: id, Version: "1.0.0"})
	want(t, err, plugin.ErrNotFound)

	// What the admin saw is what is approved.
	_, err = m.ReviewSubmission(ctx, plugins.ReviewSubmissionRequest{Admin: admin, PluginID: id, Version: "1.0.0", Review: plugin.Approved, Digest: "another"})
	want(t, err, plugin.ErrConflict)
	_, err = m.ReviewSubmission(ctx, plugins.ReviewSubmissionRequest{Admin: admin, PluginID: id, Version: "1.0.0", Review: plugin.Rejected, Digest: v1.PackageDigest})
	want(t, err, plugin.ErrInvalid) // without a note
	m.approve(v1)
	want(t, m.review(v1, plugin.Approved), plugin.ErrConflict)
	if got := m.offers(bob, plugins.MarketQuery{}); got != id+"@1.0.0" {
		t.Fatalf("offers %q", got)
	}
	if all, _, err := m.ListPlugins(ctx, bob, plugins.MarketQuery{}); err != nil || len(all) != 0 {
		t.Fatalf("an old client's list has content: %+v %v", all, err)
	}
	if text, more, err := m.PreviewFile(ctx, bob, id, "SKILL.md"); err != nil || more || !strings.HasSuffix(text, "one") {
		t.Fatalf("preview %q %v %v", text, more, err)
	}

	in := m.install(bob, id, false)
	if got := m.contents(robot); got != id+"@1.0.0" {
		t.Fatalf("contents %q", got)
	}
	v, files, err := m.ContentFiles(ctx, robot, id, v1.PackageDigest)
	if err != nil || v.Version != "1.0.0" || len(files) != 1 || !strings.HasSuffix(string(files[0].Data), "one") {
		t.Fatalf("files %+v %v", files, err)
	}
	_, _, err = m.ContentFiles(ctx, robot, id, "another")
	want(t, err, plugin.ErrConflict)

	// A newer version is reviewed too, and only offered.
	_, err = m.Submit(ctx, plugins.SubmitRequest{Caller: ann, Submission: draft(id, "1.0.0", "two")})
	want(t, err, plugin.ErrInvalid)
	_, err = m.Submit(ctx, plugins.SubmitRequest{Caller: bob, Submission: draft(id, "3.0.0", "two")})
	want(t, err, plugin.ErrForbidden)
	m.publisher(bob, "Bob")
	_, err = m.Submit(ctx, plugins.SubmitRequest{Caller: bob, Submission: draft(id, "3.0.0", "two")})
	want(t, err, plugin.ErrNotFound)
	// Scripts need a verified publisher.
	res, err := m.Submit(ctx, plugins.SubmitRequest{Caller: ann, Submission: draft(id, "1.1.0", "two", "a.py")})
	if err != nil || res.Version.PluginID != "" || len(res.Findings) != 1 || res.Findings[0].Code != plugin.FindingUnverified {
		t.Fatalf("scripts of an unverified publisher: %+v %v", res, err)
	}
	yes, no := true, false
	_, err = m.UpdatePublisher(ctx, plugins.UpdatePublisherRequest{Admin: admin, PublisherID: pub.ID, Verified: &yes})
	want(t, err, plugin.ErrInvalid) // whom?
	_, err = m.UpdatePublisher(ctx, plugins.UpdatePublisherRequest{Admin: admin, PublisherID: pub.ID, Verified: &yes, Name: "Ann"})
	want(t, err, plugin.ErrConflict) // it is another name by now
	if p, err := m.UpdatePublisher(ctx, plugins.UpdatePublisherRequest{Admin: admin, PublisherID: pub.ID, Verified: &yes, Name: "Ann B"}); err != nil || !p.Verified || p.Suspended {
		t.Fatalf("verify: %+v %v", p, err)
	}
	_, err = m.SavePublisher(ctx, plugins.SavePublisherRequest{Caller: ann, Name: "Someone else"})
	want(t, err, plugin.ErrForbidden)
	v2 := m.submit(ann, draft(id, "1.1.0", "two", "a.py"))
	m.approve(v2)
	list, err := m.ListInstalls(ctx, bob)
	if err != nil || len(list) != 1 {
		t.Fatal(list, err)
	}
	if i := list[0]; i.Install.Version != "1.0.0" || i.Latest != "1.1.0" || !i.Update || !i.UpdateAddsScripts || !i.Usable || !i.Plugin.HasScripts || !i.Plugin.Publisher.Verified {
		t.Fatalf("install %+v", i)
	}
	if got := m.contents(robot); got != id+"@1.0.0" {
		t.Fatalf("the install moved by itself: %q", got)
	}
	latest := "1.1.0"
	_, err = m.UpdateInstall(ctx, plugins.UpdateRequest{Caller: bob, InstallID: in.ID(), Change: plugin.Change{Version: &latest}})
	want(t, err, plugin.ErrConsent)
	if _, err = m.UpdateInstall(ctx, plugins.UpdateRequest{Caller: bob, InstallID: in.ID(), Change: plugin.Change{Version: &latest}, AcceptScripts: true}); err != nil {
		t.Fatal(err)
	}
	_, err = m.Install(ctx, plugins.InstallRequest{Caller: ann, PluginID: id})
	want(t, err, plugin.ErrConsent)

	// The owner decides which machines read it.
	change := func(c plugin.Change) {
		t.Helper()
		if _, err := m.UpdateInstall(ctx, plugins.UpdateRequest{Caller: bob, InstallID: in.ID(), Change: c}); err != nil {
			t.Fatal(err)
		}
	}
	change(plugin.Change{Agents: map[string]bool{"machine_1": false}})
	if got := m.contents(robot); got != "" {
		t.Errorf("a machine that may not reads %q", got)
	}
	_, _, err = m.ContentFiles(ctx, robot, id, "")
	want(t, err, plugin.ErrNotFound)
	change(plugin.Change{ClearAgents: []string{"machine_1"}})
	for _, c := range []plugins.Caller{{App: "app", User: "ann", Agent: "machine_1"}, {App: "app", Agent: "machine_1"}, {App: "other", User: "bob", Agent: "machine_1"}, {App: "app", User: "bobby", Org: "bob", Agent: "machine_1"}} {
		if got := m.contents(c); got != "" {
			t.Errorf("%+v reads %q", c, got)
		}
	}

	// Everything that stops it stops the next read, and only that.
	stopped := func(why string) {
		t.Helper()
		if got := m.contents(robot); got != "" {
			t.Errorf("%s: reads %q", why, got)
		}
		_, _, err := m.ContentFiles(ctx, robot, id, "")
		want(t, err, plugin.ErrNotFound)
		if i, err := m.GetInstall(ctx, bob, in.ID()); err != nil || i.Usable || i.Plugin.ID != id {
			t.Errorf("%s: install %+v %v", why, i, err)
		}
	}
	runs := func(why string) {
		t.Helper()
		if got := m.contents(robot); got != id+"@1.1.0" {
			t.Errorf("%s: reads %q", why, got)
		}
	}
	change(plugin.Change{Enabled: &no})
	stopped("disabled")
	change(plugin.Change{Enabled: &yes})
	runs("enabled")
	suspend := func(on bool) {
		t.Helper()
		if p, err := m.SuspendPlugin(ctx, plugins.SuspendPluginRequest{Admin: admin, PluginID: id, Suspended: on, Reason: "spam"}); err != nil || p.Stopped() != on {
			t.Fatalf("suspend: %+v %v", p, err)
		}
	}
	suspend(true)
	stopped("suspended")
	if m.offers(bob, plugins.MarketQuery{}) != "" {
		t.Error("a suspended plugin is offered")
	}
	_, _, err = m.PreviewFile(ctx, bob, id, "SKILL.md")
	want(t, err, plugin.ErrNotFound)
	_, err = m.Install(ctx, plugins.InstallRequest{Caller: ann, PluginID: id, AcceptScripts: true})
	want(t, err, plugin.ErrNotAllowed)
	suspend(true) // again, which changes nothing
	suspend(false)
	runs("lifted")
	if _, err := m.UpdatePublisher(ctx, plugins.UpdatePublisherRequest{Admin: admin, PublisherID: pub.ID, Suspended: &yes}); err != nil {
		t.Fatal(err)
	}
	stopped("publisher suspended")
	_, err = m.Submit(ctx, plugins.SubmitRequest{Caller: ann, Submission: draft(id, "1.2.0", "x")})
	want(t, err, plugin.ErrForbidden)
	if _, err := m.UpdatePublisher(ctx, plugins.UpdatePublisherRequest{Admin: admin, PublisherID: pub.ID, Suspended: &no}); err != nil {
		t.Fatal(err)
	}
	runs("publisher lifted")
	if _, err := m.SetAppPlugin(ctx, plugin.AppPlugin{App: "app", PluginID: id}); err != nil {
		t.Fatal(err)
	}
	stopped("forbidden by the app")
	if m.offers(bob, plugins.MarketQuery{}) != "" {
		t.Error("a forbidden plugin is offered")
	}
	if _, err := m.SetAppPlugin(ctx, plugin.AppPlugin{App: "app", PluginID: id, Allowed: true, Pinned: "1.0.0"}); err != nil {
		t.Fatal(err)
	}
	runs("pinned")
	if got := m.offers(bob, plugins.MarketQuery{}); got != id+"@1.0.0" {
		t.Errorf("pinned offer %q", got)
	}
	// Whoever still sees it pending does not take it back unawares.
	want(t, m.review(v2, plugin.Rejected), plugin.ErrConflict)
	runs("approved meanwhile")
	v2.Review = plugin.Approved
	if err := m.review(v2, plugin.Rejected); err != nil {
		t.Fatal(err)
	}
	stopped("rejected after all")
	want(t, m.review(v2, plugin.Approved), plugin.ErrConflict)

	// The publisher hears of decisions, once each.
	var types []string
	for _, n := range m.notices {
		app, rest, _ := strings.Cut(n, " ")
		typ, body, _ := strings.Cut(rest, " ")
		if app != "app" || !strings.Contains(body, `"user_id":"ann"`) || !strings.Contains(body, `"plugin_id":"`+id+`"`) || !strings.Contains(body, `"name":"Minutes"`) || !strings.Contains(body, `"app_id":"app"`) || !strings.Contains(body, `"at":"2`) ||
			(typ == "plugin.suspended") != (strings.Contains(body, `"suspended":`) && strings.Contains(body, `"reason":`)) {
			t.Errorf("notice %s", n)
		}
		types = append(types, typ)
	}
	if !slices.Equal(types, []string{"submission.reviewed", "submission.reviewed", "plugin.suspended", "plugin.suspended", "submission.reviewed"}) {
		t.Errorf("notices %q", types)
	}
	if last := m.notices[len(m.notices)-1]; !strings.Contains(last, `"version":"1.1.0"`) || !strings.Contains(last, `"review":"rejected"`) || !strings.Contains(last, `"note":"because"`) {
		t.Errorf("notice %s", last)
	}
	for _, action := range []string{"user:boss market.update", "user:ann publisher.save", "user:ann submission.create", "user:boss submission.review", "user:boss publisher.update", "user:boss plugin.suspend"} {
		if !slices.Contains(m.audits, "app "+action) {
			t.Errorf("no audit of %s", action)
		}
	}
}

// Content gives no tools, pages or events, and is not the platform's.
func TestContentStaysOutOfThePlatform(t *testing.T) {
	m := newMarket(t)
	ctx := t.Context()
	v := m.official("o-help", "1.0.0", "a.py")
	m.approve(v)
	in := m.install(bob, "o-help", true)
	for _, endpoint := range []string{"", "o-help"} {
		srv, err := m.Server(ctx, robot, endpoint)
		if err != nil {
			t.Fatal(err)
		}
		if out := post(t, srv, `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`); !strings.Contains(string(out), `"tools":[]`) {
			t.Errorf("tools at %q: %s", endpoint, out)
		}
	}
	if tools, err := m.InstallTools(ctx, bob, in.ID()); err != nil || len(tools) != 0 {
		t.Errorf("tools %v %v", tools, err)
	}
	_, err := m.PageFileOf(ctx, "o-help", "1.0.0", "SKILL.md")
	want(t, err, plugin.ErrNotFound)
	if _, n, err := m.PublishEvent(ctx, plugins.AppEvent{App: "app", Type: "message.created", Users: []string{"bob"}}); err != nil || n != 0 {
		t.Errorf("events %d %v", n, err)
	}
	// The operators neither see nor review it, nor can they take its ID.
	if all, err := m.Catalog(ctx); err != nil || len(all) != 0 {
		t.Errorf("catalog %+v %v", all, err)
	}
	_, err = m.Versions(ctx, "o-help")
	want(t, err, plugin.ErrNotFound)
	_, err = m.Review(ctx, "o-help", "1.0.0", plugin.Rejected, "no")
	want(t, err, plugin.ErrForbidden)
	// Neither the platform nor an app takes an ID from the other.
	remote := []byte(`{"name":"x","url":"https://x.test/mcp"}`)
	for _, id := range []string{"o-help", "o-mail"} {
		_, err = m.AddRemote(ctx, id, "2.0.0", remote, true)
		want(t, err, plugin.ErrManifest)
	}
	s := draft("mail", "2.0.0", "x")
	_, err = m.Submit(ctx, plugins.SubmitRequest{Admin: &admin, PublisherName: "The app", Submission: s})
	want(t, err, plugin.ErrInvalid)
	// A platform that had such an ID before keeps it.
	if err := m.store.AddVersion(ctx, plugin.Version{PluginID: "o-old", Version: "1.0.0", Review: plugin.Approved, Manifest: &plugin.Manifest{ID: "o-old", Name: "Old", Runtime: plugin.Remote, Version: "1.0.0"}}); err != nil {
		t.Fatal(err)
	}
	if _, err = m.AddRemote(ctx, "o-old", "2.0.0", remote, true); err != nil {
		t.Error(err)
	}
	s = draft("o-old", "3.0.0", "x")
	_, err = m.Submit(ctx, plugins.SubmitRequest{Admin: &admin, PublisherName: "The app", Submission: s})
	want(t, err, plugin.ErrConflict)
	_, err = m.Install(ctx, plugins.InstallRequest{Caller: plugins.Caller{App: "app", User: "bob", Org: "o", OrgRoles: []string{"owner"}}, PluginID: "o-help", Scope: plugin.OrgScope, AcceptScripts: true})
	want(t, err, plugin.ErrInvalid)
	// No one is told of what the app publishes itself.
	if len(m.notices) != 0 {
		t.Errorf("notices %q", m.notices)
	}
	// A user's name cannot be an official one.
	m.publisher(ann, "Ann")
	s = draft("", "1.0.0", "x")
	s.Name = "OFFICIAL-o-help"
	res, err := m.Submit(ctx, plugins.SubmitRequest{Caller: ann, Submission: s})
	if err != nil || len(res.Findings) != 1 || res.Findings[0].Code != plugin.FindingName {
		t.Errorf("official name: %+v %v", res, err)
	}
	_, err = m.SavePublisher(ctx, plugins.SavePublisherRequest{Caller: bob, Name: "the app"})
	want(t, err, plugin.ErrInvalid)
	// And the official publisher is no user's to change.
	pubs, _, err := m.Publishers(ctx, "app", "")
	if err != nil || len(pubs) != 2 {
		t.Fatal(pubs, err)
	}
	yes := true
	for _, p := range pubs {
		if p.Official {
			_, err = m.UpdatePublisher(ctx, plugins.UpdatePublisherRequest{Admin: admin, PublisherID: p.ID, Suspended: &yes})
			want(t, err, plugin.ErrForbidden)
		}
	}
}

// Another app finds nothing of this one's, as if it did not exist.
func TestAppsAreApart(t *testing.T) {
	m := newMarket(t)
	ctx := t.Context()
	pub := m.publisher(ann, "Ann")
	v := m.submit(ann, draft("", "1.0.0", "x"))
	m.approve(v)
	id := v.PluginID
	if err := m.Report(ctx, plugins.ReportRequest{Caller: bob, PluginID: id, Reason: "broken"}); err != nil {
		t.Fatal(err)
	}
	reports, _, err := m.Reports(ctx, "app", plugin.ReportOpen, "")
	if err != nil || len(reports) != 1 || reports[0].PluginName != "Minutes" || reports[0].User != "bob" {
		t.Fatalf("reports %+v %v", reports, err)
	}

	them := plugins.Caller{App: "other", User: "ann"}
	boss := plugins.Admin{App: "other", Key: "backend"}
	yes := true
	if m.offers(them, plugins.MarketQuery{}) != "" {
		t.Error("offered to another app")
	}
	for name, run := range map[string]func() error{
		"get":     func() error { _, _, err := m.GetPlugin(ctx, them, id); return err },
		"preview": func() error { _, _, err := m.PreviewFile(ctx, them, id, "SKILL.md"); return err },
		"install": func() error { _, err := m.Install(ctx, plugins.InstallRequest{Caller: them, PluginID: id}); return err },
		"report": func() error {
			return m.Report(ctx, plugins.ReportRequest{Caller: them, PluginID: id, Reason: "other"})
		},
		"withdraw": func() error {
			_, err := m.Withdraw(ctx, plugins.WithdrawRequest{Caller: them, PluginID: id, Version: "1.0.0"})
			return err
		},
		"allow": func() error {
			_, err := m.SetAppPlugin(ctx, plugin.AppPlugin{App: "other", PluginID: id, Allowed: true})
			return err
		},
		"submission": func() error { _, err := m.Submission(ctx, "other", id, "1.0.0"); return err },
		"file":       func() error { _, _, err := m.SubmissionFile(ctx, "other", id, "1.0.0", "SKILL.md"); return err },
		"review": func() error {
			_, err := m.ReviewSubmission(ctx, plugins.ReviewSubmissionRequest{Admin: boss, PluginID: id, Version: "1.0.0", Review: plugin.Rejected, Note: "x", Digest: v.PackageDigest})
			return err
		},
		"suspend": func() error {
			_, err := m.SuspendPlugin(ctx, plugins.SuspendPluginRequest{Admin: boss, PluginID: id, Suspended: true})
			return err
		},
		"publisher": func() error {
			_, err := m.UpdatePublisher(ctx, plugins.UpdatePublisherRequest{Admin: boss, PublisherID: pub.ID, Suspended: &yes})
			return err
		},
		"resolve": func() error {
			_, err := m.ResolveReport(ctx, plugins.ResolveReportRequest{Admin: boss, ReportID: reports[0].ID})
			return err
		},
	} {
		if err := run(); !errors.Is(err, plugin.ErrNotFound) {
			t.Errorf("%s: %v", name, err)
		}
	}
	subs, _, err := m.Submissions(ctx, "other", "", "")
	pubs, _, err2 := m.Publishers(ctx, "other", "")
	reps, _, err3 := m.Reports(ctx, "other", "", "")
	if errors.Join(err, err2, err3) != nil || len(subs)+len(pubs)+len(reps) != 0 {
		t.Errorf("another app lists %v %v %v %v", subs, pubs, reps, errors.Join(err, err2, err3))
	}
	// Nor can it take the ID, or use a cursor of this app's list.
	_, err = m.Submit(ctx, plugins.SubmitRequest{Admin: &boss, PublisherName: "Other", Submission: draft(id, "2.0.0", "x")})
	want(t, err, plugin.ErrInvalid)
	m.official("o-help", "1.0.0")
	_, err = m.Submit(ctx, plugins.SubmitRequest{Admin: &boss, PublisherName: "Other", Submission: draft("o-help", "2.0.0", "x")})
	want(t, err, plugin.ErrConflict)
	if p, err := m.store.Plugin(ctx, id); err != nil || p.OwnerApp != "app" || p.Publisher.ID != pub.ID || p.Latest != "1.0.0" {
		t.Errorf("the plugin changed: %+v %v", p, err)
	}

	// Reports: one open per person, and closed once.
	if err := m.Report(ctx, plugins.ReportRequest{Caller: bob, PluginID: id, Reason: "other"}); err != nil {
		t.Fatal(err)
	}
	if again, _, _ := m.Reports(ctx, "app", plugin.ReportOpen, ""); len(again) != 1 {
		t.Errorf("%d open reports", len(again))
	}
	if r, err := m.ResolveReport(ctx, plugins.ResolveReportRequest{Admin: admin, ReportID: reports[0].ID, Note: "done"}); err != nil || r.State != plugin.ReportResolved || r.ResolvedBy != "boss" {
		t.Errorf("resolve: %+v %v", r, err)
	}
	_, err = m.ResolveReport(ctx, plugins.ResolveReportRequest{Admin: admin, ReportID: reports[0].ID})
	want(t, err, plugin.ErrConflict)
	want(t, m.Report(ctx, plugins.ReportRequest{Caller: bob, PluginID: id, Reason: "boring"}), plugin.ErrInvalid)
}

// Of decisions made at once about one version, one counts.
func TestConcurrentDecisions(t *testing.T) {
	m := newMarket(t)
	ctx := t.Context()
	m.settings(plugin.MarketSettings{Open: true, MaxPending: 100})
	m.publisher(ann, "Ann")
	id := m.submit(ann, draft("", "0.0.1", "x")).PluginID
	for round := range 10 {
		v := m.submit(ann, draft(id, fmt.Sprintf("1.0.%d", round), "x"))
		before := len(m.notices)
		decisions := []func() error{
			func() error { return m.review(v, plugin.Approved) },
			func() error { return m.review(v, plugin.Approved) },
			func() error {
				_, err := m.Withdraw(ctx, plugins.WithdrawRequest{Caller: ann, PluginID: id, Version: v.Version})
				return err
			},
		}
		errs := make([]error, len(decisions))
		var wg sync.WaitGroup
		for i, decide := range decisions {
			wg.Go(func() { errs[i] = decide() })
		}
		wg.Wait()
		won := 0
		for _, err := range errs {
			if err == nil {
				won++
			} else {
				want(t, err, plugin.ErrConflict)
			}
		}
		got, err := m.store.Version(ctx, id, v.Version)
		if err != nil || won != 1 {
			t.Fatalf("round %d: %d won, %v", round, won, err)
		}
		approved := errs[2] != nil
		p, err := m.store.Plugin(ctx, id)
		if err != nil || approved != (got.Review == plugin.Approved) || approved != (p.Latest == v.Version) || approved != (len(m.notices) == before+1) {
			t.Fatalf("round %d: %s, latest %q, %v", round, got.Review, p.Latest, errs)
		}
	}

	// Two versions approved at once: the entry names the higher one.
	a, b := m.submit(ann, draft(id, "2.0.0", "x")), m.submit(ann, draft(id, "2.1.0", "x"))
	var wg sync.WaitGroup
	for _, v := range []plugin.Version{b, a} {
		wg.Go(func() {
			if err := m.review(v, plugin.Approved); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if p, err := m.store.Plugin(ctx, id); err != nil || p.Latest != "2.1.0" {
		t.Fatalf("latest %q %v", p.Latest, err)
	}
}

// The limits hold for submissions sent at once, and the app has one official
// publisher.
func TestConcurrentSubmissions(t *testing.T) {
	m := newMarket(t)
	ctx := t.Context()
	m.settings(plugin.MarketSettings{Open: true, MaxPending: 3, MaxPlugins: 4})
	m.publisher(ann, "Ann")
	var wg sync.WaitGroup
	var mu sync.Mutex
	var stored []plugin.Version
	for range 8 {
		wg.Go(func() {
			res, err := m.Submit(ctx, plugins.SubmitRequest{Caller: ann, Submission: draft("", "1.0.0", "x")})
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				want(t, err, plugin.ErrRateLimited)
				return
			}
			stored = append(stored, res.Version)
		})
	}
	wg.Wait()
	if len(stored) != 3 {
		t.Fatalf("%d versions wait, want 3", len(stored))
	}
	for _, v := range stored {
		m.approve(v)
	}
	m.approve(m.submit(ann, draft("", "1.0.0", "x")))
	_, err := m.Submit(ctx, plugins.SubmitRequest{Caller: ann, Submission: draft("", "1.0.0", "x")})
	want(t, err, plugin.ErrRateLimited)

	// The same version twice at once is stored once.
	results := make([]error, 4)
	for i := range results {
		wg.Go(func() {
			_, results[i] = m.Submit(ctx, plugins.SubmitRequest{Caller: ann, Submission: draft(stored[0].PluginID, "2.0.0", fmt.Sprint(i))})
		})
	}
	wg.Wait()
	ok := 0
	for _, err := range results {
		if err == nil {
			ok++
		} else {
			want(t, err, plugin.ErrInvalid)
		}
	}
	if ok != 1 {
		t.Errorf("stored %d times: %v", ok, results)
	}

	for i := range 4 {
		wg.Go(func() {
			_, err := m.Submit(ctx, plugins.SubmitRequest{Admin: &admin, PublisherName: "The app", Submission: draft(fmt.Sprintf("o-help%d", i), "1.0.0", "x")})
			if err != nil {
				want(t, err, plugin.ErrConflict)
			}
		})
	}
	wg.Wait()
	pubs, _, err := m.Publishers(ctx, "app", "")
	if err != nil || len(pubs) != 2 {
		t.Errorf("publishers %+v %v", pubs, err)
	}
}

// A name is reviewed with the versions that carry it, and verified as it is.
func TestPublisherNames(t *testing.T) {
	m := newMarket(t)
	ctx := t.Context()
	pub := m.publisher(ann, "Ann")
	rename := func(name string) (plugin.Publisher, error) {
		return m.SavePublisher(ctx, plugins.SavePublisherRequest{Caller: ann, Name: name})
	}
	yes := true
	if _, err := m.UpdatePublisher(ctx, plugins.UpdatePublisherRequest{Admin: admin, PublisherID: pub.ID, Verified: &yes, Name: "Ann"}); err != nil {
		t.Fatal(err)
	}
	if p, err := rename("Ann"); err != nil || !p.Verified {
		t.Fatalf("the same name: %+v %v", p, err)
	}
	if p, err := rename("Some Bank"); err != nil || p.Verified || p.Name != "Some Bank" {
		t.Fatalf("renamed: %+v %v", p, err)
	}
	v := m.submit(ann, draft("", "1.0.0", "x"))
	_, err := rename("Another")
	want(t, err, plugin.ErrForbidden)
	m.approve(v)
	_, err = rename("Another")
	want(t, err, plugin.ErrForbidden)
	v.Review = plugin.Approved
	if err := m.review(v, plugin.Rejected); err != nil {
		t.Fatal(err)
	}
	if p, err := rename("Another"); err != nil || p.Name != "Another" {
		t.Fatalf("without a version: %+v %v", p, err)
	}
}

// Submitting and withdrawing over and over neither goes on for ever nor keeps
// files.
func TestVersionsAreBounded(t *testing.T) {
	m := newMarket(t)
	ctx := t.Context()
	m.publisher(ann, "Ann")
	id := ""
	for i := range 50 {
		v := m.submit(ann, draft(id, fmt.Sprintf("1.0.%d", i), "x"))
		id = v.PluginID
		if _, _, err := m.SubmissionFile(ctx, "app", id, v.Version, "SKILL.md"); err != nil {
			t.Fatal(err)
		}
		if i == 3 {
			m.approve(v)
			continue
		}
		if _, err := m.Withdraw(ctx, plugins.WithdrawRequest{Caller: ann, PluginID: id, Version: v.Version}); err != nil {
			t.Fatal(err)
		}
		_, _, err := m.SubmissionFile(ctx, "app", id, v.Version, "SKILL.md")
		want(t, err, plugin.ErrNotFound)
	}
	_, err := m.Submit(ctx, plugins.SubmitRequest{Caller: ann, Submission: draft(id, "2.0.0", "x")})
	want(t, err, plugin.ErrRateLimited)
	if n := m.packages(); n != 1 {
		t.Errorf("%d packages are kept, want the approved one", n)
	}
	// The publisher sees the newest ones, and what is on offer.
	mine, err := m.MySubmissions(ctx, ann)
	if err != nil || len(mine) != 1 || len(mine[0].Versions) != 21 || mine[0].Versions[0].Version != "1.0.49" || mine[0].Versions[20].Version != "1.0.3" || mine[0].Plugin.Latest != "1.0.3" {
		t.Fatalf("mine %+v %v", mine, err)
	}

	// Whatever day they are of, a plugin has so many.
	for i := range 150 {
		if err := m.store.AddVersion(ctx, plugin.Version{PluginID: id, Version: fmt.Sprintf("1.1.%d", i), Review: plugin.Withdrawn, Manifest: &plugin.Manifest{ID: id, Name: "Minutes", Runtime: plugin.ContentOnly}, CreatedAt: time.Now().Add(-48 * time.Hour)}); err != nil {
			t.Fatal(err)
		}
	}
	m.later(25 * time.Hour)
	_, err = m.Submit(ctx, plugins.SubmitRequest{Caller: ann, Submission: draft(id, "2.0.0", "x")})
	want(t, err, plugin.ErrRateLimited)
	m.submit(ann, draft("", "1.0.0", "x"))
	if n := m.packages(); n != 2 {
		t.Errorf("a refused version left its package: %d", n)
	}
}

// Of two admins who read the settings, the second to save is told.
func TestSettingsOfAnOldPage(t *testing.T) {
	m := newMarket(t)
	ctx := t.Context()
	old, err := m.MarketSettings(ctx, "app")
	if err != nil || old.Revision != 1 {
		t.Fatal(old, err)
	}
	m.settings(plugin.MarketSettings{})
	for _, revision := range []int64{0, old.Revision} {
		old.Revision = revision
		_, err = m.SetMarketSettings(ctx, plugins.SetMarketSettingsRequest{Admin: admin, Settings: old})
		want(t, err, plugin.ErrConflict)
	}
	if now, err := m.MarketSettings(ctx, "app"); err != nil || now.Open || now.Revision != 2 {
		t.Errorf("settings %+v %v", now, err)
	}
}

func TestMarketPages(t *testing.T) {
	m := newMarket(t)
	ctx := t.Context()
	m.settings(plugin.MarketSettings{Open: true, MaxPending: 100, MaxPlugins: 100})
	m.publisher(ann, "Ann")
	for i := range 5 {
		s := draft("", "1.0.0", "x")
		s.Name, s.Summary = fmt.Sprintf("Plugin %d", i), "100% fun"
		m.approve(m.submit(ann, s))
	}
	m.approve(m.official("o-help", "1.0.0"))
	q := plugins.MarketQuery{Runtime: plugin.ContentOnly, Limit: 4}
	first, next, err := m.ListPlugins(ctx, bob, q)
	if err != nil || len(first) != 4 || next == "" || first[0].ID != "o-help" || !first[0].Publisher.Official {
		t.Fatalf("first page %+v %q %v", first, next, err)
	}
	q.Cursor = next
	second, next, err := m.ListPlugins(ctx, bob, q)
	if err != nil || len(second) != 2 || next != "" || second[1].Name != "Plugin 0" {
		t.Fatalf("second page %+v %q %v", second, next, err)
	}
	q.Query = "else"
	_, _, err = m.ListPlugins(ctx, bob, q)
	want(t, err, plugin.ErrInvalid) // a cursor of another list
	for query, n := range map[string]int{"plugin": 5, "PLUGIN 3": 1, "%": 5, "100% f": 5, "_": 0, "minutes": 1, `\`: 0} {
		if list, _, err := m.ListPlugins(ctx, bob, plugins.MarketQuery{Runtime: plugin.ContentOnly, Query: query}); err != nil || len(list) != n {
			t.Errorf("%q finds %d, want %d, %v", query, len(list), n, err)
		}
	}
	if got := m.offers(bob, plugins.MarketQuery{Origin: plugin.OfficialOrigin}); got != "o-help@1.0.0" {
		t.Errorf("official %q", got)
	}
	if list, _, err := m.ListPlugins(ctx, bob, plugins.MarketQuery{Runtime: plugin.ContentOnly, Origin: plugin.CommunityOrigin}); err != nil || len(list) != 5 {
		t.Errorf("community %d %v", len(list), err)
	}
	if subs, _, err := m.Submissions(ctx, "app", plugin.Approved, ""); err != nil || len(subs) != 6 || subs[0].Plugin.ID != "o-help" {
		t.Errorf("submissions %d %v", len(subs), err)
	}
	if subs, _, err := m.Submissions(ctx, "app", plugin.Pending, ""); err != nil || len(subs) != 0 {
		t.Errorf("pending %d %v", len(subs), err)
	}

	// The platform's plugins page by ID, and without a limit come at once.
	for _, id := range []string{"a", "b", "c"} {
		if _, err := m.AddRemote(ctx, id, "1.0.0", []byte(`{"name":"`+id+`","url":"https://x.test/mcp"}`), true); err != nil {
			t.Fatal(err)
		}
	}
	other := plugins.Caller{App: "other", User: "bob"}
	if all, next, err := m.ListPlugins(ctx, other, plugins.MarketQuery{}); err != nil || len(all) != 3 || next != "" {
		t.Errorf("all %+v %q %v", all, next, err)
	}
	page, next, err := m.ListPlugins(ctx, other, plugins.MarketQuery{Limit: 2})
	if err != nil || len(page) != 2 || next == "" {
		t.Fatalf("page %+v %q %v", page, next, err)
	}
	if page, next, err = m.ListPlugins(ctx, other, plugins.MarketQuery{Limit: 2, Cursor: next}); err != nil || len(page) != 1 || page[0].ID != "c" || next != "" {
		t.Errorf("page %+v %q %v", page, next, err)
	}
}
