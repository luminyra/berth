package plugins

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"maps"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/luminyra/berth/internal/domain/plugin"
	"github.com/luminyra/errs"
	"github.com/luminyra/veto"
	"github.com/luminyra/writ"
)

// maxOptions bounds an install's options, as JSON.
const maxOptions = 64 << 10

// InstallRequest installs a plugin for the caller or their organization.
type InstallRequest struct {
	Caller   Caller
	PluginID string
	Scope    plugin.Scope
	// Owner is the organization of an org install; a user install is the
	// caller's own.
	Owner   string
	Options map[string]any
	// Disabled installs it switched off.
	Disabled bool
	// ExpectedVersion, if set, binds installation to the offer reviewed.
	ExpectedVersion string
	// AcceptScripts says that the user agreed to a version with scripts.
	AcceptScripts bool
}

// Validate checks the request.
func (r InstallRequest) Validate() error {
	return veto.All(
		veto.Field("plugin_id", r.PluginID, veto.Required, veto.MaxRunes(32)),
		veto.Field("scope", string(r.Scope), veto.OneOf("", string(plugin.UserScope), string(plugin.OrgScope))),
	)
}

// UpdateRequest changes an install.
type UpdateRequest struct {
	Caller    Caller
	InstallID string
	Change    plugin.Change
	// Revision, when set, is the revision the caller read; the update fails
	// with a conflict when the install moved on.
	Revision int64
	// AcceptScripts says that the user agreed to a version with scripts.
	AcceptScripts bool
}

// Validate checks the request.
func (r UpdateRequest) Validate() error {
	return veto.All(
		veto.Field("install_id", r.InstallID, veto.Required),
		veto.Field("agents", len(r.Change.Agents)+len(r.Change.ClearAgents), veto.Max(1000)),
		veto.Field("tool_permissions", len(r.Change.Permissions), veto.Max(500)),
	)
}

// UninstallRequest removes an install.
type UninstallRequest struct {
	Caller    Caller
	InstallID string
}

// Validate checks the request.
func (r UninstallRequest) Validate() error {
	return veto.Field("install_id", r.InstallID, veto.Required)
}

// SetCredentialRequest stores a sealed credential on an install.
type SetCredentialRequest struct {
	Caller    Caller
	InstallID string
	Name      string
	Value     string
}

// Validate checks the request.
func (r SetCredentialRequest) Validate() error {
	if err := veto.All(
		veto.Field("install_id", r.InstallID, veto.Required),
		veto.Field("name", r.Name, veto.Required),
	); err != nil {
		return err
	}
	if r.Value == "" || len(r.Value) > 16<<10 {
		return plugin.Invalid("value", "must be 1 to 16384 bytes")
	}
	return nil
}

// DeleteCredentialRequest deletes a credential or OAuth sign-in from an install.
type DeleteCredentialRequest struct {
	Caller    Caller
	InstallID string
	Name      string
}

// Validate checks the request.
func (r DeleteCredentialRequest) Validate() error {
	return veto.All(
		veto.Field("install_id", r.InstallID, veto.Required),
		veto.Field("name", r.Name, veto.Required),
	)
}

// StartAuthorizationRequest initiates an OAuth sign-in for a remote install.
type StartAuthorizationRequest struct {
	Caller    Caller
	InstallID string
	ReturnURL string
}

// Validate checks the request.
func (r StartAuthorizationRequest) Validate() error {
	return veto.Field("install_id", r.InstallID, veto.Required)
}

// ReturnAuthorizationRequest is what the authorization server sent the
// browser back to berth with.
type ReturnAuthorizationRequest struct {
	State   string
	Code    string
	Failure string
}

// CompleteAuthorizationRequest finishes an OAuth sign-in as the user who
// started it.
type CompleteAuthorizationRequest struct {
	Caller    Caller
	InstallID string
	// Ticket is what the browser brought back to the app.
	Ticket string
}

// Validate checks the request.
func (r CompleteAuthorizationRequest) Validate() error {
	return veto.All(
		veto.Field("install_id", r.InstallID, veto.Required),
		veto.Field("ticket", r.Ticket, veto.Required),
	)
}

type finishAuthorizationCmd struct {
	state AuthState
	login pendingLogin
	token Token
	check func(context.Context) (OAuthTarget, error)
}

type renewTokenCmd struct {
	installID string
	target    OAuthTarget
}

