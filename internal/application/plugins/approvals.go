package plugins

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/luminyra/berth/internal/domain/plugin"
	"github.com/luminyra/dock"
	"github.com/luminyra/errs"
	"github.com/luminyra/veto"
)

// DecideApprovalRequest approves or denies a pending approval as a user or org admin.
type DecideApprovalRequest struct {
	Caller     Caller
	ApprovalID string
	Approve    bool
	Reason     string
}

// Validate checks the request.
func (r DecideApprovalRequest) Validate() error {
	return veto.Field("approval_id", r.ApprovalID, veto.Required)
}

// DecideAppApprovalRequest approves or denies a pending approval as an app backend.
type DecideAppApprovalRequest struct {
	App        string
	ApprovalID string
	Approve    bool
	Reason     string
	DecidedBy  string
}

// Validate checks the request.
func (r DecideAppApprovalRequest) Validate() error {
	return veto.Field("approval_id", r.ApprovalID, veto.Required)
}

// CancelApprovalRequest withdraws a machine's own pending aggregate MCP approval.
type CancelApprovalRequest struct {
	Caller     Caller
	ApprovalID string
}

// ExpireApprovalsRequest expires overdue pending approvals and abandons stale runs.
type ExpireApprovalsRequest struct{}

// PruneApprovalsRequest forgets approvals that ended long ago.
type PruneApprovalsRequest struct{}

type requestApprovalCmd struct {
	key  ApprovalKey
	e    entry
	call dock.Call
	raw  json.RawMessage
}

type claimApprovalCmd struct {
	app   string
	id    string
	may   func(context.Context, *plugin.Approval) bool
	claim func(*plugin.Approval) error
}

type claimOutcome struct {
	approval *plugin.Approval
	err      error
}

func (o claimOutcome) outcomeErr() error { return o.err }

type finishApprovalCmd struct {
	approval *plugin.Approval
	result   json.RawMessage
	failed   bool
}

type expireApprovalCmd struct {
	id string
}

type abandonApprovalCmd struct {
	id     string
	result json.RawMessage
}

// approvals is dock's approval store for one endpoint of one caller. An
// agent that repeats a call gets the same approval back, and its result
// once it ran.
type approvals struct {
	s        *Service
	endpoint string
	byName   map[string]entry
}

// maxApprovalArguments bounds the arguments of a call that waits for
// approval, as JSON: they are kept, sent to the app and read by a person.
const maxApprovalArguments = 256 << 10

func (a approvals) Request(ctx context.Context, call dock.Call) (dock.Ticket, error) {
	s := a.s
	if len(call.Arguments) > maxApprovalArguments {
		return dock.Ticket{State: dock.TicketDenied, Reason: "The arguments are larger than 256 KiB, which is too long to approve."}, nil
	}
	if char := plugin.Misleading(call.Arguments); char != "" {
		return dock.Ticket{State: dock.TicketDenied, Reason: "The arguments contain " + char + ", which can hide text or change its order, so nobody can approve them. Send them without it."}, nil
	}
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
	out, err := s.commands().requestApproval.Handle(ctx, requestApprovalCmd{
		key: key, e: e, call: call, raw: raw,
	})
	if errors.Is(err, errTooManyPending) {
		return dock.Ticket{State: dock.TicketDenied, Reason: publicOr(err, "")}, nil
	}
	if err != nil {
		return dock.Ticket{}, err
	}
	return ticket(out), nil
}

var errTooManyPending = errs.Wrap(plugin.ErrRateLimited, "too many pending approvals",
	errs.Public.Attr("Too many calls wait for approval or were withdrawn. Try again once some are decided or expire."))

// The same call coming twice at once must open one approval: the call
// is locked while it is looked up and opened. So is the caller while its
// undecided approvals are counted, since each of its calls may open one.
// Those it withdrew count until they would have expired: they were kept
// and told to the app like any other, so withdrawing must not make room.
func (s *Service) handleRequestApproval(ctx context.Context, r requestApprovalCmd) (*plugin.Approval, error) {
	if err := s.o.Store.LockCall(ctx, r.key); err != nil {
		return nil, err
	}
	now := s.now()
	if prev, err := s.o.Store.FindApproval(ctx, r.key); err == nil && prev.Live(now, s.o.ApprovalReuse) {
		return prev, nil
	} else if err != nil && !errors.Is(err, plugin.ErrNotFound) {
		return nil, err
	}
	if err := s.o.Store.LockCall(ctx, ApprovalKey{App: r.key.App, Caller: r.key.Caller}); err != nil {
		return nil, err
	}
	if n, err := s.o.Store.UndecidedApprovals(ctx, r.key.App, r.key.Caller, now); err != nil {
		return nil, err
	} else if n >= s.o.MaxPending {
		return nil, errTooManyPending
	}
	ap := plugin.NewApproval(s.o.IDs.New(), plugin.Approval{
		App: r.key.App, InstallID: r.key.InstallID, InstallRevision: r.key.InstallRevision,
		PluginID: r.e.install.PluginID, Tool: r.e.tool.Name, Endpoint: r.key.Endpoint,
		Call: r.raw, Digest: r.key.Digest, Caller: r.key.Caller, Owner: r.e.install.Owner, Reason: r.call.Reason,
	}, r.call.Arguments, now, s.o.ApprovalTTL)
	if err := s.o.Store.SaveApproval(ctx, ap); err != nil {
		return nil, err
	}
	return ap, nil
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
	return s.commands().decideApproval.Handle(ctx, DecideApprovalRequest{
		Caller: c, ApprovalID: id, Approve: approve, Reason: reason,
	})
}

