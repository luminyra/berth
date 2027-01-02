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

// listCursor is a position in a list, newest first.
type listCursor struct {
	Scope string
	Time  time.Time
	ID    string
}

// readCursor reads the position that a request's field gives. list says which
// list it is of: positions are bound to it, so switching accounts or filters
// cannot silently skip records. The store always enforces access independently
// of this cursor.
func readCursor(field, token string, list ...string) (listCursor, error) {
	fields, _ := json.Marshal(list)
	sum := sha256.Sum256(fields)
	pos := listCursor{Scope: base64.RawURLEncoding.EncodeToString(sum[:])}
	if token == "" {
		return pos, nil
	}
	var decoded listCursor
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil || json.Unmarshal(raw, &decoded) != nil || decoded.ID == "" || decoded.Time.IsZero() || decoded.Scope != pos.Scope {
		return pos, plugin.Invalid(field, "is not of this list")
	}
	return decoded, nil
}

func (c listCursor) filter(limit int) PageFilter {
	return PageFilter{BeforeTime: c.Time, BeforeID: c.ID, Limit: limit + 1}
}

// pageOf cuts rows, which were read with one more than limit, to a page and
// returns the cursor of the next one, if any. at says where a row is.
func pageOf[T any](rows []T, limit int, pos listCursor, at func(T) (time.Time, string)) ([]T, string, error) {
	if len(rows) <= limit {
		return rows, "", nil
	}
	rows = rows[:limit]
	pos.Time, pos.ID = at(rows[limit-1])
	pos.Time = pos.Time.UTC()
	raw, err := json.Marshal(pos)
	return rows, base64.RawURLEncoding.EncodeToString(raw), err
}

func (s *Service) approvalPage(ctx context.Context, app string, owners []string, q ApprovalQuery) (ApprovalPage, error) {
	limit := clampLimit(q.Limit)
	pos, err := readCursor("cursor", q.Cursor, append([]string{app, string(q.State), q.CallerID}, owners...)...)
	if err != nil {
		return ApprovalPage{}, err
	}
	rows, err := s.o.Store.Approvals(ctx, ApprovalFilter{App: app, Owners: owners, State: q.State, CallerID: q.CallerID,
		BeforeTime: pos.Time, BeforeID: pos.ID, Limit: limit + 1})
	if err != nil {
		return ApprovalPage{}, err
	}
	items, next, err := pageOf(rows, limit, pos, func(a *plugin.Approval) (time.Time, string) { return a.CreatedAt, a.ID() })
	return ApprovalPage{Items: items, Next: next}, err
}
