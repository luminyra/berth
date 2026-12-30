package console

import (
	"context"
	"net/http"
	"net/url"
	"strconv"

	pluginv1 "github.com/luminyra/berth/api/gen/go/berth/plugin/v1"
)

// SetAppPlugin sets the app's install policy, version pin and tool permissions.
func (c *Client) SetAppPlugin(ctx context.Context, token string, req *pluginv1.SetAppPluginRequest) (*pluginv1.AppPlugin, error) {
	return call[pluginv1.AppPlugin](ctx, c, token, http.MethodPut, route("app/plugins/{}", req.GetPluginId()), nil, req)
}

// ListAppPlugins returns the plugin policies for the current app.
func (c *Client) ListAppPlugins(ctx context.Context, token string) (*pluginv1.ListAppPluginsResponse, error) {
	return call[pluginv1.ListAppPluginsResponse](ctx, c, token, http.MethodGet, "app/plugins", nil, nil)
}

func page(cursor string, limit int32) url.Values {
	q := make(url.Values)
	if cursor != "" {
		q.Set("cursor", cursor)
	}
	if limit != 0 {
		q.Set("limit", strconv.Itoa(int(limit)))
	}
	return q
}

// ListAppApprovals lists approvals newest first. Pass nil for the first
// unfiltered page. Keep the same filters when following a cursor.
func (c *Client) ListAppApprovals(ctx context.Context, token string, req *pluginv1.ListAppApprovalsRequest) (*pluginv1.ListApprovalsResponse, error) {
	q := page(req.GetCursor(), req.GetLimit())
	if req.GetCallerId() != "" {
		q.Set("callerId", req.GetCallerId())
	}
	if req.GetState() != 0 {
		q.Set("state", req.GetState().String())
	}
	return call[pluginv1.ListApprovalsResponse](ctx, c, token, http.MethodGet, "app/approvals", q, nil)
}

// DecideAppApproval records the Ward user as the decision maker. An approved
// call may run immediately.
func (c *Client) DecideAppApproval(ctx context.Context, token, approvalID string, approve bool, reason string) (*pluginv1.Approval, error) {
	req := &pluginv1.DecideAppApprovalRequest{Approve: approve, Reason: reason}
	return call[pluginv1.Approval](ctx, c, token, http.MethodPost, route("app/approvals/{}:decide", approvalID), nil, req)
}

// ListAudit pages through the current app's audit log. Pass nil for the first
// unfiltered page.
func (c *Client) ListAudit(ctx context.Context, token string, req *pluginv1.ListAuditRequest) (*pluginv1.ListAuditResponse, error) {
	q := page(req.GetCursor(), req.GetLimit())
	if req.GetInstallId() != "" {
		q.Set("installId", req.GetInstallId())
	}
	if req.GetActorId() != "" {
		q.Set("actorId", req.GetActorId())
	}
	return call[pluginv1.ListAuditResponse](ctx, c, token, http.MethodGet, "app/audit", q, nil)
}
