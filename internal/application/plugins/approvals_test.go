//go:build integration

package plugins_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/luminyra/berth/internal/adapter/blobs"
	"github.com/luminyra/berth/internal/adapter/ids"
	"github.com/luminyra/berth/internal/adapter/webhooks"
	"github.com/luminyra/berth/internal/application/plugins"
	"github.com/luminyra/berth/internal/domain/plugin"
	"github.com/luminyra/dock"
)

func (f *fixture) echoPolicy(t *testing.T, p plugin.Permission) {
	t.Helper()
	if err := f.store.SaveAppPlugin(t.Context(), plugin.AppPlugin{
		App: user.App, PluginID: "demo", Allowed: true, Permissions: map[string]plugin.Permission{"echo": p},
	}); err != nil {
		t.Fatal(err)
	}
}

// Ask through MCP so the digest and principal come from the actual server.
func (f *fixture) askEcho(t *testing.T, c plugins.Caller, endpoint string) string {
	t.Helper()
	srv, err := f.service.Server(t.Context(), c, endpoint)
	if err != nil {
		t.Error(err)
		return ""
	}
	name := "echo"
	if endpoint == "" {
		name = "demo__echo"
	}
	w := post(t, srv, toolCall(name, `{}`))
	var reply struct{ Result dock.Result }
	var pending struct{ Ticket string }
	if json.Unmarshal(w, &reply) != nil || len(reply.Result.Content) != 1 ||
		json.Unmarshal([]byte(reply.Result.Content[0].Text), &pending) != nil || pending.Ticket == "" {
		t.Errorf("expected an approval ticket, got %s", w)
	}
	return pending.Ticket
}

func toolCall(name, args string) string {
	return `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"` + name + `","arguments":` + args + `}}`
}

func post(t *testing.T, srv http.Handler, body string) []byte {
	t.Helper()
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "application/json, text/event-stream")
	w := httptest.NewRecorder()
	srv.ServeHTTP(w, r)
	return w.Body.Bytes()
}

func TestApprovalIdentity(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newFixture(t)
	f.add(t, "demo", "echo")
	f.echoPolicy(t, plugin.Ask)
	for _, org := range []string{"org1", "org2"} {
		if err := f.store.SaveInstall(ctx, plugin.NewInstall(org, user.App, plugin.OrgScope, org, "demo", "1.0.0", nil, true, "u2", time.Now())); err != nil {
			t.Fatal(err)
		}
	}
	c := plugins.Caller{App: user.App, User: "u2", Org: "org1", OrgRoles: []string{"admin"}}
	var tickets [4]string
	var wg sync.WaitGroup
	for i := range tickets {
		wg.Go(func() { tickets[i] = f.askEcho(t, c, "") })
	}
	wg.Wait()
	for _, id := range tickets {
		if id != tickets[0] || id == "" {
			t.Fatalf("same call returned different tickets: %q", tickets)
		}
	}
	other := c
	other.Org = "org2"
	if f.askEcho(t, other, "") == tickets[0] {
		t.Fatal("another organization received the first organization's pending approval")
	}
	if ap, err := f.service.Decide(ctx, c, tickets[0], true, ""); err != nil || ap.State != plugin.ApprovalDone {
		t.Fatalf("first decision: %+v, %v", ap, err)
	}
	// A personal install now shadows org2. Do not run its pending call
	// against the personal install, or reuse org1's completed result.
	page, err := f.service.Approvals(ctx, other, plugins.ApprovalQuery{State: plugin.ApprovalPending, Limit: 10})
	list := page.Items
	if err != nil || len(list) != 1 || list[0].InstallID != other.Org {
		t.Fatalf("org2 approvals: %+v, %v", list, err)
	}
	if err := f.store.SaveInstall(ctx, plugin.NewInstall("personal", c.App, plugin.UserScope, c.User, "demo", "1.0.0", nil, true, c.User, time.Now())); err != nil {
		t.Fatal(err)
	}
	if ap, err := f.service.Decide(ctx, other, list[0].ID(), true, ""); err != nil || ap.State != plugin.ApprovalFailed {
		t.Fatalf("shadowed install: %+v, %v", ap, err)
	}
	if id := f.askEcho(t, c, ""); id == list[0].ID() || id == tickets[0] {
		t.Fatal("personal install reused an organization ticket")
	}
	if got := f.runtime.calls.Load(); got != 1 {
		t.Fatalf("expected one execution, got %d", got)
	}
}

