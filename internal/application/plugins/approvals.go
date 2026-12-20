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
	caller := c.Actor()
	raw, err := json.Marshal(call)
	if err != nil {
		return dock.Ticket{}, err
	}
	var out *plugin.Approval
	// The same call coming twice at once must open one approval: the call
	// is locked while it is looked up and opened.
	err = s.o.Store.Tx(ctx, func(ctx context.Context) error {
		if err := s.o.Store.LockCall(ctx, caller, a.endpoint, call.Digest); err != nil {
			return err
		}
		now := s.now()
		if prev, err := s.o.Store.FindApproval(ctx, caller, a.endpoint, call.Digest); err == nil && prev.Live(now, s.o.ApprovalReuse) {
			out = prev
			return nil
		} else if err != nil && !errors.Is(err, plugin.ErrNotFound) {
			return err
		}
		ap := plugin.NewApproval(s.o.IDs.New(), plugin.Approval{
			App: c.App, InstallID: e.install.ID(), PluginID: e.install.PluginID, Tool: e.tool.Name, Endpoint: a.endpoint,
			Call: raw, Digest: call.Digest, Caller: caller, Owner: e.install.Owner, Reason: call.Reason,
		}, json.RawMessage(call.Arguments), now, s.o.ApprovalTTL)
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

func (s *Service) decide(ctx context.Context, app, id string, approve bool, reason, by string, may func(context.Context, *plugin.Approval) bool) (*plugin.Approval, error) {
	var ap *plugin.Approval
	err := s.o.Store.Tx(ctx, func(ctx context.Context) error {
		var err error
		if ap, err = s.o.Store.LockApproval(ctx, id); err != nil {
			return err
		}
		if ap.App != app || !may(ctx, ap) {
			return plugin.ErrNotFound
		}
		var col writ.Collector
		cctx := writ.Collect(ctx, &col)
		beginErr := ap.Begin(approve, by, reason, s.now())
		if beginErr != nil && ap.State != plugin.ApprovalExpired {
			return beginErr
		}
		if err := s.o.Store.SaveApproval(cctx, ap); err != nil {
			return err
		}
		if err := s.notify(ctx, col.Take()...); err != nil {
			return err
		}
		return beginErr
	})
	if errors.Is(err, plugin.ErrDecided) && ap != nil && ap.State == plugin.ApprovalExpired {
		return ap, err
	}
	if err != nil {
		return nil, err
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

// execute runs an approved call as its caller, through the endpoint it
// came through, and returns its result as JSON.
func (s *Service) execute(ctx context.Context, ap *plugin.Approval) (json.RawMessage, bool) {
	var call dock.Call
	fail := func(msg string) (json.RawMessage, bool) {
		raw, _ := json.Marshal(dock.ErrorResult(msg))
		return raw, true
	}
	if err := json.Unmarshal(ap.Call, &call); err != nil {
		return fail("The approved call could not be read.")
	}
	c := callerOf(call.Principal)
	srv, err := s.Server(ctx, c, ap.Endpoint)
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
	result, _ := json.Marshal(dock.ErrorResult("The approved call did not finish. Ask again."))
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
				var col writ.Collector
				cctx := writ.Collect(ctx, &col)
				if ap.Begin(false, "", "", s.now()) == nil || ap.State != plugin.ApprovalExpired {
					return nil // not past its time after all; never deny here
				}
				if err := s.o.Store.SaveApproval(cctx, ap); err != nil {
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
