// Package rpc serves berth.plugin.v1 over gRPC and, through trans's
// gateway, HTTP/JSON: PluginService for an app's users with ward access
// tokens, BridgeService for plugin pages with bridge tokens, and
// AdminService for app backends and berth's operators with admin keys.
package rpc

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"slices"
	"strings"

	"github.com/luminyra/berth/internal/adapter/machines"
	"github.com/luminyra/berth/internal/adapter/secrets"
	"github.com/luminyra/berth/internal/application/plugins"
	"github.com/luminyra/errs"
	"github.com/luminyra/seal"
	"github.com/luminyra/seal/pass"
	"github.com/luminyra/trans"
	"github.com/luminyra/trans/rpc/mw"
	ward "github.com/luminyra/ward/sdk"
)

// ErrorDomain qualifies berth's error reasons.
const ErrorDomain trans.Domain = "berth.luminyra.dev"

var (
	errNoApp      = ErrorDomain.Error(trans.PermissionDenied, "BERTH_UNKNOWN_APP", "The token is for no app that berth serves.")
	errNotUser    = ErrorDomain.Error(trans.PermissionDenied, "BERTH_NOT_A_USER", "This call is for an app's users and their agents.")
	errNotAdmin   = ErrorDomain.Error(trans.PermissionDenied, "BERTH_NOT_ADMIN", "Only an app's admin key may do that.")
	errNotBridge  = ErrorDomain.Error(trans.PermissionDenied, "BERTH_NOT_A_PAGE", "Only a plugin page's bridge token may do that.")
	errNoOperator = ErrorDomain.Error(trans.PermissionDenied, "BERTH_NOT_OPERATOR", "Only an operator key may do that.")
)

// Keys are seal API keys: KeyPrefix, an ID and a secret, such as
// berth_3fQ9xKp2LmZa_... An app's admin key names the app as its tenant
// and grants AdminScope; an operator key's tenant is OperatorTenant and it
// grants OperatorScope.
const (
	KeyPrefix      = "berth"
	AdminScope     = "berth.admin"
	OperatorScope  = "berth.operator"
	OperatorTenant = "*"
)

// statuses are the trans codes of berth's error codes.
var statuses = map[string]trans.Code{
	"BERTH_NOT_FOUND":            trans.NotFound,
	"BERTH_NOT_ALLOWED":          trans.PermissionDenied,
	"BERTH_FORBIDDEN":            trans.PermissionDenied,
	"BERTH_INVALID_ARGUMENT":     trans.InvalidArgument,
	"BERTH_CONFLICT":             trans.Aborted,
	"BERTH_NOT_REVIEWED":         trans.FailedPrecondition,
	"BERTH_INTEGRITY":            trans.InvalidArgument,
	"BERTH_MANIFEST":             trans.InvalidArgument,
	"BERTH_NEEDS_APPROVAL":       trans.FailedPrecondition,
	"BERTH_DENIED":               trans.PermissionDenied,
	"BERTH_ALREADY_DECIDED":      trans.FailedPrecondition,
	"BERTH_CREDENTIALS_REQUIRED": trans.FailedPrecondition,
	"BERTH_UNAVAILABLE":          trans.Unavailable,
	"BERTH_RATE_LIMITED":         trans.ResourceExhausted,
	"BERTH_UNSUPPORTED":          trans.Unimplemented,
	"BERTH_AUTHORIZATION":        trans.FailedPrecondition,
	"BERTH_DISABLED":             trans.FailedPrecondition,
	"WRIT_CONFLICT":              trans.Aborted,
	"WRIT_NOT_FOUND":             trans.NotFound,
}

// ToPublic turns berth's domain errors into trans errors, whose reason is
// the error's BERTH_ code and whose message is its public one. Other
// errors pass, and trans hides them.
func ToPublic(err error) error {
	code, _ := errs.Code.Outer(err)
	status, ok := statuses[code]
	if !ok {
		return err
	}
	message, _ := errs.Public.Outer(err)
	if message == "" {
		message = err.Error()
	}
	return errs.Wrap(ErrorDomain.Error(status, code, message), err.Error())
}

// Auth authenticates calls and finds their caller.
type Auth struct {
	// Apps are the app IDs berth serves.
	Apps []string
	// Verifier checks ward's access tokens and, with gateway secrets, the
	// identity headers quay signs.
	Verifier *ward.Verifier
	// Keys verifies admin and operator keys; nil accepts none.
	Keys *seal.APIKeyVerifier
	// Bridge verifies plugin pages' bridge tokens; nil accepts none.
	Bridge *seal.Verifier
	// Owners finds a machine's owner when its identity does not say; nil
	// treats such a machine as the app's own.
	Owners interface {
		Owner(ctx context.Context, app, machine string) (machines.Owner, error)
	}
}

type (
	keyKey    struct{}
	bridgeKey struct{}
)

// Key is the caller of an admin or operator key.
type Key struct {
	App  string // empty for an operator
	Name string
}

func bearer(authorization string) (string, bool) {
	scheme, token, ok := strings.Cut(authorization, " ")
	return token, ok && strings.EqualFold(scheme, "Bearer")
}

