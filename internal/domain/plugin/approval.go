package plugin

import (
	"bytes"
	"encoding/json"
	"fmt"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/luminyra/writ"
)

// ApprovalState is where an approval stands.
type ApprovalState string

// Approval states.
const (
	ApprovalPending   ApprovalState = "pending"
	ApprovalDenied    ApprovalState = "denied"
	ApprovalCancelled ApprovalState = "cancelled"
	// ApprovalDone: approved and run; the result is kept.
	ApprovalDone    ApprovalState = "done"
	ApprovalFailed  ApprovalState = "failed"
	ApprovalExpired ApprovalState = "expired"
	// ApprovalRunning is held while the approved call runs, so that two
	// approvers cannot run it twice.
	ApprovalRunning ApprovalState = "running"
)

// Approval is a call of an "ask" tool that waits for its owner. It keeps
// the call as dock describes it, so that berth runs exactly that call once
// someone approves it.
type Approval struct {
	writ.Root
	App       string
	InstallID string
	// InstallRevision pins the plugin version and settings at request time.
	// Older approvals have no such binding and cannot authorize a new run.
	InstallRevision int64
	PluginID        string
	Tool            string
	// Endpoint is the MCP endpoint the call came through: "" for the
	// aggregated one, else the plugin's own.
	Endpoint string
	// Call is dock's call: the served tool name, the canonical arguments,
	// their digest and the principal, as JSON.
	Call   json.RawMessage
	Digest string
	// Caller is the agent or user who made the call; Owner is whose
	// approval it needs.
	Caller    string
	Owner     string
	State     ApprovalState
	Reason    string
	Result    json.RawMessage
	DecidedBy string
	CreatedAt time.Time
	DecidedAt time.Time
	ExpiresAt time.Time
}

// misleading are the characters that only serve to hide text or to show it
// in another order than it has: line separators, the embeddings, overrides
// and isolates of bidirectional text, and tags, a hidden copy of ASCII. The
// marks and joiners that scripts and emoji need are not among them.
var misleading = &unicode.RangeTable{
	R16: []unicode.Range16{
		{Lo: 0x2028, Hi: 0x202e, Stride: 1},
		{Lo: 0x2066, Hi: 0x2069, Stride: 1},
	},
	R32: []unicode.Range32{{Lo: 0xe0000, Hi: 0xe007f, Stride: 1}},
}

// Misleading returns the first character of a call's canonical arguments
// that could make them read differently to an approver from what they say,
// such as U+202E, or "".
func Misleading(args []byte) string {
	i := bytes.IndexFunc(args, func(r rune) bool { return unicode.Is(misleading, r) })
	if i < 0 {
		return ""
	}
	r, _ := utf8.DecodeRune(args[i:])
	return fmt.Sprintf("U+%04X", r)
}

// Approval events, which berth tells the app's backend of.
type (
	// ApprovalRequested asks the app to put the call before its owner.
	ApprovalRequested struct {
		writ.EventMeta
		App       string          `json:"app_id"`
		InstallID string          `json:"install_id"`
		PluginID  string          `json:"plugin_id"`
		Tool      string          `json:"tool"`
		Arguments json.RawMessage `json:"arguments"`
		Caller    string          `json:"caller_id"`
		Owner     string          `json:"owner_id"`
		Reason    string          `json:"reason"`
		ExpiresAt time.Time       `json:"expires_at"`
	}
	// ApprovalDecided tells the app how it ended.
	ApprovalDecided struct {
		writ.EventMeta
		App       string        `json:"app_id"`
		PluginID  string        `json:"plugin_id"`
		Tool      string        `json:"tool"`
		Caller    string        `json:"caller_id"`
		Owner     string        `json:"owner_id"`
		State     ApprovalState `json:"state"`
		DecidedBy string        `json:"decided_by,omitempty"`
	}
)

// NewApproval opens an approval of a call.
func NewApproval(id string, a Approval, args json.RawMessage, now time.Time, ttl time.Duration) *Approval {
	a.Root = writ.NewRoot(id)
	a.State = ApprovalPending
	a.CreatedAt = now
	a.ExpiresAt = now.Add(ttl)
	out := &a
	out.Record(&ApprovalRequested{
		Name: "approval.requested", At: now,
		App: a.App, InstallID: a.InstallID, PluginID: a.PluginID, Tool: a.Tool, Arguments: args,
		Caller: a.Caller, Owner: a.Owner, Reason: a.Reason, ExpiresAt: a.ExpiresAt,
	})
	return out
}

// Live reports whether the approval still answers the same call. Expiry
// limits the wait for a decision, never an already claimed run.
func (a *Approval) Live(now time.Time, reuse time.Duration) bool {
	switch a.State {
	case ApprovalRunning:
		return true
	case ApprovalPending:
		return now.Before(a.ExpiresAt)
	case ApprovalDenied, ApprovalDone, ApprovalFailed:
		return now.Before(a.DecidedAt.Add(reuse))
	}
	return false
}

// Begin claims a pending approval for its run, or denies it. It fails with
// ErrDecided when it is no longer pending, and expires it when it is past
// its time.
func (a *Approval) Begin(approve bool, by, reason string, now time.Time) error {
	if approve {
		return a.claim(ApprovalRunning, by, "", now)
	}
	return a.claim(ApprovalDenied, by, reason, now)
}

// Cancel withdraws an unclaimed call. A fresh request must get a new ticket.
func (a *Approval) Cancel(now time.Time) error {
	return a.claim(ApprovalCancelled, a.Caller, "Withdrawn by the requesting machine.", now)
}

func (a *Approval) claim(next ApprovalState, by, reason string, now time.Time) error {
	if a.State != ApprovalPending {
		return ErrDecided
	}
	a.DecidedAt = now
	if !now.Before(a.ExpiresAt) {
		a.State = ApprovalExpired
		a.record(now)
		return ErrDecided
	}
	a.State = next
	a.DecidedBy = by
	if next != ApprovalRunning {
		a.Reason = reason
		a.record(now)
	}
	return nil
}

// Finish keeps the result of the approved run.
func (a *Approval) Finish(result json.RawMessage, failed bool, now time.Time) {
	a.Result = result
	a.State = ApprovalDone
	if failed {
		a.State = ApprovalFailed
	}
	a.DecidedAt = now
	a.record(now)
}

// Abandon fails an approved run that never finished, such as when its
// replica stopped midway. It fails with ErrDecided unless the run is on.
func (a *Approval) Abandon(result json.RawMessage, now time.Time) error {
	if a.State != ApprovalRunning {
		return ErrDecided
	}
	a.Finish(result, true, now)
	return nil
}

func (a *Approval) record(now time.Time) {
	a.Record(&ApprovalDecided{
		Name: "approval.decided", At: now,
		App: a.App, PluginID: a.PluginID, Tool: a.Tool, Caller: a.Caller, Owner: a.Owner, State: a.State, DecidedBy: a.DecidedBy,
	})
}