func TestApprovalRechecksAccess(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newFixture(t)
	f.add(t, "demo", "echo")
	f.echoPolicy(t, plugin.Ask)
	id := f.askEcho(t, user, "")
	f.echoPolicy(t, plugin.Deny)
	if ap, err := f.service.Decide(ctx, user, id, true, ""); err != nil || ap.State != plugin.ApprovalFailed {
		t.Fatalf("revoked tool: %+v, %v", ap, err)
	}
	f.echoPolicy(t, plugin.Ask)
	id = f.askEcho(t, user, "demo")
	in, err := f.store.Install(ctx, "i-demo")
	if err != nil {
		t.Fatal(err)
	}
	in.Apply(plugin.Change{Options: map[string]any{"scope": "changed"}}, user.User, time.Now())
	if err := f.store.SaveInstall(ctx, in); err != nil {
		t.Fatal(err)
	}
	next := f.askEcho(t, user, "demo")
	if next == id {
		t.Fatal("changed install reused the pending ticket")
	}
	if ap, err := f.service.DecideForApp(ctx, user.App, id, true, "", "admin"); err != nil || ap.State != plugin.ApprovalFailed {
		t.Fatalf("changed install: %+v, %v", ap, err)
	}
	if got := f.runtime.calls.Load(); got != 0 {
		t.Fatalf("revoked or changed tool ran %d times", got)
	}
	if ap, err := f.service.Decide(ctx, user, next, true, ""); err != nil || ap.State != plugin.ApprovalDone || f.runtime.calls.Load() != 1 {
		t.Fatalf("new decision: %+v, %v", ap, err)
	}
}

// A late decision expires the approval and queues its notice in one
// transaction, even though the caller receives ErrDecided.
func TestDecideExpiredApproval(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newFixture(t)
	f.add(t, "demo", "wipe")
	call, err := dock.NewCall("demo__wipe", nil, dock.Principal{Tenant: user.App, Subject: user.User, Attrs: map[string]string{"user": user.User}})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(call)
	if err != nil {
		t.Fatal(err)
	}
	ap := plugin.NewApproval("a1", plugin.Approval{
		App: user.App, InstallID: "i-demo", PluginID: "demo", Tool: "wipe",
		Call: raw, Digest: call.Digest, Caller: user.User, Owner: user.User,
	}, call.Arguments, time.Now().Add(-2*time.Hour), time.Hour)
	if err := f.store.SaveApproval(ctx, ap); err != nil {
		t.Fatal(err)
	}

	got, err := f.service.Decide(ctx, user, ap.ID(), true, "")
	if !errors.Is(err, plugin.ErrDecided) || got == nil || got.State != plugin.ApprovalExpired {
		t.Fatalf("late decision: %+v, %v", got, err)
	}
	saved, err := f.store.Approval(ctx, ap.ID())
	if err != nil || saved.State != plugin.ApprovalExpired || saved.DecidedAt.IsZero() {
		t.Fatalf("persisted approval: %+v, %v", saved, err)
	}
	got, err = f.service.DecideForApp(ctx, user.App, ap.ID(), false, "", "")
	if !errors.Is(err, plugin.ErrDecided) || got == nil || got.State != plugin.ApprovalExpired {
		t.Fatalf("second decision: %+v, %v", got, err)
	}
	again, err := f.store.Approval(ctx, ap.ID())
	if err != nil || again.Version() != saved.Version() {
		t.Fatalf("second decision rewrote approval: %+v, %v", again, err)
	}
	if n := f.runtime.calls.Load(); n != 0 {
		t.Errorf("expired tool ran %d times", n)
	}
	if n, err := f.queue.Purge(ctx, "app:"+user.App); err != nil || n != 1 {
		t.Errorf("queued %d notices, %v; want one", n, err)
	}
}