// Authenticate fits mw.Authenticate.
func (a Auth) Authenticate(ctx context.Context, authorization string) (context.Context, error) {
	token, isBearer := bearer(authorization)
	if isBearer && strings.HasPrefix(token, KeyPrefix+"_") && a.Keys != nil {
		claims, err := a.Keys.Verify(ctx, token)
		if err != nil {
			return ctx, err
		}
		k := Key{App: claims.Tenant, Name: claims.Subject}
		if claims.Tenant == OperatorTenant {
			k.App = ""
		}
		return context.WithValue(seal.WithClaims(ctx, claims), keyKey{}, k), nil
	}
	// Bridge tokens are berth's own, signed with HS256, which ward never
	// uses: the header's alg tells them apart without trying both.
	if isBearer && a.Bridge != nil && algorithm(token) == "HS256" {
		claims, err := a.Bridge.Verify(ctx, token)
		if err != nil {
			return ctx, err
		}
		return context.WithValue(seal.WithClaims(ctx, claims), bridgeKey{}, claims), nil
	}
	// ward's verifier reads a gateway's signed identity headers when it has
	// gateway secrets, and the access token otherwise.
	return a.Verifier.Authenticate(ctx, authorization)
}

// algorithm reads the alg of a JWT's header, unverified, or "".
func algorithm(token string) string {
	header, _, ok := strings.Cut(token, ".")
	if !ok {
		return ""
	}
	raw, err := base64.RawURLEncoding.DecodeString(header)
	if err != nil {
		return ""
	}
	var h struct {
		Alg string `json:"alg"`
	}
	if json.Unmarshal(raw, &h) != nil {
		return ""
	}
	return h.Alg
}

// IdentityHeaders are the headers that carry a gateway's signed identity.
var IdentityHeaders = []string{
	pass.HeaderIssuer, pass.HeaderSubject, pass.HeaderApp, pass.HeaderSession, pass.HeaderDevice,
	pass.HeaderPlatform, pass.HeaderRoles, pass.HeaderOrg, pass.HeaderOrgRoles, pass.HeaderScopes,
	pass.HeaderAuthMethod, pass.HeaderClientIP, pass.HeaderSignature,
}

// Caller returns the user or machine that made a call with a ward
// identity. A machine acts for its owner: its token's owner_id, or the
// owner ward knows.
func (a Auth) Caller(ctx context.Context) (plugins.Caller, error) {
	if _, ok := ctx.Value(keyKey{}).(Key); ok {
		return plugins.Caller{}, errNotUser
	}
	if _, ok := ctx.Value(bridgeKey{}).(*seal.Claims); ok {
		return plugins.Caller{}, errNotUser
	}
	id, ok := ward.FromContext(ctx)
	if !ok || !slices.Contains(a.Apps, id.AppID) {
		return plugins.Caller{}, errNoApp
	}
	return a.CallerOf(ctx, id)
}

// CallerOf returns the caller a ward identity names.
func (a Auth) CallerOf(ctx context.Context, id ward.Identity) (plugins.Caller, error) {
	c := plugins.Caller{App: id.AppID, User: id.UserID, Org: id.OrganizationID, OrgRoles: id.OrganizationRoles}
	if !id.IsMachine() {
		return c, nil
	}
	c.Agent, c.User, c.OrgRoles = id.UserID, id.OwnerID, nil
	if c.User == "" && a.Owners != nil {
		o, err := a.Owners.Owner(ctx, id.AppID, id.UserID)
		if err != nil {
			slog.WarnContext(ctx, "machine owner not found", slog.String("machine", id.UserID), slog.Any("error", err))
		} else {
			c.User = o.User
			if c.Org == "" {
				c.Org = o.Org
			}
		}
	}
	return c, nil
}

// Admin returns the app whose admin key made a call.
func (a Auth) Admin(ctx context.Context) (Key, error) {
	k, ok := ctx.Value(keyKey{}).(Key)
	if !ok || k.App == "" || !slices.Contains(a.Apps, k.App) {
		return Key{}, errNotAdmin
	}
	return k, nil
}

// Operator returns the operator whose key made a call.
func (a Auth) Operator(ctx context.Context) (Key, error) {
	k, ok := ctx.Value(keyKey{}).(Key)
	if !ok || k.App != "" {
		return Key{}, errNoOperator
	}
	return k, nil
}

// Page returns the page grant of a call made with a bridge token.
func (a Auth) Page(ctx context.Context) (plugins.Bridge, error) {
	c, ok := ctx.Value(bridgeKey{}).(*seal.Claims)
	if !ok || !slices.Contains(a.Apps, c.Tenant) {
		return plugins.Bridge{}, errNotBridge
	}
	return BridgeOf(c)
}

// BridgeOf reads a page grant from a bridge token's claims.
func BridgeOf(c *seal.Claims) (plugins.Bridge, error) {
	str := func(k string) string {
		var v string
		_ = json.Unmarshal(c.Raw[k], &v)
		return v
	}
	g := plugins.PageGrant{App: c.Tenant, User: c.Subject, InstallID: str(secrets.ClaimInstall), PluginID: str(secrets.ClaimPlugin),
		PageID: str(secrets.ClaimPage), Org: str(secrets.ClaimOrg)}
	_ = json.Unmarshal(c.Raw[secrets.ClaimOrgRoles], &g.OrgRoles)
	if g.InstallID == "" || g.PluginID == "" || g.User == "" {
		return plugins.Bridge{}, errNotBridge
	}
	return plugins.Bridge{PageGrant: g}, nil
}

// Middleware returns the server's middleware: authentication, the request
// log, scope checks and the error mapping.
func Middleware(auth Auth, logger *slog.Logger) []mw.Server {
	return []mw.Server{
		mw.Authenticate(auth.Authenticate),
		mw.Log(logger, mw.LogConfig{}),
		mw.Authorize(seal.RequireScopes),
		mw.MapErrors(ToPublic),
	}
}
