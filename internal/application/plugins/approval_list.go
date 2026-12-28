package plugins

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"time"

	"github.com/luminyra/berth/internal/domain/plugin"
	"github.com/luminyra/errs"
)

// ApprovalQuery filters the approvals visible within the verified caller's scope.
type ApprovalQuery struct {
	State            plugin.ApprovalState
	CallerID, Cursor string
	Limit            int
}

// ApprovalPage holds one page and its continuation, empty at the end.
type ApprovalPage struct {
	Items []*plugin.Approval
	Next  string
}

// Approvals lists the caller's approvals together with those of an organization
// they currently administer. Both sets must page as one ordered list.
func (s *Service) Approvals(ctx context.Context, c Caller, q ApprovalQuery) (ApprovalPage, error) {
	if c.Agent != "" || c.User == "" {
		return ApprovalPage{}, errs.Wrap(plugin.ErrForbidden, "agents decide no approvals")
	}
	owners := []string{c.User}
	if c.OrgAdmin(c.Org) && c.Org != c.User {
		owners = append(owners, c.Org)
	}
	return s.approvalPage(ctx, c.App, owners, q)
}

// AppApprovals lists approvals within the authenticated backend's app.
func (s *Service) AppApprovals(ctx context.Context, app string, q ApprovalQuery) (ApprovalPage, error) {
	return s.approvalPage(ctx, app, nil, q)
}

type approvalCursor struct {
	Scope string
	Time  time.Time
	ID    string
}

func (s *Service) approvalPage(ctx context.Context, app string, owners []string, q ApprovalQuery) (ApprovalPage, error) {
	limit := clampLimit(q.Limit)
	f := ApprovalFilter{App: app, Owners: owners, State: q.State, CallerID: q.CallerID, Limit: limit + 1}
	// Bind positions to their list so switching accounts or filters cannot silently
	// skip records. The store always enforces access independently of this cursor.
	fields, _ := json.Marshal(append([]string{app, string(q.State), q.CallerID}, owners...))
	sum := sha256.Sum256(fields)
	pos := approvalCursor{Scope: base64.RawURLEncoding.EncodeToString(sum[:])}
	if q.Cursor != "" {
		var decoded approvalCursor
		raw, err := base64.RawURLEncoding.DecodeString(q.Cursor)
		if err != nil || json.Unmarshal(raw, &decoded) != nil || decoded.ID == "" || decoded.Time.IsZero() || decoded.Scope != pos.Scope {
			return ApprovalPage{}, plugin.Invalid("cursor", "invalid cursor for this approval list")
		}
		f.BeforeTime, f.BeforeID = decoded.Time, decoded.ID
	}
	rows, err := s.o.Store.Approvals(ctx, f)
	if err != nil {
		return ApprovalPage{}, err
	}
	page := ApprovalPage{Items: rows}
	if len(rows) > limit {
		page.Items = rows[:limit]
		last := page.Items[limit-1]
		pos.Time, pos.ID = last.CreatedAt.UTC(), last.ID()
		raw, err := json.Marshal(pos)
		if err != nil {
			return ApprovalPage{}, err
		}
		page.Next = base64.RawURLEncoding.EncodeToString(raw)
	}
	return page, nil
}