func (s *Service) handleDecide(ctx context.Context, r DecideApprovalRequest) (*plugin.Approval, error) {
	c := r.Caller
	if c.Agent != "" || c.User == "" {
		return nil, errs.Wrap(plugin.ErrForbidden, "agents decide no approvals")
	}
	return s.decide(ctx, c.App, r.ApprovalID, r.Approve, r.Reason, c.User, func(ctx context.Context, a *plugin.Approval) bool {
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
	return s.commands().decideAppApproval.Handle(ctx, DecideAppApprovalRequest{
		App: app, ApprovalID: id, Approve: approve, Reason: reason, DecidedBy: decidedBy,
	})
}

func (s *Service) handleDecideForApp(ctx context.Context, r DecideAppApprovalRequest) (*plugin.Approval, error) {
	return s.decide(ctx, r.App, r.ApprovalID, r.Approve, r.Reason, cmpOr(r.DecidedBy, "app"), func(context.Context, *plugin.Approval) bool { return true })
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
	out, err := s.commands().claimApproval.Handle(ctx, claimApprovalCmd{
		app: app, id: id, may: may, claim: claim,
	})
	return out.approval, err
}

func (s *Service) handleClaimApproval(ctx context.Context, r claimApprovalCmd) (claimOutcome, error) {
	ap, err := s.o.Store.LockApproval(ctx, r.id)
	if err != nil {
		return claimOutcome{}, err
	}
	if ap.App != r.app || !r.may(ctx, ap) {
		return claimOutcome{}, plugin.ErrNotFound
	}
	if ap.State != plugin.ApprovalPending {
		return claimOutcome{approval: ap, err: plugin.ErrDecided}, nil // do not write it twice
	}
	if err := r.claim(ap); err != nil && ap.State != plugin.ApprovalExpired {
		return claimOutcome{}, err
	}
	if err := s.o.Store.SaveApproval(ctx, ap); err != nil {
		return claimOutcome{}, err
	}
	if ap.State == plugin.ApprovalExpired {
		return claimOutcome{approval: ap, err: plugin.ErrDecided}, nil
	}
	return claimOutcome{approval: ap}, nil
}

func (s *Service) handleFinishApproval(ctx context.Context, r finishApprovalCmd) (*plugin.Approval, error) {
	r.approval.Finish(r.result, r.failed, s.now())
	if err := s.o.Store.SaveApproval(ctx, r.approval); err != nil {
		return r.approval, err
	}
	return r.approval, nil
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
	_, err = s.commands().finishApproval.Handle(fctx, finishApprovalCmd{
		approval: ap, result: result, failed: failed,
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
	return s.commands().expireApprovals.Handle(ctx, ExpireApprovalsRequest{})
}

func (s *Service) handleExpireApprovals(ctx context.Context, _ ExpireApprovalsRequest) (int, error) {
	n, err := s.expirePending(ctx)
	if err != nil {
		return n, err
	}
	m, err := s.abandonStale(ctx)
	return n + m, err
}

// PruneApprovals forgets approvals that ended longer ago than they are
// kept, for the periodic job. It returns how many. The audit trail still
// tells of them.
func (s *Service) PruneApprovals(ctx context.Context) (int, error) {
	return s.commands().pruneApprovals.Handle(ctx, PruneApprovalsRequest{})
}

func (s *Service) handlePruneApprovals(ctx context.Context, _ PruneApprovalsRequest) (int, error) {
	const batch = 1000
	total := 0
	for {
		n, err := s.o.Store.PruneApprovals(ctx, s.now().Add(-s.o.ApprovalKeep), batch)
		total += n
		if err != nil || n < batch {
			return total, err
		}
	}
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
			abandoned, err := s.commands().abandonApproval.Handle(ctx, abandonApprovalCmd{id: a.ID(), result: result})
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

func (s *Service) handleAbandonApproval(ctx context.Context, r abandonApprovalCmd) (bool, error) {
	ap, err := s.o.Store.LockApproval(ctx, r.id)
	if err != nil {
		return false, err
	}
	if ap.State != plugin.ApprovalRunning || ap.DecidedAt.After(s.now().Add(-staleRunning)) {
		return false, nil // finished meanwhile
	}
	if err := ap.Abandon(r.result, s.now()); err != nil {
		return false, err
	}
	if err := s.o.Store.SaveApproval(ctx, ap); err != nil {
		return false, err
	}
	return true, nil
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
			expired, err := s.commands().expireApproval.Handle(ctx, expireApprovalCmd{id: a.ID()})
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

func (s *Service) handleExpireApproval(ctx context.Context, r expireApprovalCmd) (bool, error) {
	ap, err := s.o.Store.LockApproval(ctx, r.id)
	if err != nil {
		return false, err
	}
	if ap.State != plugin.ApprovalPending {
		return false, nil // decided or expired while waiting for the lock
	}
	if ap.Begin(false, "", "", s.now()) == nil || ap.State != plugin.ApprovalExpired {
		return false, nil // not past its time after all; never deny here
	}
	if err := s.o.Store.SaveApproval(ctx, ap); err != nil {
		return false, err
	}
	return true, nil
}

// CancelApproval withdraws only the caller's own pending aggregate MCP call.
// A retry observes the same cancellation without another notice or audit.
func (s *Service) CancelApproval(ctx context.Context, c Caller, id string) (Receipt, error) {
	return s.commands().cancelApproval.Handle(ctx, CancelApprovalRequest{Caller: c, ApprovalID: id})
}

func (s *Service) handleCancelApproval(ctx context.Context, r CancelApprovalRequest) (Receipt, error) {
	c, id := r.Caller, r.ApprovalID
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