// Install installs a plugin.
func (s *Service) Install(ctx context.Context, r InstallRequest) (*plugin.Install, error) {
	return s.commands().install.Handle(ctx, r)
}

// UpdateInstall changes an install.
func (s *Service) UpdateInstall(ctx context.Context, r UpdateRequest) (*plugin.Install, error) {
	return s.commands().update.Handle(ctx, r)
}

// Uninstall removes an install, with its credentials and approvals.
func (s *Service) Uninstall(ctx context.Context, r UninstallRequest) error {
	_, err := s.commands().uninstall.Handle(ctx, r)
	return err
}

func (s *Service) handleInstall(ctx context.Context, r InstallRequest) (*plugin.Install, error) {
	c := r.Caller
	scope := cmpOr(string(r.Scope), string(plugin.UserScope))
	owner := c.User
	switch plugin.Scope(scope) {
	case plugin.UserScope:
		if c.Agent != "" || c.User == "" {
			return nil, errs.Wrap(plugin.ErrForbidden, "only a user installs plugins")
		}
	case plugin.OrgScope:
		owner = cmpOr(r.Owner, c.Org)
		if !c.OrgAdmin(owner) {
			return nil, errs.Wrap(plugin.ErrForbidden, "only an organization's owners and admins install its plugins")
		}
	}
	_, v, err := s.offered(ctx, c.App, r.PluginID)
	if err != nil {
		return nil, err
	}
	if r.ExpectedVersion != "" && r.ExpectedVersion != v.Version {
		return nil, errs.Wrap(plugin.ErrConflict, "the offered version changed", errs.Public.Attr("The offered version changed. Review the new version before installing."))
	}
	if v.Manifest.Runtime == plugin.ContentOnly && plugin.Scope(scope) != plugin.UserScope {
		return nil, plugin.Invalid("scope", "content plugins are installed for users only")
	}
	if v.Manifest.HasScripts() && !r.AcceptScripts {
		return nil, plugin.ErrConsent
	}
	if _, err := s.o.Store.FindInstall(ctx, c.App, plugin.Scope(scope), owner, r.PluginID); err == nil {
		return nil, errs.Wrap(plugin.ErrConflict, "the plugin is installed already", errs.Public.Attr("The plugin is installed already."))
	} else if !errors.Is(err, plugin.ErrNotFound) {
		return nil, err
	}
	options, err := mergeOptions(v.Manifest.Options, r.Options)
	if err != nil {
		return nil, err
	}
	in := plugin.NewInstall(s.o.IDs.New(), c.App, plugin.Scope(scope), owner, r.PluginID, v.Version, options, !r.Disabled, c.Actor(), s.now())
	if err := s.o.Store.SaveInstall(ctx, in); err != nil {
		return nil, err
	}
	s.audit(ctx, AuditEvent{App: c.App, ActorKind: actorKind(c), ActorID: c.Actor(), Action: "install.create",
		Resource: "install", ResourceID: in.ID(), Outcome: "success", Attrs: map[string]any{"plugin": in.PluginID, "version": in.Version, "scope": scope}})
	return in, nil
}

func (s *Service) handleUpdate(ctx context.Context, r UpdateRequest) (*plugin.Install, error) {
	c := r.Caller
	in, err := s.changeable(ctx, c, r.InstallID)
	if err != nil {
		return nil, err
	}
	if r.Revision != 0 && r.Revision != in.Root.Version() {
		return nil, writ.Conflict("install", in.ID(), r.Revision)
	}
	if r.Change.Empty() {
		return in, nil
	}
	ch := r.Change
	var v plugin.Version
	if ch.Version != nil && *ch.Version != in.Version {
		sv, err := s.permitted(ctx, in, *ch.Version)
		if err != nil {
			return nil, err
		}
		if pin := sv.app.Pinned; pin != "" && pin != *ch.Version {
			return nil, plugin.Invalid("version", "the app pins version "+pin)
		}
		v = sv.version
		if v.Manifest.HasScripts() && !r.AcceptScripts {
			cur, err := s.o.Store.Version(ctx, in.PluginID, in.Version)
			if err != nil {
				return nil, err
			}
			if !cur.Manifest.HasScripts() {
				return nil, plugin.ErrConsent
			}
		}
	} else {
		v, err = s.o.Store.Version(ctx, in.PluginID, in.Version)
		if err != nil {
			return nil, err
		}
	}
	if ch.Options != nil {
		if ch.Options, err = mergeOptions(v.Manifest.Options, ch.Options); err != nil {
			return nil, err
		}
	}
	for tool, p := range ch.Permissions {
		if !plugin.ValidTool(tool) || p > plugin.Deny {
			return nil, plugin.Invalid("tool_permissions", "names a tool that is not valid: "+tool)
		}
		if _, ok := v.Manifest.Tool(tool); !ok && len(v.Manifest.Tools) > 0 {
			return nil, plugin.Invalid("tool_permissions", "the plugin has no tool "+tool)
		}
	}
	in.Apply(ch, c.Actor(), s.now())
	if err := s.o.Store.SaveInstall(ctx, in); err != nil {
		return nil, err
	}
	s.audit(ctx, AuditEvent{App: c.App, ActorKind: actorKind(c), ActorID: c.Actor(), Action: "install.update",
		Resource: "install", ResourceID: in.ID(), Outcome: "success", Attrs: map[string]any{"plugin": in.PluginID, "version": in.Version, "enabled": in.Enabled}})
	return in, nil
}

