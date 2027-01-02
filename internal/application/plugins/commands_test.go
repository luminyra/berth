package plugins

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/luminyra/berth/internal/domain/plugin"
	"github.com/luminyra/dock"
	"github.com/luminyra/writ"
)

type panicStore struct {
	Store
	t *testing.T
}

func (s panicStore) Tx(context.Context, func(context.Context) error) error {
	s.t.Helper()
	s.t.Fatal("Tx should not be called when input validation fails")
	return nil
}

func (s panicStore) Source(context.Context, string) (plugin.Source, error) {
	s.t.Helper()
	s.t.Fatal("Source should not be called when input validation fails")
	return plugin.Source{}, nil
}

func (s panicStore) Install(context.Context, string) (*plugin.Install, error) {
	s.t.Helper()
	s.t.Fatal("Install should not be called when input validation fails")
	return nil, nil
}

type noopBlobs struct{}

func (noopBlobs) Put(context.Context, string, []byte, string) error { return nil }
func (noopBlobs) Get(context.Context, string) (io.ReadCloser, string, error) {
	return nil, "", plugin.ErrNotFound
}

func (noopBlobs) Delete(context.Context, string) error { return nil }

type noopSealer struct{}

func (noopSealer) Seal(plain, _ string) string           { return plain }
func (noopSealer) Open(sealed, _ string) (string, error) { return sealed, nil }

type noopRuntime struct{}

func (noopRuntime) Tools(context.Context, Target) ([]plugin.Tool, error) { return nil, nil }
func (noopRuntime) Call(context.Context, Target, string, json.RawMessage) (*dock.Result, error) {
	return &dock.Result{}, nil
}

type seqIDs struct{ n int }

func (i *seqIDs) New() string {
	i.n++
	return "id-" + string(rune('0'+i.n))
}

func TestCommandValidationRejectsBeforeStore(t *testing.T) {
	ctx := t.Context()
	s, err := New(Options{
		Store:   panicStore{t: t},
		Blobs:   noopBlobs{},
		Sealer:  noopSealer{},
		Runtime: noopRuntime{},
		IDs:     &seqIDs{},
		Logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	c := Caller{App: "app", User: "u1"}
	b := Bridge{App: "app", User: "u1", InstallID: "i1", PluginID: "p1", PageID: "main", Version: "1.0.0"}

	cases := []struct {
		name string
		run  func() error
	}{
		{"AddSource", func() error { _, err := s.AddSource(ctx, plugin.Source{URL: "ftp://bad"}); return err }},
		{"RemoveSource", func() error { return s.RemoveSource(ctx, "") }},
		{"Sync", func() error { _, err := s.Sync(ctx, ""); return err }},
		{"AddRemote", func() error { _, err := s.AddRemote(ctx, "p1", "1.0.0", nil, false); return err }},
		{"Review", func() error { _, err := s.Review(ctx, "p1", "1.0.0", "bogus", ""); return err }},
		{"SetAppPlugin", func() error {
			_, err := s.SetAppPlugin(ctx, plugin.AppPlugin{App: "app", PluginID: "p1", Permissions: map[string]plugin.Permission{"bad tool": plugin.Allow}})
			return err
		}},
		{"Install", func() error { _, err := s.Install(ctx, InstallRequest{Caller: c}); return err }},
		{"UpdateInstall", func() error { _, err := s.UpdateInstall(ctx, UpdateRequest{Caller: c}); return err }},
		{"Uninstall", func() error { return s.Uninstall(ctx, UninstallRequest{Caller: c}) }},
		{"SetCredential/empty", func() error { return s.SetCredential(ctx, c, "i1", "api_key", "") }},
		{"SetCredential/too_large", func() error { return s.SetCredential(ctx, c, "i1", "api_key", strings.Repeat("x", (16<<10)+1)) }},
		{"DeleteCredential", func() error { return s.DeleteCredential(ctx, c, "", "api_key") }},
		{"StartAuthorization", func() error { _, err := s.StartAuthorization(ctx, c, "", ""); return err }},
		{"CompleteAuthorization", func() error { return s.CompleteAuthorization(ctx, c, "i1", "") }},
		{"Decide", func() error { _, err := s.Decide(ctx, c, "", true, ""); return err }},
		{"DecideForApp", func() error { _, err := s.DecideForApp(ctx, "app", "", true, "", "admin"); return err }},
		{"OpenPage", func() error { _, err := s.OpenPage(ctx, c, "i1", ""); return err }},
		{"BridgeCall", func() error { _, err := s.BridgeCall(ctx, b, "", nil); return err }},
		{"PublishEvent/empty_type", func() error { _, _, err := s.PublishEvent(ctx, AppEvent{App: "app"}); return err }},
		{"PublishEvent/wildcard", func() error {
			_, _, err := s.PublishEvent(ctx, AppEvent{App: "app", Type: "message.*"})
			return err
		}},
		{"PublishEvent/bad_json", func() error {
			_, _, err := s.PublishEvent(ctx, AppEvent{App: "app", Type: "message.created", Data: json.RawMessage("{")})
			return err
		}},
		{"DeliverHosted", func() error { return s.DeliverHosted(ctx, "", json.RawMessage(`{}`)) }},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.run(); err == nil {
				t.Fatalf("%s: expected validation error, got nil", tc.name)
			}
		})
	}
}