func TestMachineCancelApproval(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newFixture(t)
	f.add(t, "demo", "echo")
	f.echoPolicy(t, plugin.Ask)
	c := user
	c.Agent = "machine"
	id := f.askEcho(t, c, "")
	for _, other := range []plugins.Caller{
		user,
		{App: c.App, User: c.User, Agent: "another"},
		{App: c.App, User: "another", Agent: c.Agent},
		{App: "another", User: c.User, Agent: c.Agent},
	} {
		if _, err := f.service.CancelApproval(ctx, other, id); !errors.Is(err, plugin.ErrNotFound) {
			t.Fatalf("unexpected access for %+v: %v", other, err)
		}
	}
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			r, err := f.service.CancelApproval(ctx, c, id)
			if err != nil || r.State != plugin.ApprovalCancelled || r.Tool != "demo__echo" || r.Result != nil {
				t.Errorf("withdrawal: %+v, %v", r, err)
			}
		})
	}
	wg.Wait()
	if _, err := f.service.Decide(ctx, user, id, true, ""); !errors.Is(err, plugin.ErrDecided) {
		t.Fatalf("late approval: %v", err)
	}
	if _, err := f.service.DecideForApp(ctx, c.App, id, true, "", "app"); !errors.Is(err, plugin.ErrDecided) {
		t.Fatalf("late app approval: %v", err)
	}
	if r, err := f.service.Receipt(ctx, c, id); err != nil || r.State != plugin.ApprovalCancelled {
		t.Fatalf("receipt: %+v, %v", r, err)
	}
	if n, err := f.queue.Purge(ctx, "app:"+user.App); err != nil || n != 2 {
		t.Fatalf("queued %d notices, %v; want one request and one withdrawal", n, err)
	}
	if got := f.runtime.calls.Load(); got != 0 {
		t.Fatalf("withdrew but ran %d times", got)
	}
	next := f.askEcho(t, c, "")
	if next == id {
		t.Fatal("fresh call reused a withdrawn ticket")
	}
	if _, err := f.service.Decide(ctx, user, next, true, ""); err != nil || f.runtime.calls.Load() != 1 {
		t.Fatalf("fresh call: %v", err)
	}
	if _, err := f.service.CancelApproval(ctx, c, next); !errors.Is(err, plugin.ErrDecided) {
		t.Fatalf("late cancellation: %v", err)
	}
	if _, err := f.service.CancelApproval(ctx, c, f.askEcho(t, c, "demo")); !errors.Is(err, plugin.ErrNotFound) {
		t.Fatalf("withdrew a non-aggregate ticket: %v", err)
	}
}