func (s *Service) handleUninstall(ctx context.Context, r UninstallRequest) (string, error) {
	c := r.Caller
	in, err := s.changeable(ctx, c, r.InstallID)
	if err != nil {
		return "", err
	}
	in.Remove(c.Actor(), s.now())
	if err := s.o.Store.DeleteApprovals(ctx, in.ID()); err != nil {
		return "", err
	}
	if err := s.o.Store.DeleteInstall(ctx, in); err != nil {
		return "", err
	}
	s.audit(ctx, AuditEvent{App: c.App, ActorKind: actorKind(c), ActorID: c.Actor(), Action: "install.delete",
		Resource: "install", ResourceID: in.ID(), Outcome: "success", Attrs: map[string]any{"plugin": in.PluginID}})
	return in.PluginID, nil
}

// changeable returns an install the caller may change: their own, or, for
// an owner or admin, their organization's. Agents change none.
func (s *Service) changeable(ctx context.Context, c Caller, id string) (*plugin.Install, error) {
	in, err := s.readable(ctx, c, id)
	if err != nil {
		return nil, err
	}
	if c.Agent != "" || in.Scope == plugin.OrgScope && !c.OrgAdmin(in.Owner) {
		return nil, errs.Wrap(plugin.ErrForbidden, "the caller may not change install "+id)
	}
	return in, nil
}

// SetCredential keeps a credential of an install, sealed.
func (s *Service) SetCredential(ctx context.Context, c Caller, installID, name, value string) error {
	_, err := s.commands().setCredential.Handle(ctx, SetCredentialRequest{
		Caller: c, InstallID: installID, Name: name, Value: value,
	})
	return err
}

func (s *Service) handleSetCredential(ctx context.Context, r SetCredentialRequest) (string, error) {
	c := r.Caller
	in, err := s.changeable(ctx, c, r.InstallID)
	if err != nil {
		return "", err
	}
	v, err := s.o.Store.Version(ctx, in.PluginID, in.Version)
	if err != nil {
		return "", err
	}
	if _, ok := v.Manifest.Credential(r.Name); !ok {
		return "", plugin.Invalid("name", "the plugin takes no credential "+r.Name)
	}
	if err := s.o.Store.SetCredential(ctx, in.ID(), r.Name, s.o.Sealer.Seal(r.Value, credentialAD(in.ID(), r.Name))); err != nil {
		return "", err
	}
	s.audit(ctx, AuditEvent{App: c.App, ActorKind: actorKind(c), ActorID: c.Actor(), Action: "credential.set",
		Resource: "install", ResourceID: in.ID(), Outcome: "success", Attrs: map[string]any{"name": r.Name}})
	return in.PluginID, nil
}

// DeleteCredential forgets a credential, or the OAuth sign-in under the
// name "oauth".
func (s *Service) DeleteCredential(ctx context.Context, c Caller, installID, name string) error {
	_, err := s.commands().deleteCredential.Handle(ctx, DeleteCredentialRequest{
		Caller: c, InstallID: installID, Name: name,
	})
	return err
}

