// Package event is what berth sends outside: the webhooks that tell an
// app's backend of its users' installs, of the approvals its agents wait
// for and of what its admins decided about content plugins, and the app
// events that berth forwards to the remote plugins that subscribe to them.
//
// Both are Standard Webhooks, signed with hail: an app's backend verifies
// them with the secrets of its webhook in berth's configuration, a plugin
// with the hook secret of its manifest. The package imports nothing but
// the standard library.
package event

import (
	"encoding/json"
	"time"
)

// Type is a notice's type. berth may add types, which a receiver
// acknowledges and ignores.
type Type string

// The notices an app's backend receives.
const (
	InstallCreated    Type = "install.created"
	InstallChanged    Type = "install.changed"
	InstallRemoved    Type = "install.removed"
	ApprovalRequested Type = "approval.requested"
	ApprovalDecided   Type = "approval.decided"
	// SubmissionReviewed and PluginSuspended are for the user who published
	// the plugin. berth sends none for the app's official publisher.
	SubmissionReviewed Type = "submission.reviewed"
	PluginSuspended    Type = "plugin.suspended"
)

// Notice is the body of a webhook to an app's backend.
type Notice struct {
	Type Type            `json:"type"`
	Data json.RawMessage `json:"data"`
}

// Meta is what the data of installs' and approvals' notices holds.
type Meta struct {
	// Name is the notice's type again.
	Name string `json:"name"`
	// Aggregate is the ID of the install or the approval.
	Aggregate string `json:"aggregate"`
	// Version is the install's or approval's revision after the change.
	Version int64     `json:"version"`
	At      time.Time `json:"at"`
}

// Install is the data of install.created, install.changed and
// install.removed.
type Install struct {
	Meta
	AppID string `json:"app_id"`
	// Scope is user or organization; install.created alone says.
	Scope    string `json:"scope,omitempty"`
	OwnerID  string `json:"owner_id"`
	PluginID string `json:"plugin_id"`
	Version  string `json:"version,omitempty"`
	// Enabled is set by install.changed.
	Enabled bool `json:"enabled,omitempty"`
	// ActorID is the user who made the change.
	ActorID string `json:"actor_id"`
}

// InstallID is the install's ID.
func (i Install) InstallID() string { return i.Aggregate }

// Approval is the data of approval.requested and approval.decided.
// approval.requested asks the backend to put the call before its owner,
// such as with a push notification; the owner then decides with
// PluginService.DecideApproval, or the backend with
// AdminService.DecideAppApproval.
type Approval struct {
	Meta
	AppID     string `json:"app_id"`
	InstallID string `json:"install_id,omitempty"`
	PluginID  string `json:"plugin_id"`
	Tool      string `json:"tool"`
	// Arguments are the call's, on approval.requested.
	Arguments json.RawMessage `json:"arguments,omitempty"`
	// CallerID is the agent (a ward machine) or user that called.
	CallerID string `json:"caller_id"`
	// OwnerID is the user whose approval it needs.
	OwnerID string `json:"owner_id"`
	Reason  string `json:"reason,omitempty"`
	// ExpiresAt is set on approval.requested.
	ExpiresAt time.Time `json:"expires_at,omitzero"`
	// State is set on approval.decided: done, denied, cancelled, failed or expired.
	State     string `json:"state,omitempty"`
	DecidedBy string `json:"decided_by,omitempty"`
}

// ApprovalID is the approval's ID.
func (a Approval) ApprovalID() string { return a.Aggregate }

// Submission is the data of submission.reviewed: an app's admin approved or
// rejected a version of a content plugin, or rejected one that was approved.
// Its texts are the publisher's and the admin's own words.
type Submission struct {
	AppID    string `json:"app_id"`
	PluginID string `json:"plugin_id"`
	// Name is the plugin's, as the version has it.
	Name    string `json:"name"`
	Version string `json:"version"`
	// Review is approved or rejected.
	Review string `json:"review"`
	Note   string `json:"note"`
	// UserID is the publisher's user.
	UserID string    `json:"user_id"`
	At     time.Time `json:"at"`
}

// Suspension is the data of plugin.suspended: an app's admin suspended a
// content plugin, which stops every install of it, or lifted that.
type Suspension struct {
	AppID     string `json:"app_id"`
	PluginID  string `json:"plugin_id"`
	Name      string `json:"name"`
	Suspended bool   `json:"suspended"`
	Reason    string `json:"reason"`
	// UserID is the publisher's user.
	UserID string    `json:"user_id"`
	At     time.Time `json:"at"`
}

// Decode reads a webhook body, returning its type and decoding its data
// into Install, Approval, Submission or Suspension as the type says. For a
// type it does not know, it returns the type and a nil value.
func Decode(body []byte) (Type, any, error) {
	var n Notice
	if err := json.Unmarshal(body, &n); err != nil {
		return "", nil, err
	}
	switch n.Type {
	case InstallCreated, InstallChanged, InstallRemoved:
		var i Install
		err := json.Unmarshal(n.Data, &i)
		return n.Type, i, err
	case ApprovalRequested, ApprovalDecided:
		var a Approval
		err := json.Unmarshal(n.Data, &a)
		return n.Type, a, err
	case SubmissionReviewed:
		var s Submission
		err := json.Unmarshal(n.Data, &s)
		return n.Type, s, err
	case PluginSuspended:
		var s Suspension
		err := json.Unmarshal(n.Data, &s)
		return n.Type, s, err
	}
	return n.Type, nil, nil
}

// AppEvent is the body of the webhook that a remote plugin's hook receives
// when the app's backend publishes an event it subscribed to, with
// AdminService.PublishEvent. Its webhook-id header is ID, by which a
// plugin drops a repeat.
type AppEvent struct {
	ID    string `json:"id"`
	Type  string `json:"type"`
	AppID string `json:"app_id"`
	// Users are those the event concerns, of whom the install's owner is
	// one, unless OrganizationID names the install's organization.
	Users          []string        `json:"users"`
	OrganizationID string          `json:"organization_id"`
	Data           json.RawMessage `json:"data"`
}
