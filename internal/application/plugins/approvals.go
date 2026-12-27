package plugins

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/luminyra/berth/internal/domain/plugin"
	"github.com/luminyra/dock"
	"github.com/luminyra/errs"
	"github.com/luminyra/writ"
)

// approvals is dock's approval store for one endpoint of one caller. An
// agent that repeats a call gets the same approval back, and its result
// once it ran.
type approvals struct {
	s        *Service
	endpoint string
	byName   map[string]entry
}

func (a approvals) Request(ctx context.Context, call dock.Call) (dock.Ticket, error) {
	s := a.s
	e, ok := a.byName[call.Tool]
	if !ok {
		return dock.Ticket{}, errs.Wrap(plugin.ErrNotFound, "no tool "+call.Tool)
	}
	c := callerOf(call.Principal)
	key := ApprovalKey{
		App: c.App, InstallID: e.install.ID(), InstallRevision: e.install.Root.Version(),
		Caller: c.Actor(), Endpoint: a.endpoint, Digest: call.Digest,
	}
	raw, err := json.Marshal(call)
	if err != nil {
		return dock.Ticket{}, err
	}
	var out *plugin.Approval
	// The same call coming twice at once must open one approval: the call
	// is locked while it is looked up and opened.
	err = s.o.Store.Tx(ctx, func(ctx context.Context) error {
		if err := s.o.Store.LockCall(ctx, key); err != nil {
			return err
		}
		now := s.now()
		if prev, err := s.o.Store.FindApproval(ctx, key); err == nil && prev.Live(now, s.o.ApprovalReuse) {
			out = prev
			return nil
		} else if err != nil && !errors.Is(err, plugin.ErrNotFound) {
			return err
		}
		ap := plugin.NewApproval(s.o.IDs.New(), plugin.Approval{
			App: key.App, InstallID: key.InstallID, InstallRevision: key.InstallRevision,
			PluginID: e.install.PluginID, Tool: e.tool.Name, Endpoint: key.Endpoint,
			Call: raw, Digest: key.Digest, Caller: key.Caller, Owner: e.install.Owner, Reason: call.Reason,
		}, call.Arguments, now, s.o.ApprovalTTL)
		var col writ.Collector
		if err := s.o.Store.SaveApproval(writ.Collect(ctx, &col), ap); err != nil {
			return err
		}
		out = ap
		return s.notify(ctx, col.Take()...)
	})
	if err != nil {
		return dock.Ticket{}, err
	}
	return ticket(out), nil
}

// ticket is how dock sees an approval.
func ticket(a *plugin.Approval) dock.Ticket {
	t := dock.Ticket{ID: a.ID(), Reason: a.Reason}
	switch a.State {
	case plugin.ApprovalPending, plugin.ApprovalRunning:
		t.State = dock.TicketPending
	case plugin.ApprovalDone, plugin.ApprovalFailed:
		t.State = dock.TicketDone
		if len(a.Result) > 0 {
			var r dock.Result
			if json.Unmarshal(a.Result, &r) == nil {
				t.Result = &r
			}
		}
	default:
		t.State = dock.TicketDenied
		if t.Reason == "" {
			t.Reason = "The approval " + string(a.State) + "."
		}
	}
	return t
}

// Approvals lists approvals the caller may decide: their own installs',
// and their organization's when they administer it.
func (s *Service) Approvals(ctx context.Context, c Caller, state plugin.ApprovalState, limit int) ([]*plugin.Approval, error) {
	if c.Agent != "" || c.User == "" {
		return nil, errs.Wrap(plugin.ErrForbidden, "agents decide no approvals")
	}
	limit = clampLimit(limit)
	out, err := s.o.Store.Approvals(ctx, ApprovalFilter{App: c.App, Owner: c.User, State: state, Limit: limit})
	if err != nil {
		return nil, err
	}
	if c.OrgAdmin(c.Org) {
		org, err := s.o.Store.Approvals(ctx, ApprovalFilter{App: c.App, Owner: c.Org, State: state, Limit: limit})
		if err != nil {
			return nil, err
		}
		out = append(out, org...)
		slices.SortFunc(out, func(a, b *plugin.Approval) int { return b.CreatedAt.Compare(a.CreatedAt) })
		if len(out) > limit {
			out = out[:limit]
		}
	}
	return out, nil
}