type fakeApprovalStore struct {
	Store
	approval  *plugin.Approval
	install   *plugin.Install
	txCommits int
	txRuns    int
	saveCount int
}

func (f *fakeApprovalStore) Tx(ctx context.Context, fn func(context.Context) error) error {
	f.txRuns++
	if err := fn(ctx); err != nil {
		return err
	}
	f.txCommits++
	return nil
}

func (f *fakeApprovalStore) Install(context.Context, string) (*plugin.Install, error) {
	if f.install == nil {
		return nil, plugin.ErrNotFound
	}
	return f.install, nil
}

func (f *fakeApprovalStore) LockCall(context.Context, ApprovalKey) error { return nil }

func (f *fakeApprovalStore) UndecidedApprovals(context.Context, string, string, time.Time) (int, error) {
	return 0, nil
}

func (f *fakeApprovalStore) FindApproval(context.Context, ApprovalKey) (*plugin.Approval, error) {
	if f.approval == nil {
		return nil, plugin.ErrNotFound
	}
	return f.approval, nil
}

func (f *fakeApprovalStore) LockApproval(context.Context, string) (*plugin.Approval, error) {
	if f.approval == nil {
		return nil, plugin.ErrNotFound
	}
	return f.approval, nil
}

func (f *fakeApprovalStore) SaveApproval(ctx context.Context, a *plugin.Approval) error {
	f.saveCount++
	f.approval = a
	writ.Track(ctx, a)
	return nil
}

func (f *fakeApprovalStore) ExpiredApprovals(context.Context, time.Time, int) ([]*plugin.Approval, error) {
	if f.approval != nil && f.approval.State == plugin.ApprovalPending {
		return []*plugin.Approval{f.approval}, nil
	}
	return nil, nil
}

func (f *fakeApprovalStore) StaleApprovals(context.Context, time.Time, int) ([]*plugin.Approval, error) {
	return nil, nil
}

type recordingNotifier struct {
	notices []Notice
}

func (n *recordingNotifier) Notify(_ context.Context, _ string, events ...Notice) error {
	n.notices = append(n.notices, events...)
	return nil
}

