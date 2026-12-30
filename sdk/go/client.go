// Package berth is what a Go backend needs to use berth, the plugin
// platform of luminyra's apps:
//
//   - Dial calls berth's API over gRPC: PluginService as a user, with the
//     user's own ward access token through AsUser, and, with
//     ClientConfig.AdminKey, AdminService as the app's backend.
//   - Publish hands an app event to hosted and remote plugins that subscribe to
//     it; Decide approves or denies an agent's call as the app.
//   - Webhooks verifies and decodes berth's webhooks to the backend, with
//     the types of github.com/luminyra/berth/event.
//
// The package is named berth and its path ends in sdk, so import it by
// name:
//
//	import berth "github.com/luminyra/berth/sdk/go"
package berth

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	pluginv1 "github.com/luminyra/berth/api/gen/go/berth/plugin/v1"
	"github.com/luminyra/trans/rpc"
	"google.golang.org/grpc"
)

// ErrNoAdminKey reports a call of Admin by a client that has no AdminKey.
var ErrNoAdminKey = errors.New("berth: Admin needs ClientConfig.AdminKey")

// ClientConfig says how a backend reaches berth.
type ClientConfig struct {
	// Address is berth's gRPC address, its grpc.addr: host:port, or
	// disc:///berth with a discoverer.
	Address string `toml:"address" json:"address" env:"ADDRESS" required:"true" usage:"berth's gRPC address, host:port or disc:///berth"`
	// AdminKey is an admin key of one app, which berth admin-key made and
	// the app's admin_keys list, for the calls of Client.Admin. Empty
	// leaves Admin refusing every call.
	AdminKey string `toml:"admin_key" json:"admin_key" env:"ADMIN_KEY" secret:"true" usage:"an admin key of the app, for the AdminService"`
	// Insecure connects without TLS, inside a private network only.
	Insecure bool `toml:"insecure" json:"insecure" env:"INSECURE" usage:"connect without TLS, inside a private network only"`
}

// Client calls berth over one connection. It is safe for concurrent use.
type Client struct {
	// Plugins is berth's PluginService. Call it with a context from
	// AsUser.
	Plugins pluginv1.PluginServiceClient
	// Admin is berth's AdminService, for the app's trusted backend. Its
	// calls carry ClientConfig.AdminKey, whatever their context says.
	Admin pluginv1.AdminServiceClient

	conn *grpc.ClientConn
}

// Dial returns a client of the berth that cfg names. It connects when
// first used. opts add to the connection, such as interceptors.
func Dial(cfg ClientConfig, opts ...grpc.DialOption) (*Client, error) {
	return Connect(cfg, rpc.ClientOptions{DialOptions: opts, TrustStatus: true})
}

// Connect returns a client over a connection that
// github.com/luminyra/trans/rpc dials with opts. The calls use TLS, from
// opts.TLS when it is set, unless cfg.Insecure.
func Connect(cfg ClientConfig, opts rpc.ClientOptions) (*Client, error) {
	if cfg.Address == "" {
		return nil, errors.New("berth: Address is required")
	}
	conn, err := rpc.DialTLS(cfg.Address, cfg.Insecure, opts)
	if err != nil {
		return nil, err
	}
	adminKey := strings.TrimSpace(cfg.AdminKey)
	admin := rpc.WithContext(conn, func(ctx context.Context) (context.Context, error) {
		if adminKey == "" {
			return ctx, ErrNoAdminKey
		}
		return rpc.WithBearer(ctx, adminKey), nil
	})
	return &Client{
		Plugins: pluginv1.NewPluginServiceClient(conn),
		Admin:   pluginv1.NewAdminServiceClient(admin),
		conn:    conn,
	}, nil
}

// Close closes the connection.
func (c *Client) Close() error { return c.conn.Close() }

// AsUser makes the calls of the context as the user of a ward access
// token, such as one a backend received from that user's client. It replaces
// an authorization the context already carries, such as an earlier AsUser:
// berth refuses a call with more than one.
func AsUser(ctx context.Context, accessToken string) context.Context {
	return rpc.WithBearer(ctx, accessToken)
}

// Event is something that happened in the app, for the plugins that
// subscribe to its type.
type Event struct {
	// Type is the event's type, such as message.created.
	Type string
	// ID identifies it to plugins, which drop one they had; empty sets a
	// new one.
	ID string
	// UserIDs are the users it concerns, at most 100: their installs get
	// it, and those of OrganizationID.
	UserIDs        []string
	OrganizationID string
	// Data is the event's body, encoded as JSON.
	Data any
}

// Publish queues an event for subscribed hosted and remote installs of the
// named users and organization. It returns the event ID and install count.
func (c *Client) Publish(ctx context.Context, e Event) (id string, queued int, err error) {
	data := ""
	if e.Data != nil {
		b, err := json.Marshal(e.Data)
		if err != nil {
			return "", 0, err
		}
		data = string(b)
	}
	res, err := c.Admin.PublishEvent(ctx, &pluginv1.PublishEventRequest{
		Type: e.Type, Id: e.ID, UserIds: e.UserIDs, OrganizationId: e.OrganizationID, DataJson: data,
	})
	if err != nil {
		return "", 0, err
	}
	return res.GetId(), int(res.GetQueued()), nil
}

// Decide approves or denies an agent's call as the app, such as when its
// owner answered a notification the backend sent. An approved call runs
// at once; the approval returned holds its result.
func (c *Client) Decide(ctx context.Context, approvalID string, approve bool, reason, decidedBy string) (*pluginv1.Approval, error) {
	return c.Admin.DecideAppApproval(ctx, &pluginv1.DecideAppApprovalRequest{
		ApprovalId: approvalID, Approve: approve, Reason: reason, DecidedBy: decidedBy,
	})
}