// AppApprovals lists an app's approvals, for its backend.
func (s *Service) AppApprovals(ctx context.Context, app string, f ApprovalFilter) ([]*plugin.Approval, error) {
	f.App, f.Limit = app, clampLimit(f.Limit)
	return s.o.Store.Approvals(ctx, f)
}

func clampLimit(n int) int {
	if n <= 0 || n > 200 {
		return 100
	}
	return n
}

// Decide approves or denies an approval as the caller, who owns it or
// administers the organization that does. An approved call runs at once,
// as its caller, and its result is kept for the caller's next ask.
func (s *Service) Decide(ctx context.Context, c Caller, id string, approve bool, reason string) (*plugin.Approval, error) {
	if c.Agent != "" || c.User == "" {
		return nil, errs.Wrap(plugin.ErrForbidden, "agents decide no approvals")
	}
	return s.decide(ctx, c.App, id, approve, reason, c.User, func(ctx context.Context, a *plugin.Approval) bool {
		in, err := s.o.Store.Install(ctx, a.InstallID)
		if err != nil {
			return false
		}
		return in.Scope == plugin.UserScope && in.Owner == c.User || in.Scope == plugin.OrgScope && c.OrgAdmin(in.Owner)
	})
}

// DecideForApp decides an approval for an app's backend, which says who
// decided.
func (s *Service) DecideForApp(ctx context.Context, app, id string, approve bool, reason, decidedBy string) (*plugin.Approval, error) {
	return s.decide(ctx, app, id, approve, reason, cmpOr(decidedBy, "app"), func(context.Context, *plugin.Approval) bool { return true })
}

// finishTimeout bounds keeping an approved run's result, which must be
// kept even when the decider has gone.
const finishTimeout = 15 * time.Second

// staleRunning is how long an approved run may stay running before the
// periodic job fails it: far longer than a request may take.
const staleRunning = 10 * time.Minute

// claimApproval serializes human decisions and machine withdrawals on the
// same row. Commit an expiry and its notice before rejecting a late claim.
func (s *Service) claimApproval(ctx context.Context, app, id string, may func(context.Context, *plugin.Approval) bool, claim func(*plugin.Approval) error) (*plugin.Approval, error) {
	var ap *plugin.Approval
	var alreadyDecided bool
	err := s.o.Store.Tx(ctx, func(ctx context.Context) error {
		var err error
		if ap, err = s.o.Store.LockApproval(ctx, id); err != nil {
			return err
		}
		if ap.App != app || !may(ctx, ap) {
			return plugin.ErrNotFound
		}
		alreadyDecided = ap.State != plugin.ApprovalPending
		if alreadyDecided {
			return nil // do not write it twice
		}
		var col writ.Collector
		cctx := writ.Collect(ctx, &col)
		if err := claim(ap); err != nil && ap.State != plugin.ApprovalExpired {
			return err
		}
		if err := s.o.Store.SaveApproval(cctx, ap); err != nil {
			return err
		}
		return s.notify(ctx, col.Take()...)
	})
	if err != nil {
		return nil, err
	}
	if alreadyDecided || ap.State == plugin.ApprovalExpired {
		return ap, plugin.ErrDecided
	}
	return ap, nil
}

func (s *Service) decide(ctx context.Context, app, id string, approve bool, reason, by string, may func(context.Context, *plugin.Approval) bool) (*plugin.Approval, error) {
	ap, err := s.claimApproval(ctx, app, id, may, func(a *plugin.Approval) error {
		return a.Begin(approve, by, reason, s.now())
	})
	if err != nil {
		return ap, err
	}
	s.audit(ctx, AuditEvent{App: app, ActorKind: "user", ActorID: by, Action: "approval.decide", Resource: "approval",
		ResourceID: ap.ID(), Outcome: "success", Attrs: map[string]any{"approve": approve, "tool": ap.Tool, "plugin": ap.PluginID}})
	if !approve {
		return ap, nil
	}
	result, failed := s.execute(ctx, ap)
	// The decider may have gone, or its deadline passed, while the call
	// ran: the result is kept regardless, or the approval would stay
	// running and the app never hear how it ended.
	fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), finishTimeout)
	defer cancel()
	err = s.o.Store.Tx(fctx, func(ctx context.Context) error {
		var col writ.Collector
		cctx := writ.Collect(ctx, &col)
		ap.Finish(result, failed, s.now())
		if err := s.o.Store.SaveApproval(cctx, ap); err != nil {
			return err
		}
		return s.notify(ctx, col.Take()...)
	})
	return ap, err
}