// A withdrawn approval was kept and told to the app like any other, so
// withdrawing makes no room for another before it would have expired.
func TestWithdrawnApprovalsCount(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newFixture(t)
	f.add(t, "demo", "echo")
	f.echoPolicy(t, plugin.Ask)
	now := time.Now()
	service, err := plugins.New(plugins.Options{
		Store: f.store, Blobs: blobs.Dir(t.TempDir()), Sealer: noSeal{}, Runtime: &f.runtime, IDs: ids.V7{}, Notifier: webhooks.Queue{Q: f.queue}, MaxPending: 3,
		Apps: map[string]plugins.AppPolicy{"app": {Open: true}}, Logger: slog.New(slog.DiscardHandler), Now: func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	agent := user
	agent.Agent = "machine"
	// ask makes the n-th call, and withdraws it if it waits.
	ask := func(c plugins.Caller, n int) string {
		t.Helper()
		srv, err := service.Server(ctx, c, "")
		if err != nil {
			t.Fatal(err)
		}
		out := string(post(t, srv, toolCall("demo__echo", fmt.Sprintf(`{"n":%d}`, n))))
		page, err := service.Approvals(ctx, user, plugins.ApprovalQuery{CallerID: c.Agent, State: plugin.ApprovalPending})
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range page.Items {
			if _, err := service.CancelApproval(ctx, c, a.ID()); err != nil {
				t.Fatal(err)
			}
		}
		return out
	}
	for n := range 3 {
		if out := ask(agent, n); !strings.Contains(out, "pending_approval") {
			t.Fatalf("call %d: %s", n, out)
		}
	}
	// Neither another call nor a withdrawn one made again opens an approval.
	for _, n := range []int{0, 3} {
		if out := ask(agent, n); !strings.Contains(out, "Too many calls wait for approval or were withdrawn") {
			t.Fatalf("call %d past the bound: %s", n, out)
		}
	}
	if n, err := f.queue.Purge(ctx, "app:"+user.App); err != nil || n != 6 {
		t.Fatalf("queued %d notices, %v; want a request and a withdrawal of 3 calls", n, err)
	}
	other := agent
	other.Agent = "another"
	if out := ask(other, 3); !strings.Contains(out, "pending_approval") {
		t.Fatalf("another caller: %s", out)
	}
	now = now.Add(25 * time.Hour) // the withdrawn ones would have expired
	if out := ask(agent, 3); !strings.Contains(out, "pending_approval") {
		t.Fatalf("after the withdrawn ones expired: %s", out)
	}
}

func TestCancelApprovalRacesDecision(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newFixture(t)
	f.add(t, "demo", "echo")
	f.echoPolicy(t, plugin.Ask)
	c := user
	c.Agent = "machine"
	id := f.askEcho(t, c, "")
	var withdraw, decide error
	var wg sync.WaitGroup
	wg.Go(func() { _, withdraw = f.service.CancelApproval(ctx, c, id) })
	wg.Go(func() { _, decide = f.service.Decide(ctx, user, id, true, "") })
	wg.Wait()
	r, err := f.service.Receipt(ctx, c, id)
	if err != nil {
		t.Fatal(err)
	}
	calls := f.runtime.calls.Load()
	switch {
	case withdraw == nil && errors.Is(decide, plugin.ErrDecided) && r.State == plugin.ApprovalCancelled && calls == 0:
	case decide == nil && errors.Is(withdraw, plugin.ErrDecided) && r.State == plugin.ApprovalDone && calls == 1:
	default:
		t.Fatalf("withdrawal %v, decision %v, receipt %+v, executions %d", withdraw, decide, r, calls)
	}
}

// Personal and managed organization records share a page boundary, even when
// they have identical timestamps. Filtering must happen before the limit.
func TestApprovalPages(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.add(t, "demo", "echo")
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)
	put := func(id, app, owner, caller string, stamp time.Time, state plugin.ApprovalState) {
		t.Helper()
		ap := plugin.NewApproval(id, plugin.Approval{App: app, InstallID: "i-demo", InstallRevision: 1, PluginID: "demo", Tool: "echo", Owner: owner, Caller: caller, Call: json.RawMessage(`{}`)}, json.RawMessage(`{}`), stamp, time.Hour)
		ap.State = state
		if err := f.store.SaveApproval(ctx, ap); err != nil {
			t.Fatal(err)
		}
	}
	var expected []string
	for i := range 105 {
		id := fmt.Sprintf("item-%03d", i)
		owner := "u1"
		if i%2 == 1 {
			owner = "org"
		}
		caller := "usual"
		if i < 2 {
			caller = "needle"
		}
		state := plugin.ApprovalPending
		if i == 0 {
			state = plugin.ApprovalDenied
		}
		put(id, "app", owner, caller, now, state)
		expected = append(expected, id)
	}
	slices.Reverse(expected)
	put("other-owner", "app", "u2", "needle", now, plugin.ApprovalDenied)
	put("other-app", "different", "u1", "needle", now, plugin.ApprovalDenied)
	c := plugins.Caller{App: "app", User: "u1", Org: "org", OrgRoles: []string{"admin"}}
	first, err := f.service.Approvals(ctx, c, plugins.ApprovalQuery{Limit: 100})
	if err != nil || len(first.Items) != 100 || first.Next == "" {
		t.Fatalf("first: %d entries, cursor %t, err %v", len(first.Items), first.Next != "", err)
	}
	put("fresh", "app", "u1", "usual", now.Add(time.Minute), plugin.ApprovalPending)
	last, err := f.service.Approvals(ctx, c, plugins.ApprovalQuery{Limit: 100, Cursor: first.Next})
	if err != nil || last.Next != "" {
		t.Fatalf("last cursor %q err %v", last.Next, err)
	}
	var got []string
	for _, x := range append(first.Items, last.Items...) {
		got = append(got, x.ID())
	}
	if !slices.Equal(got, expected) {
		t.Fatalf("wrong page sequence: %v", got)
	}
	q := plugins.ApprovalQuery{CallerID: "needle", State: plugin.ApprovalDenied, Limit: 1}
	match, err := f.service.Approvals(ctx, c, q)
	if err != nil || len(match.Items) != 1 || match.Items[0].ID() != "item-000" || match.Next != "" {
		t.Fatalf("filtered: %+v %v", match, err)
	}
	appPage, err := f.service.AppApprovals(ctx, "app", q)
	if err != nil || len(appPage.Items) != 1 || appPage.Items[0].ID() != "other-owner" || appPage.Next == "" {
		t.Fatalf("admin filter: %+v %v", appPage, err)
	}
	q.Cursor = appPage.Next
	appPage, err = f.service.AppApprovals(ctx, "app", q)
	if err != nil || len(appPage.Items) != 1 || appPage.Items[0].ID() != "item-000" || appPage.Next != "" {
		t.Fatalf("admin last: %+v %v", appPage, err)
	}
	if _, err := f.service.Approvals(ctx, c, q); !errors.Is(err, plugin.ErrInvalid) {
		t.Fatalf("reused app cursor: %v", err)
	}
	q.Cursor = first.Next
	if _, err := f.service.Approvals(ctx, c, q); !errors.Is(err, plugin.ErrInvalid) {
		t.Fatalf("changed filter: %v", err)
	}
	c.OrgRoles = nil
	if _, err := f.service.Approvals(ctx, c, plugins.ApprovalQuery{Cursor: first.Next}); !errors.Is(err, plugin.ErrInvalid) {
		t.Fatalf("changed scope: %v", err)
	}
	if _, err := f.service.Approvals(ctx, c, plugins.ApprovalQuery{Cursor: "invalid"}); !errors.Is(err, plugin.ErrInvalid) {
		t.Fatalf("malformed cursor: %v", err)
	}
}

// budget admits a number of calls.
type budget struct{ left atomic.Int64 }

func (b *budget) Allow(context.Context, string, string) error {
	if b.left.Add(-1) < 0 {
		return plugin.ErrRateLimited
	}
	return nil
}

type auditLog struct {
	mu     sync.Mutex
	events []plugins.AuditEvent
}

func (a *auditLog) Record(_ context.Context, e plugins.AuditEvent) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.events = append(a.events, e)
	return nil
}

