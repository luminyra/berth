package console

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
)

// User describes the verified Ward session and its independent delegations.
type User struct {
	AppID             string   `json:"appId"`
	UserID            string   `json:"userId"`
	OrganizationID    string   `json:"organizationId"`
	OrganizationRoles []string `json:"organizationRoles"`
	Admin             bool     `json:"admin"`
	Operator          bool     `json:"operator"`
	CanEnroll         bool     `json:"canEnroll"`
}

// Enrollment describes a single preconfigured target app.
type Enrollment struct {
	AppID     string `json:"app_id"`
	Enabled   bool   `json:"enabled"`
	CanEnroll bool   `json:"can_enroll"`
}

// HostedStatus is an aggregate snapshot without tenant or instance identifiers.
type HostedStatus struct {
	Mode        string       `json:"mode"`
	Isolation   string       `json:"isolation"`
	Network     string       `json:"network"`
	MaxCells    int          `json:"max_cells"`
	IdleSeconds int64        `json:"idle_seconds"`
	LocalCells  int          `json:"local_cells"`
	ActiveCalls int64        `json:"active_calls"`
	Shared      *SharedStats `json:"shared,omitempty"`
}

// SharedStats is present for a shared hosted runner.
type SharedStats struct {
	Cells     int  `json:"cells"`
	Instances int  `json:"instances"`
	BusyCells int  `json:"busy_cells"`
	Jobs      int  `json:"jobs"`
	Healthy   bool `json:"healthy"`
}

// ReapResult reports how many idle cells were retired.
type ReapResult struct {
	LocalCells  int `json:"local_cells"`
	SharedCells int `json:"shared_cells"`
}

// Me returns the capabilities of this session in the current app.
func (c *Client) Me(ctx context.Context, token string) (*User, error) {
	return call[User](ctx, c, token, http.MethodGet, "me", nil, nil)
}

var errTarget = errors.New("berth console: expected a target app ID without surrounding whitespace")

// GetEnrollment checks the delegated target without activating it.
func (c *Client) GetEnrollment(ctx context.Context, token, appID string) (*Enrollment, error) {
	if appID == "" || appID != strings.TrimSpace(appID) {
		return nil, errTarget
	}
	return call[Enrollment](ctx, c, token, http.MethodGet, "enrollments", url.Values{"app_id": {appID}}, nil)
}

// Enroll activates a delegated target. An already active app returns HTTP 409.
func (c *Client) Enroll(ctx context.Context, token, appID string) (*Enrollment, error) {
	if appID == "" || appID != strings.TrimSpace(appID) {
		return nil, errTarget
	}
	return call[Enrollment](ctx, c, token, http.MethodPost, "enrollments", nil, map[string]string{"app_id": appID})
}

// Hosted returns the operator's hosted runner snapshot.
func (c *Client) Hosted(ctx context.Context, token string) (*HostedStatus, error) {
	return call[HostedStatus](ctx, c, token, http.MethodGet, "hosted", nil, nil)
}

// ReapHosted asks Berth to retire idle cells. Active leases stay in use.
func (c *Client) ReapHosted(ctx context.Context, token string) (*ReapResult, error) {
	return call[ReapResult](ctx, c, token, http.MethodPost, "hosted:reap", nil, struct{}{})
}