// approvalEntry checks the original install against what this caller may
// use now. A new personal install must never take over an organization's
// pending call, even when it offers a tool of the same name.
func (s *Service) approvalEntry(ctx context.Context, c Caller, a *plugin.Approval) (entry, error) {
	if a.InstallRevision == 0 || a.App != c.App || a.Caller != c.Actor() || (a.Endpoint != "" && a.Endpoint != a.PluginID) {
		return entry{}, plugin.ErrNotFound
	}
	entries, err := s.entries(ctx, c, a.PluginID)
	if err != nil {
		return entry{}, err
	}
	for _, e := range entries {
		if e.install.ID() != a.InstallID || e.install.Root.Version() != a.InstallRevision || e.tool.Name != a.Tool {
			continue
		}
		if s.permission(c, e) == plugin.Deny {
			return entry{}, plugin.ErrNotFound
		}
		if a.Endpoint == "" {
			e.name = plugin.Qualified(a.PluginID, a.Tool)
		}
		return e, nil
	}
	return entry{}, plugin.ErrNotFound
}

// execute runs an approved call as its caller, through the endpoint it
// came through, and returns its result as JSON.
func (s *Service) execute(ctx context.Context, ap *plugin.Approval) (json.RawMessage, bool) {
	var call dock.Call
	fail := func(msg string) (json.RawMessage, bool) {
		raw, err := json.Marshal(dock.ErrorResult(msg))
		if err != nil {
			s.o.Logger.ErrorContext(ctx, "could not encode approval failure", "error", err)
			return nil, true
		}
		return raw, true
	}
	if err := json.Unmarshal(ap.Call, &call); err != nil {
		return fail("The approved call could not be read.")
	}
	c := callerOf(call.Principal)
	// dock.Execute skips authorization. Bind the server to the single
	// rechecked entry so no later lookup can switch the target.
	e, err := s.approvalEntry(ctx, c, ap)
	if err != nil || call.Tool != e.name || call.Digest != ap.Digest {
		return fail("The approved tool is no longer available. Ask again.")
	}
	srv, err := s.serverFor(ctx, c, ap.Endpoint, []entry{e})
	if err != nil {
		return fail("The plugin's tools could not be loaded: " + publicOr(err, "internal error"))
	}
	res, err := srv.Execute(ctx, call)
	if err != nil {
		return fail("The call could not run: " + publicOr(err, "the tool is no longer available"))
	}
	raw, err := json.Marshal(res)
	if err != nil {
		return fail("The result could not be kept.")
	}
	return raw, res.IsError
}

func publicOr(err error, fallback string) string {
	if msg, ok := errs.Public.Outer(err); ok {
		return msg
	}
	return fallback
}

// ExpireApprovals expires pending approvals past their time, fails
// approved runs that never finished, and tells the apps, for the periodic
// job. It returns how many it ended.
func (s *Service) ExpireApprovals(ctx context.Context) (int, error) {
	n, err := s.expirePending(ctx)
	if err != nil {
		return n, err
	}
	m, err := s.abandonStale(ctx)
	return n + m, err
}

// abandonStale fails approved runs left running, such as by a replica
// that stopped midway.
func (s *Service) abandonStale(ctx context.Context) (int, error) {
	n := 0
	result, err := json.Marshal(dock.ErrorResult("The approved call did not finish. Ask again."))
	if err != nil {
		return 0, err
	}
	for {
		batch, err := s.o.Store.StaleApprovals(ctx, s.now().Add(-staleRunning), 100)
		if err != nil || len(batch) == 0 {
			return n, err
		}
		before := n
		for _, a := range batch {
			abandoned := false
			err := s.o.Store.Tx(ctx, func(ctx context.Context) error {
				ap, err := s.o.Store.LockApproval(ctx, a.ID())
				if err != nil {
					return err
				}
				if ap.State != plugin.ApprovalRunning || ap.DecidedAt.After(s.now().Add(-staleRunning)) {
					return nil // finished meanwhile
				}
				var col writ.Collector
				if err := ap.Abandon(result, s.now()); err != nil {
					return err
				}
				if err := s.o.Store.SaveApproval(writ.Collect(ctx, &col), ap); err != nil {
					return err
				}
				abandoned = true
				return s.notify(ctx, col.Take()...)
			})
			if err != nil {
				return n, err
			}
			if abandoned {
				n++
			}
		}
		if len(batch) < 100 || n == before {
			return n, nil
		}
	}
}

