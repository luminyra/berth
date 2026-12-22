// Package berth is what a Go backend needs to use berth, the plugin
// platform of luminyra's apps:
//
//   - Dial calls berth's API over gRPC: PluginService as a user, with the
//     user's own ward access token through AsUser, and, with
//     ClientConfig.AdminKey, AdminService as the app's backend.
//   - Publish hands an app event to the remote plugins that subscribe to
//     it; Decide approves or denies an agent's call as the app.
//   - Webhooks verifies and decodes berth's webhooks to the backend, with
//     the types of github.com/luminyra/berth/event.
//
// The package is named berth and its path ends in sdk, so import it by
// name:
//
//	import berth "github.com/luminyra/berth/sdk"
package berth

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"strings"

	pluginv1 "github.com/luminyra/berth/api/gen/go/berth/plugin/v1"
	"github.com/luminyra/trans/rpc"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
)

const authorizationKey = "authorization"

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

	conn     *grpc.ClientConn
	adminKey string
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
	if cfg.Insecure {
		opts.TLS = nil
	} else if opts.TLS == nil {
		opts.TLS = &tls.Config{MinVersion: tls.VersionTLS12}
	}
	conn, err := rpc.Dial(cfg.Address, opts)
	if err != nil {
		return nil, err
	}
	c := &Client{conn: conn, adminKey: strings.TrimSpace(cfg.AdminKey)}
	c.Plugins = pluginv1.NewPluginServiceClient(conn)
	c.Admin = pluginv1.NewAdminServiceClient(admin{c})
	return c, nil
}

// Close closes the connection.
func (c *Client) Close() error { return c.conn.Close() }

// AsUser makes the calls of the context as the user of a ward access
// token, such as one a backend received from that user's client. It replaces
// an authorization the context already carries, such as an earlier AsUser:
// berth refuses a call with more than one.
func AsUser(ctx context.Context, accessToken string) context.Context {
	md, _ := metadata.FromOutgoingContext(ctx)
	md = md.Copy()
	md.Set(authorizationKey, "Bearer "+accessToken)
	return metadata.NewOutgoingContext(ctx, md)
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

// Publish hands an event to the remote plugins of its users that
// subscribe to it, and returns its ID and how many installs it was queued
// for.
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

// admin makes AdminService calls with the client's admin key.
type admin struct{ c *Client }

func (a admin) context(ctx context.Context) (context.Context, error) {
	if a.c.adminKey == "" {
		return ctx, ErrNoAdminKey
	}
	md, _ := metadata.FromOutgoingContext(ctx)
	md = md.Copy()
	md.Set(authorizationKey, "Bearer "+a.c.adminKey)
	return metadata.NewOutgoingContext(ctx, md), nil
}

func (a admin) Invoke(ctx context.Context, method string, args, reply any, opts ...grpc.CallOption) error {
	ctx, err := a.context(ctx)
	if err != nil {
		return err
	}
	return a.c.conn.Invoke(ctx, method, args, reply, opts...)
}

func (a admin) NewStream(ctx context.Context, desc *grpc.StreamDesc, method string, opts ...grpc.CallOption) (grpc.ClientStream, error) {
	ctx, err := a.context(ctx)
	if err != nil {
		return nil, err
	}
	return a.c.conn.NewStream(ctx, desc, method, opts...)
}