func TestClaimApprovalCommitsExpiryAndNotifies(t *testing.T) {
	ctx := t.Context()
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	ap := plugin.NewApproval("a1", plugin.Approval{
		App: "app", InstallID: "i1", PluginID: "demo", Tool: "wipe",
		Caller: "u1", Owner: "u1",
	}, json.RawMessage(`{}`), now.Add(-2*time.Hour), time.Hour)
	_ = ap.PullEvents() // clear initial requested event as if loaded from DB

	store := &fakeApprovalStore{
		approval: ap,
		install:  plugin.NewInstall("i1", "app", plugin.UserScope, "u1", "demo", "1.0.0", nil, true, "u1", now.Add(-3*time.Hour)),
	}
	notifier := &recordingNotifier{}
	s, err := New(Options{
		Store:    store,
		Blobs:    noopBlobs{},
		Sealer:   noopSealer{},
		Runtime:  noopRuntime{},
		Notifier: notifier,
		IDs:      &seqIDs{},
		Now:      func() time.Time { return now },
		Logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}

	got, err := s.Decide(ctx, Caller{App: "app", User: "u1"}, "a1", true, "")
	if !errors.Is(err, plugin.ErrDecided) || got == nil || got.State != plugin.ApprovalExpired {
		t.Fatalf("first decide: got=%+v err=%v", got, err)
	}
	if store.txCommits != 1 || store.saveCount != 1 {
		t.Fatalf("expected 1 committed save, got commits=%d saves=%d", store.txCommits, store.saveCount)
	}
	if len(notifier.notices) != 1 || notifier.notices[0].Type != NoticeApprovalDecided {
		t.Fatalf("expected 1 approval.decided notice, got %+v", notifier.notices)
	}

	// Second decision observes the expired row without rewriting or notifying again.
	got2, err := s.DecideForApp(ctx, "app", "a1", false, "", "admin")
	if !errors.Is(err, plugin.ErrDecided) || got2 == nil || got2.State != plugin.ApprovalExpired {
		t.Fatalf("second decide: got=%+v err=%v", got2, err)
	}
	if store.saveCount != 1 || len(notifier.notices) != 1 {
		t.Fatalf("second decide rewrote or re-notified: saves=%d notices=%d", store.saveCount, len(notifier.notices))
	}
}

func TestRequestAndExpireApprovalUseCommitPipeline(t *testing.T) {
	ctx := t.Context()
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	in := plugin.NewInstall("i1", "app", plugin.UserScope, "u1", "demo", "1.0.0", nil, true, "u1", now)
	store := &fakeApprovalStore{install: in}
	notifier := &recordingNotifier{}
	s, err := New(Options{
		Store:       store,
		Blobs:       noopBlobs{},
		Sealer:      noopSealer{},
		Runtime:     noopRuntime{},
		Notifier:    notifier,
		IDs:         &seqIDs{},
		ApprovalTTL: time.Minute,
		Now:         func() time.Time { return now },
		Logger:      slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}

	call, err := dock.NewCall("demo__echo", json.RawMessage(`{}`), principal(Caller{App: "app", User: "u1"}))
	if err != nil {
		t.Fatal(err)
	}
	ticket, err := (approvals{
		s:      s,
		byName: map[string]entry{"demo__echo": {served: served{install: in}, name: "demo__echo", tool: plugin.Tool{Name: "echo"}}},
	}).Request(ctx, call)
	if err != nil || ticket.ID == "" || ticket.State != dock.TicketPending {
		t.Fatalf("request approval: ticket=%+v err=%v", ticket, err)
	}
	if len(notifier.notices) != 1 || notifier.notices[0].Type != NoticeApprovalRequested {
		t.Fatalf("expected approval.requested notice, got %+v", notifier.notices)
	}

	// Advance clock past expiry and run ExpireApprovals.
	now = now.Add(2 * time.Minute)
	n, err := s.ExpireApprovals(ctx)
	if err != nil || n != 1 {
		t.Fatalf("expire approvals: n=%d err=%v", n, err)
	}
	if len(notifier.notices) != 2 || notifier.notices[1].Type != NoticeApprovalDecided {
		t.Fatalf("expected approval.decided notice, got %+v", notifier.notices)
	}
}

type cacheTestStore struct {
	Store
	failReview bool
	version    plugin.Version
}

func (c *cacheTestStore) Tx(ctx context.Context, fn func(context.Context) error) error {
	return fn(ctx)
}

func (c *cacheTestStore) SetReview(context.Context, string, string, plugin.Review, string) error {
	if c.failReview {
		return errors.New("write failed")
	}
	return nil
}

func (c *cacheTestStore) VersionStates(context.Context, string) ([]plugin.Version, error) {
	return []plugin.Version{c.version}, nil
}

func (c *cacheTestStore) Plugin(context.Context, string) (plugin.Plugin, error) {
	return plugin.Plugin{ID: "demo"}, nil
}

func (c *cacheTestStore) SavePlugin(context.Context, plugin.Plugin) error { return nil }

func (c *cacheTestStore) Version(context.Context, string, string) (plugin.Version, error) {
	return c.version, nil
}

func TestOnSuccessEvictsToolCacheOnlyAfterCommit(t *testing.T) {
	ctx := t.Context()
	store := &cacheTestStore{
		failReview: true,
		version:    plugin.Version{PluginID: "demo", Version: "1.0.0", Review: plugin.Approved, Manifest: &plugin.Manifest{ID: "demo", Name: "Demo"}},
	}
	s, err := New(Options{
		Store:   store,
		Blobs:   noopBlobs{},
		Sealer:  noopSealer{},
		Runtime: noopRuntime{},
		IDs:     &seqIDs{},
		Logger:  slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	key := "demo/i1/1.0.0"
	_, _ = s.tools.get(key, func() ([]plugin.Tool, error) { return []plugin.Tool{{Name: "echo"}}, nil })

	if _, err := s.Review(ctx, "demo", "1.0.0", plugin.Rejected, "bad"); err == nil {
		t.Fatal("expected review error")
	}
	if _, ok := s.tools.m[key]; !ok {
		t.Fatal("tool cache evicted despite failed transaction")
	}

	store.failReview = false
	if _, err := s.Review(ctx, "demo", "1.0.0", plugin.Rejected, "bad"); err != nil {
		t.Fatalf("review failed: %v", err)
	}
	if _, ok := s.tools.m[key]; ok {
		t.Fatal("tool cache not evicted after committed review")
	}
}

func TestRefusedClassification(t *testing.T) {
	for _, err := range []error{plugin.ErrNotFound, plugin.ErrForbidden, plugin.ErrDecided, plugin.Invalid("f", "bad")} {
		if !Refused(err) {
			t.Errorf("Refused(%v) = false, want true", err)
		}
	}
	for _, err := range []error{nil, plugin.ErrUnavailable, errors.New("boom")} {
		if Refused(err) {
			t.Errorf("Refused(%v) = true, want false", err)
		}
	}
}