func (s *Service) handleDeleteCredential(ctx context.Context, r DeleteCredentialRequest) (string, error) {
	c := r.Caller
	in, err := s.changeable(ctx, c, r.InstallID)
	if err != nil {
		return "", err
	}
	if err := s.o.Store.DeleteCredential(ctx, in.ID(), r.Name); err != nil {
		return "", err
	}
	s.audit(ctx, AuditEvent{App: c.App, ActorKind: actorKind(c), ActorID: c.Actor(), Action: "credential.delete",
		Resource: "install", ResourceID: in.ID(), Outcome: "success", Attrs: map[string]any{"name": r.Name}})
	return in.PluginID, nil
}

func credentialAD(installID, name string) string { return "credential:" + installID + ":" + name }

// credentials opens an install's credentials. The OAuth sign-in is not
// among them.
func (s *Service) credentials(ctx context.Context, installID string) (map[string]string, map[string]string, error) {
	sealed, err := s.o.Store.Credentials(ctx, installID)
	if err != nil {
		return nil, nil, err
	}
	open := make(map[string]string, len(sealed))
	for name, v := range sealed {
		if name == plugin.OAuthName {
			continue
		}
		plain, err := s.o.Sealer.Open(v, credentialAD(installID, name))
		if err != nil {
			return nil, nil, errs.Wrap(plugin.ErrCredentials, "credential "+name+" does not open: "+err.Error())
		}
		open[name] = plain
	}
	return open, sealed, nil
}

// signInTTL bounds a sign-in in progress.
const signInTTL = 10 * time.Minute

// pendingLogin keeps the approved target immutable across the browser trip.
type pendingLogin struct {
	Flow            *OAuthFlow
	Plugin, Version string
	Revision        int64
}

// StartAuthorization begins the OAuth sign-in of a remote plugin's install
// and returns the URL to open. The sign-in returns to returnURL, which
// must start with one of the app's return URLs, and the app there finishes
// it with CompleteAuthorization.
func (s *Service) StartAuthorization(ctx context.Context, c Caller, installID, returnURL string) (string, error) {
	return s.commands().startAuthorization.Handle(ctx, StartAuthorizationRequest{
		Caller: c, InstallID: installID, ReturnURL: returnURL,
	})
}

func (s *Service) handleStartAuthorization(ctx context.Context, r StartAuthorizationRequest) (string, error) {
	c := r.Caller
	if s.o.OAuth == nil || s.o.CallbackURL == "" {
		return "", errs.Wrap(plugin.ErrUnsupported, "OAuth sign-ins are not configured")
	}
	in, err := s.changeable(ctx, c, r.InstallID)
	if err != nil {
		return "", err
	}
	policy, err := s.policy(c.App)
	if err != nil {
		return "", err
	}
	if r.ReturnURL == "" {
		return "", plugin.Invalid("return_url", "is required: the app it names finishes the sign-in")
	}
	if !policy.allowsReturn(r.ReturnURL) {
		return "", plugin.Invalid("return_url", "is not one of the app's return URLs")
	}
	sv, err := s.permitted(ctx, in, in.Version)
	if err != nil {
		return "", err
	}
	v := sv.version
	if !v.Manifest.NeedsSignIn() {
		return "", plugin.Invalid("install_id", "the plugin takes no sign-in")
	}
	state := rand.Text()
	u, flow, err := s.o.OAuth.Begin(ctx, OAuthTarget{App: c.App, Plugin: in.PluginID, Server: v.Manifest.Server}, s.o.CallbackURL, state)
	if err != nil {
		return "", errs.Wrap(plugin.ErrAuthorization, err.Error())
	}
	sealed, err := s.sealOAuth(pendingLogin{Flow: flow, Plugin: in.PluginID, Version: in.Version, Revision: in.Root.Version()}, "oauth-flow:"+state)
	if err != nil {
		return "", err
	}
	err = s.o.Store.SaveAuthState(ctx, AuthState{
		State: state, InstallID: in.ID(), App: c.App, User: c.User, ReturnURL: r.ReturnURL,
		Flow: sealed, ExpiresAt: s.now().Add(signInTTL),
	})
	return u, err
}

func (p AppPolicy) allowsReturn(raw string) bool {
	return slices.ContainsFunc(p.ReturnURLs, func(prefix string) bool { return returnURLAllowed(raw, prefix) })
}