func (s *Service) expirePending(ctx context.Context) (int, error) {
	n := 0
	for {
		batch, err := s.o.Store.ExpiredApprovals(ctx, s.now(), 100)
		if err != nil || len(batch) == 0 {
			return n, err
		}
		before := n
		for _, a := range batch {
			expired := false
			err := s.o.Store.Tx(ctx, func(ctx context.Context) error {
				ap, err := s.o.Store.LockApproval(ctx, a.ID())
				if err != nil {
					return err
				}
				if ap.State != plugin.ApprovalPending {
					return nil // decided or expired while waiting for the lock
				}
				if ap.Begin(false, "", "", s.now()) == nil || ap.State != plugin.ApprovalExpired {
					return nil // not past its time after all; never deny here
				}
				var col writ.Collector
				if err := s.o.Store.SaveApproval(writ.Collect(ctx, &col), ap); err != nil {
					return err
				}
				expired = true
				return s.notify(ctx, col.Take()...)
			})
			if err != nil {
				return n, err
			}
			if expired {
				n++
			}
		}
		if len(batch) < 100 || n == before {
			return n, nil
		}
	}
}

// Receipt contains only the outcome of the machine's own aggregate MCP
// call. The caller cannot list requests, see other arguments or decide.
type Receipt struct {
	Tool   string               `json:"tool"`
	State  plugin.ApprovalState `json:"state"`
	Result json.RawMessage      `json:"result,omitempty"`
}

func (s *Service) Receipt(ctx context.Context, c Caller, id string) (Receipt, error) {
	if c.Agent == "" || id == "" {
		return Receipt{}, plugin.ErrNotFound
	}
	a, err := s.o.Store.Approval(ctx, id)
	if err != nil {
		return Receipt{}, err
	}
	if !s.ownsTicket(c, a) {
		return Receipt{}, plugin.ErrNotFound
	}
	reply := receiptOf(a)
	if a.State == plugin.ApprovalPending && !s.now().Before(a.ExpiresAt) {
		reply.State = plugin.ApprovalExpired
	}
	if a.State != plugin.ApprovalDone && a.State != plugin.ApprovalFailed {
		return reply, nil
	}
	// Check access again before releasing a stored result after revocation.
	if _, err := s.approvalEntry(ctx, c, a); err != nil {
		return Receipt{}, err
	}
	reply.Result = a.Result
	return reply, nil
}

func (s *Service) ownsTicket(c Caller, a *plugin.Approval) bool {
	return c.Agent != "" && a.App == c.App && a.Caller == c.Agent && a.Endpoint == "" &&
		slices.ContainsFunc(s.owners(c), func(o Owner) bool { return o.ID == a.Owner })
}

func receiptOf(a *plugin.Approval) Receipt {
	return Receipt{Tool: plugin.Qualified(a.PluginID, a.Tool), State: a.State}
}

// CancelApproval withdraws only the caller's own pending aggregate MCP call.
// A retry observes the same cancellation without another notice or audit.
func (s *Service) CancelApproval(ctx context.Context, c Caller, id string) (Receipt, error) {
	if c.Agent == "" || id == "" {
		return Receipt{}, plugin.ErrNotFound
	}
	a, err := s.claimApproval(ctx, c.App, id, func(_ context.Context, a *plugin.Approval) bool {
		return s.ownsTicket(c, a)
	}, func(a *plugin.Approval) error {
		return a.Cancel(s.now())
	})
	if errors.Is(err, plugin.ErrDecided) && a != nil && a.State == plugin.ApprovalCancelled {
		return receiptOf(a), nil
	}
	if err != nil {
		return Receipt{}, err
	}
	s.audit(ctx, AuditEvent{App: c.App, ActorKind: actorKind(c), ActorID: c.Agent, OnBehalfOf: c.User,
		Action: "approval.cancel", Resource: "approval", ResourceID: id, Outcome: "success",
		Attrs: map[string]any{"tool": a.Tool, "plugin": a.PluginID}})
	return receiptOf(a), nil
}