func TestCallsThatWaitAreBounded(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newFixture(t)
	f.add(t, "demo", "echo")
	f.echoPolicy(t, plugin.Ask)
	limit, log, now := &budget{}, &auditLog{}, time.Now()
	service, err := plugins.New(plugins.Options{
		Store: f.store, Blobs: blobs.Dir(t.TempDir()), Sealer: noSeal{}, Runtime: &f.runtime, IDs: ids.V7{}, Limits: limit, Audit: log, MaxPending: 3,
		Apps: map[string]plugins.AppPolicy{"app": {Open: true}}, Logger: slog.New(slog.DiscardHandler), Now: func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	srv, err := service.Server(ctx, user, "demo")
	if err != nil {
		t.Fatal(err)
	}
	kept := func() int {
		t.Helper()
		page, err := service.Approvals(ctx, user, plugins.ApprovalQuery{Limit: 200})
		if err != nil {
			t.Fatal(err)
		}
		return len(page.Items)
	}
	batch := func(name string, n int) string {
		calls := make([]string, n)
		for i := range calls {
			calls[i] = toolCall(name, fmt.Sprintf(`{"n":%d}`, i))
		}
		return "[" + strings.Join(calls, ",") + "]"
	}

	// Each call of a batch counts, though none runs.
	limit.left.Store(2)
	post(t, srv, batch("echo", 20))
	if n := kept(); n != 2 || len(log.events) != 2 {
		t.Fatalf("%d approvals and %d audit records within a rate of 2", n, len(log.events))
	}
	// So does each call of a tool that does not exist.
	limit.left.Store(2)
	post(t, srv, batch("missing", 20))
	if len(log.events) != 4 {
		t.Fatalf("%d audit records of unknown tools within a rate of 2", len(log.events)-2)
	}
	// Within the rate, a caller has only so many approvals waiting, but
	// still finds those it has.
	limit.left.Store(1000)
	post(t, srv, batch("echo", 20))
	if n := kept(); n != 3 {
		t.Fatalf("%d approvals wait, want 3", n)
	}
	if out := post(t, srv, toolCall("echo", `{"n":99}`)); !strings.Contains(string(out), "Too many calls wait for approval") {
		t.Fatalf("one more: %s", out)
	}
	now = now.Add(25 * time.Hour) // the others expired
	if out := post(t, srv, toolCall("echo", `{"text":"`+strings.Repeat("x", 256<<10)+`"}`)); !strings.Contains(string(out), "too long to approve") {
		t.Fatalf("long arguments: %.200s", out)
	}
	if out := post(t, srv, toolCall("echo", `{"n":99}`)); !strings.Contains(string(out), "pending_approval") {
		t.Fatalf("after the others expired: %s", out)
	}

	// Escaped or not, what could mislead the approver opens no approval.
	if out := post(t, srv, toolCall("echo", `{"file":"a\u202egnp.exe"}`)); !strings.Contains(string(out), "U+202E") || kept() != 4 {
		t.Fatalf("misleading arguments: %s", out)
	}

	// Ended approvals are forgotten in the end, waiting ones are not.
	if _, err := service.ExpireApprovals(ctx); err != nil {
		t.Fatal(err)
	}
	if n, err := service.PruneApprovals(ctx); err != nil || n != 0 {
		t.Fatalf("pruned %d fresh approvals, %v", n, err)
	}
	now = now.Add(91 * 24 * time.Hour)
	if n, err := service.PruneApprovals(ctx); err != nil || n != 3 {
		t.Fatalf("pruned %d approvals, %v", n, err)
	}
	if n := kept(); n != 1 {
		t.Fatalf("%d approvals left", n)
	}
}