// returnURLAllowed reports whether a sign-in may return to raw under the
// app's prefix: the same scheme and host, no user info, and a path under
// the prefix's, at a segment boundary unless the prefix ends in a slash.
// A plain string prefix would let https://app.example.com match
// https://app.example.com.evil.net/ and https://app.example.com@evil.net/.
func returnURLAllowed(raw, prefix string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	p, err := url.Parse(prefix)
	if err != nil || !strings.EqualFold(u.Scheme, p.Scheme) || u.User != nil {
		return false
	}
	if p.Opaque != "" || u.Opaque != "" {
		return p.Opaque != "" && strings.HasPrefix(u.Opaque, p.Opaque) && strings.HasPrefix(raw, prefix)
	}
	if !strings.EqualFold(u.Host, p.Host) || strings.Contains(u.Path+"/", "/../") || strings.Contains(u.Path, `\`) {
		return false
	}
	switch {
	case p.Path == "" || strings.HasSuffix(p.Path, "/"):
		if !strings.HasPrefix(u.Path, p.Path) {
			return false
		}
	case u.Path != p.Path && !strings.HasPrefix(u.Path, p.Path+"/"):
		return false
	}
	return p.RawQuery == "" || strings.HasPrefix(u.RawQuery, p.RawQuery)
}

// ReturnAuthorization takes the authorization server's callback and returns
// where to send the browser: back to the app, with a ticket. It stores no
// token yet. Whoever opened the authorization URL need not be the user who
// started the sign-in, and only the app knows who is signed in there.
func (s *Service) ReturnAuthorization(ctx context.Context, state, code, failure string) (*url.URL, error) {
	return s.commands().returnAuthorization.Handle(ctx, ReturnAuthorizationRequest{
		State: state, Code: code, Failure: failure,
	})
}

func (s *Service) handleReturnAuthorization(ctx context.Context, r ReturnAuthorizationRequest) (*url.URL, error) {
	st, err := s.o.Store.AuthState(ctx, r.State)
	if err != nil {
		return nil, errs.Wrap(plugin.ErrAuthorization, "unknown sign-in state")
	}
	back := func(outcome, ticket string) *url.URL {
		// The app's allowed destinations may have changed since sign-in began.
		if st.ReturnURL == "" || !s.o.Apps[st.App].allowsReturn(st.ReturnURL) {
			return nil
		}
		u, err := url.Parse(st.ReturnURL)
		if err != nil {
			return nil
		}
		q := u.Query()
		q.Set("berth_install", st.InstallID)
		q.Set("berth_auth", outcome)
		if ticket != "" {
			q.Set("berth_ticket", ticket)
		}
		u.RawQuery = q.Encode()
		return u
	}
	if !s.now().Before(st.ExpiresAt) {
		return back("expired", ""), errs.Wrap(plugin.ErrAuthorization, "the sign-in expired")
	}
	if r.Failure != "" || r.Code == "" {
		// A refused sign-in is over.
		if _, err := s.o.Store.TakeAuthState(ctx, r.State); err != nil {
			return nil, errs.Wrap(plugin.ErrAuthorization, "unknown sign-in state")
		}
		return back("denied", ""), errs.Wrap(plugin.ErrAuthorization, "the authorization server refused: "+r.Failure)
	}
	u := back("confirm", r.State+"."+s.o.Sealer.Seal(r.Code, codeAD(r.State)))
	if u == nil {
		return nil, errs.Wrap(plugin.ErrAuthorization, "the sign-in has no app to return to")
	}
	return u, nil
}

func codeAD(state string) string { return "oauth-code:" + state }

// CompleteAuthorization finishes the sign-in whose ticket the browser
// brought back. c must be the user who started it: a ticket that came of
// someone else's consent is worth nothing in their own session.
func (s *Service) CompleteAuthorization(ctx context.Context, c Caller, installID, ticket string) error {
	_, err := s.commands().completeAuthorization.Handle(ctx, CompleteAuthorizationRequest{
		Caller: c, InstallID: installID, Ticket: ticket,
	})
	return err
}

func (s *Service) handleCompleteAuthorization(ctx context.Context, r CompleteAuthorizationRequest) (struct{}, error) {
	c := r.Caller
	state, sealed, _ := strings.Cut(r.Ticket, ".")
	st, err := s.o.Store.AuthState(ctx, state)
	if err != nil {
		return struct{}{}, errs.Wrap(plugin.ErrAuthorization, "unknown sign-in state")
	}
	if c.User == "" || c.Agent != "" || c.User != st.User || c.App != st.App || r.InstallID != st.InstallID {
		return struct{}{}, errs.Wrap(plugin.ErrAuthorization, "the sign-in was started by someone else",
			errs.Public.Attr("You did not start this sign-in, so nothing was connected."))
	}
	in, err := s.changeable(ctx, c, st.InstallID)
	if err != nil {
		return struct{}{}, err
	}
	code, err := s.o.Sealer.Open(sealed, codeAD(state))
	if err != nil || code == "" {
		return struct{}{}, errs.Wrap(plugin.ErrAuthorization, "the ticket does not open")
	}
	// Claim the sign-in, which only one request may finish.
	if st, err = s.o.Store.TakeAuthState(ctx, state); err != nil {
		return struct{}{}, errs.Wrap(plugin.ErrAuthorization, "unknown sign-in state")
	}
	if !s.now().Before(st.ExpiresAt) {
		return struct{}{}, errs.Wrap(plugin.ErrAuthorization, "the sign-in expired")
	}
	var login pendingLogin
	if err := s.openOAuth(st.Flow, "oauth-flow:"+state, &login); err != nil || login.Flow == nil || s.o.OAuth == nil {
		return struct{}{}, plugin.ErrAuthorization
	}
	if in.PluginID != login.Plugin || in.Version != login.Version || in.Root.Version() != login.Revision {
		return struct{}{}, plugin.ErrAuthorization
	}
	check := func(ctx context.Context) (OAuthTarget, error) {
		sv, err := s.permitted(ctx, in, in.Version)
		if err != nil {
			return OAuthTarget{}, err
		}
		m := sv.version.Manifest
		if !m.NeedsSignIn() || m.Server.URL != login.Flow.Resource {
			return OAuthTarget{}, plugin.ErrAuthorization
		}
		return OAuthTarget{App: st.App, Plugin: in.PluginID, Server: m.Server}, nil
	}
	if _, err := check(ctx); err != nil {
		return struct{}{}, err
	}
	tok, err := s.o.OAuth.Exchange(ctx, login.Flow, code)
	if err != nil {
		return struct{}{}, errs.Wrap(plugin.ErrAuthorization, err.Error())
	}
	// Do not hold a database connection while the provider is responding.
	if _, err := s.commands().finishAuthorization.Handle(ctx, finishAuthorizationCmd{
		state: st, login: login, token: tok, check: check,
	}); err != nil {
		return struct{}{}, err
	}
	return struct{}{}, nil
}

func (s *Service) handleFinishAuthorization(ctx context.Context, r finishAuthorizationCmd) (struct{}, error) {
	if err := s.o.Store.FinishAuthState(ctx, r.state.State, r.state.InstallID, r.login.Revision); err != nil {
		if errors.Is(err, plugin.ErrNotFound) {
			return struct{}{}, plugin.ErrAuthorization
		}
		return struct{}{}, err
	}
	target, err := r.check(ctx)
	if err != nil {
		return struct{}{}, err
	}
	if !r.token.matches(target) {
		return struct{}{}, plugin.ErrAuthorization
	}
	if err := s.saveToken(ctx, r.state.InstallID, r.token); err != nil {
		return struct{}{}, err
	}
	s.audit(ctx, AuditEvent{App: r.state.App, ActorKind: "user", ActorID: r.state.User, Action: "install.sign_in",
		Resource: "install", ResourceID: r.state.InstallID, Outcome: "success"})
	return struct{}{}, nil
}

// sealOAuth keeps the JSON for flows and tokens inside the sealing boundary.
func (s *Service) sealOAuth(v any, ad string) (string, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	return s.o.Sealer.Seal(string(raw), ad), nil
}

func (s *Service) openOAuth(sealed, ad string, v any) error {
	raw, err := s.o.Sealer.Open(sealed, ad)
	if err != nil {
		return err
	}
	return json.Unmarshal([]byte(raw), v)
}

func (s *Service) saveToken(ctx context.Context, installID string, t Token) error {
	sealed, err := s.sealOAuth(t, credentialAD(installID, plugin.OAuthName))
	if err != nil {
		return err
	}
	return s.o.Store.SetCredential(ctx, installID, plugin.OAuthName, sealed)
}

// refreshTimeout bounds renewing an install's OAuth tokens, which holds a
// lock on the install's sign-in.
const refreshTimeout = 30 * time.Second

// errSignInExpired is a sign-in that cannot be renewed.
func errSignInExpired(detail string) error {
	return errs.Wrap(plugin.ErrCredentials, detail, errs.Public.Attr("The plugin's sign-in expired. Sign in again."))
}

// openToken opens an install's sealed OAuth tokens.
func (s *Service) openToken(installID, sealed string) (Token, error) {
	var t Token
	if err := s.openOAuth(sealed, credentialAD(installID, plugin.OAuthName), &t); err != nil {
		return Token{}, errs.Wrap(plugin.ErrCredentials, err.Error())
	}
	return t, nil
}

// A version change must never forward a bearer token to another resource.
func (t Token) matches(target OAuthTarget) bool {
	if t.Resource != "" && t.Resource != target.Server.URL {
		return false
	}
	if b := t.Binding; b != nil {
		o := target.Server.Auth.OAuth
		return o != nil && b.App == target.App && b.Plugin == target.Plugin && o.ClientID == t.ClientID && b.Issuer == o.Issuer && slices.Equal(b.Scopes, o.Scopes)
	}
	return true
}

// fresh reports whether an access token outlives the next minute.
func (s *Service) fresh(t Token) bool {
	return t.Expiry.IsZero() || s.now().Add(time.Minute).Before(t.Expiry)
}

// token returns an install's OAuth access token, renewed when it is about
// to expire, or "" without a sign-in.
//
// Authorization servers rotate a public client's refresh token on each use
// and may revoke the whole sign-in when a spent one comes back. So renewals
// of an install run one at a time: concurrent calls in this replica share
// one, and each holds the sign-in's row lock and renews from the tokens it
// reads under it, which another replica may have renewed meanwhile.
func (s *Service) token(ctx context.Context, installID string, sealed map[string]string, target OAuthTarget) (string, error) {
	v, ok := sealed[plugin.OAuthName]
	if !ok {
		return "", nil
	}
	t, err := s.openToken(installID, v)
	if err != nil {
		return "", err
	}
	if !t.matches(target) {
		return "", errSignInExpired("the plugin authorization changed")
	}
	if s.fresh(t) {
		return t.Access, nil
	}
	if t.Refresh == "" || s.o.OAuth == nil {
		return "", errSignInExpired("the sign-in expired")
	}
	// The renewal outlives a caller that gives up: the others wait for it,
	// and the rotated tokens must be kept.
	work := context.WithoutCancel(ctx)
	return s.refreshes.Do(ctx, installID, func(context.Context) (string, error) {
		ctx, cancel := context.WithTimeout(work, refreshTimeout)
		defer cancel()
		return s.renewToken(ctx, installID, target)
	})
}

// renewToken renews an install's OAuth tokens under its sign-in's row lock,
// unless they were renewed meanwhile.
func (s *Service) renewToken(ctx context.Context, installID string, target OAuthTarget) (string, error) {
	return s.commands().renewToken.Handle(ctx, renewTokenCmd{installID: installID, target: target})
}

func (s *Service) handleRenewToken(ctx context.Context, r renewTokenCmd) (string, error) {
	sealed, err := s.o.Store.LockCredential(ctx, r.installID, plugin.OAuthName)
	if errors.Is(err, plugin.ErrNotFound) {
		return "", errSignInExpired("signed out")
	}
	if err != nil {
		return "", err
	}
	t, err := s.openToken(r.installID, sealed)
	if err != nil {
		return "", err
	}
	if !t.matches(r.target) {
		return "", errSignInExpired("the plugin authorization changed")
	}
	if s.fresh(t) {
		return t.Access, nil
	}
	if t.Refresh == "" {
		return "", errSignInExpired("the sign-in expired")
	}
	nt, err := s.o.OAuth.Refresh(ctx, t)
	if err != nil {
		return "", errSignInExpired("refresh: " + err.Error())
	}
	if err := s.saveToken(ctx, r.installID, nt); err != nil {
		return "", err
	}
	return nt.Access, nil
}

// mergeOptions sets options over the defaults the manifest declares.
func mergeOptions(defaults, set map[string]any) (map[string]any, error) {
	out := make(map[string]any, len(defaults)+len(set))
	maps.Copy(out, defaults)
	for k, v := range set {
		if k == "" || len(k) > 64 {
			return nil, plugin.Invalid("options", "option names are 1 to 64 characters")
		}
		out[k] = v
	}
	raw, err := json.Marshal(out)
	if err != nil {
		return nil, plugin.Invalid("options", err.Error())
	}
	if len(raw) > maxOptions {
		return nil, plugin.Invalid("options", "are larger than 64 KiB")
	}
	return out, nil
}
