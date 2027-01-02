// Package persistence keeps berth's data in PostgreSQL through cask: the
// market's sources, plugins and versions, the apps' decisions, installs and
// their sealed credentials, sign-ins in progress and approvals.
package persistence

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/luminyra/berth/internal/application/plugins"
	"github.com/luminyra/berth/internal/domain/plugin"
	"github.com/luminyra/cask"
	"github.com/luminyra/writ"
)

// Store implements plugins.Store.
type Store struct{ db *cask.DB }

var _ plugins.Store = (*Store)(nil)

// New keeps berth's data in db, which must be migrated with migrations.FS.
func New(db *cask.DB) *Store { return &Store{db: db} }

// Tx runs fn in a transaction, joining the one ctx carries.
func (s *Store) Tx(ctx context.Context, fn func(ctx context.Context) error) error {
	return s.db.Tx(ctx, fn)
}

func notFound(err error) error {
	if errors.Is(err, cask.ErrNotFound) {
		return plugin.ErrNotFound
	}
	return err
}

func nullTime(t time.Time) sql.NullTime { return sql.NullTime{Time: t, Valid: !t.IsZero()} }

func timeOf(t sql.NullTime) time.Time {
	if !t.Valid {
		return time.Time{}
	}
	return t.Time.UTC()
}

// Sources.

type sourcePO struct {
	ID        string       `db:"id"`
	URL       string       `db:"url"`
	NPMURL    string       `db:"npm_url"`
	DistURL   string       `db:"dist_url"`
	Trusted   bool         `db:"trusted"`
	SyncedAt  sql.NullTime `db:"synced_at"`
	SyncError string       `db:"sync_error"`
}

const sourceColumns = "id, url, npm_url, dist_url, trusted, synced_at, sync_error"

func (po sourcePO) domain() plugin.Source {
	return plugin.Source{ID: po.ID, URL: po.URL, NPMURL: po.NPMURL, DistURL: po.DistURL, Trusted: po.Trusted, SyncedAt: timeOf(po.SyncedAt), SyncError: po.SyncError}
}

func (s *Store) SaveSource(ctx context.Context, src *plugin.Source) error {
	_, err := s.db.Exec(ctx, `INSERT INTO sources (`+sourceColumns+`) VALUES (@id, @url, @npm, @dist, @trusted, @synced, @error)
		ON CONFLICT (id) DO UPDATE SET url = EXCLUDED.url, npm_url = EXCLUDED.npm_url, dist_url = EXCLUDED.dist_url,
		trusted = EXCLUDED.trusted, synced_at = EXCLUDED.synced_at, sync_error = EXCLUDED.sync_error`,
		cask.Args{"id": src.ID, "url": src.URL, "npm": src.NPMURL, "dist": src.DistURL, "trusted": src.Trusted, "synced": nullTime(src.SyncedAt), "error": src.SyncError})
	return err
}

// A sync works from a snapshot. Never publish with stale trust or put
// back a registry that the operator removed while it was being fetched.
const sameSource = "id = @id AND url = @url AND npm_url = @npm AND dist_url = @dist AND trusted = @trusted"

func sourceArgs(src plugin.Source) cask.Args {
	return cask.Args{"id": src.ID, "url": src.URL, "npm": src.NPMURL, "dist": src.DistURL, "trusted": src.Trusted}
}

func (s *Store) LockSource(ctx context.Context, src plugin.Source) error {
	_, err := s.db.Get[int](ctx, "SELECT 1 FROM sources WHERE "+sameSource+" FOR SHARE", sourceArgs(src))
	return notFound(err)
}

func (s *Store) FinishSync(ctx context.Context, src plugin.Source) error {
	args := sourceArgs(src)
	args["synced"], args["error"] = src.SyncedAt, src.SyncError
	res, err := s.db.Exec(ctx, "UPDATE sources SET synced_at = @synced, sync_error = @error WHERE "+sameSource, args)
	return affected(res, err)
}

func (s *Store) Source(ctx context.Context, id string) (plugin.Source, error) {
	po, err := s.db.Get[sourcePO](ctx, "SELECT "+sourceColumns+" FROM sources WHERE id = @id", cask.Args{"id": id})
	return po.domain(), notFound(err)
}

func (s *Store) Sources(ctx context.Context) ([]plugin.Source, error) {
	pos, err := s.db.List[sourcePO](ctx, "SELECT "+sourceColumns+" FROM sources ORDER BY id")
	out := make([]plugin.Source, len(pos))
	for i, po := range pos {
		out[i] = po.domain()
	}
	return out, err
}

func (s *Store) DeleteSource(ctx context.Context, id string) error {
	res, err := s.db.Exec(ctx, "DELETE FROM sources WHERE id = @id", cask.Args{"id": id})
	return affected(res, err)
}

func affected(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return plugin.ErrNotFound
	}
	return nil
}

// Plugins and versions.

type pluginPO struct {
	ID        string                       `db:"id"`
	Package   string                       `db:"package"`
	Name      string                       `db:"name"`
	Runtime   string                       `db:"runtime"`
	Kind      string                       `db:"kind"`
	Summary   string                       `db:"summary"`
	Summaries cask.JSON[map[string]string] `db:"summaries"`
	Icon      string                       `db:"icon"`
	Latest    string                       `db:"latest"`
	SourceID  string                       `db:"source_id"`
	ownerPO

	HasScripts    bool   `db:"has_scripts"`
	SuspendReason string `db:"suspend_reason"`
}

// ownerPO is whose plugin it is, read with the plugin or its versions.
type ownerPO struct {
	OwnerApp           string `db:"owner_app_id"`
	Suspended          bool   `db:"suspended"`
	PublisherID        string `db:"publisher_id"`
	PublisherUser      string `db:"publisher_user"`
	PublisherName      string `db:"publisher_name"`
	PublisherOfficial  bool   `db:"publisher_official"`
	PublisherVerified  bool   `db:"publisher_verified"`
	PublisherSuspended bool   `db:"publisher_suspended"`
}

func (po ownerPO) publisher() plugin.Publisher {
	return plugin.Publisher{ID: po.PublisherID, App: po.OwnerApp, User: po.PublisherUser, Name: po.PublisherName,
		Official: po.PublisherOfficial, Verified: po.PublisherVerified, Suspended: po.PublisherSuspended}
}

// What a plugin is saved with. Its owner, publisher and suspension are set
// apart, so that writing a listing cannot change them.
const pluginFields = "id, package, name, runtime, kind, summary, summaries, icon, latest, source_id, has_scripts"

const (
	ownerColumns = `p.owner_app_id, p.suspended, COALESCE(b.id, '') AS publisher_id, COALESCE(b.user_id, '') AS publisher_user,
		COALESCE(b.name, '') AS publisher_name, COALESCE(b.official, false) AS publisher_official,
		COALESCE(b.verified, false) AS publisher_verified, COALESCE(b.suspended, false) AS publisher_suspended`
	pluginColumns = `p.id, p.package, p.name, p.runtime, p.kind, p.summary, p.summaries, p.icon, p.latest, p.source_id, p.has_scripts,
		p.suspend_reason, ` + ownerColumns
	pluginTables = " FROM plugins p LEFT JOIN publishers b ON b.id = p.publisher_id "
	selectPlugin = "SELECT " + pluginColumns + pluginTables
)

func (po pluginPO) domain() plugin.Plugin {
	return plugin.Plugin{ID: po.ID, Package: po.Package, Name: po.Name, Runtime: plugin.Runtime(po.Runtime), Kind: po.Kind,
		Summary: po.Summary, Summaries: po.Summaries.V, Icon: po.Icon, Latest: po.Latest, SourceID: po.SourceID,
		OwnerApp: po.OwnerApp, Publisher: po.publisher(), HasScripts: po.HasScripts, Suspended: po.Suspended, SuspendReason: po.SuspendReason}
}

func (s *Store) SavePlugin(ctx context.Context, p plugin.Plugin) error {
	summaries := p.Summaries
	if summaries == nil {
		summaries = map[string]string{}
	}
	_, err := s.db.Exec(ctx, `INSERT INTO plugins (`+pluginFields+`) VALUES (@id, @package, @name, @runtime, @kind, @summary, @summaries, @icon, @latest, @source, @scripts)
		ON CONFLICT (id) DO UPDATE SET package = EXCLUDED.package, name = EXCLUDED.name, runtime = EXCLUDED.runtime, kind = EXCLUDED.kind,
		summary = EXCLUDED.summary, summaries = EXCLUDED.summaries, icon = EXCLUDED.icon, latest = EXCLUDED.latest, source_id = EXCLUDED.source_id,
		has_scripts = EXCLUDED.has_scripts`,
		cask.Args{"id": p.ID, "package": p.Package, "name": p.Name, "runtime": string(p.Runtime), "kind": p.Kind, "summary": p.Summary,
			"summaries": cask.JSON[map[string]string]{V: summaries}, "icon": p.Icon, "latest": p.Latest, "source": p.SourceID, "scripts": p.HasScripts})
	return err
}

func (s *Store) Plugin(ctx context.Context, id string) (plugin.Plugin, error) {
	return s.plugin(ctx, "WHERE p.id = @id", cask.Args{"id": id})
}

func (s *Store) plugin(ctx context.Context, where string, args cask.Args) (plugin.Plugin, error) {
	po, err := s.db.Get[pluginPO](ctx, selectPlugin+where, args)
	return po.domain(), notFound(err)
}

func (s *Store) plugins(ctx context.Context, where string, args cask.Args) ([]plugin.Plugin, error) {
	pos, err := s.db.List[pluginPO](ctx, selectPlugin+where, args)
	out := make([]plugin.Plugin, len(pos))
	for i, po := range pos {
		out[i] = po.domain()
	}
	return out, err
}

func (s *Store) Plugins(ctx context.Context) ([]plugin.Plugin, error) {
	return s.plugins(ctx, "WHERE p.owner_app_id = @app ORDER BY p.id", cask.Args{"app": ""})
}

type versionPO struct {
	versionStatePO

	Manifest   cask.JSON[plugin.Manifest] `db:"manifest"`
	HookSecret string                     `db:"hook_secret"`
}

// versionStatePO is a version without its manifest, which can be large.
type versionStatePO struct {
	PluginID      string       `db:"plugin_id"`
	Version       string       `db:"version"`
	Integrity     string       `db:"integrity"`
	PackageDigest string       `db:"package_digest"`
	Review        string       `db:"review"`
	ReviewNote    string       `db:"review_note"`
	CreatedAt     time.Time    `db:"created_at"`
	ReviewedAt    sql.NullTime `db:"reviewed_at"`
	ownerPO
}

const (
	versionFields = "plugin_id, version, integrity, package_digest, review, review_note, manifest, hook_secret, created_at"
	versionState  = `v.plugin_id, v.version, v.integrity, v.package_digest, v.review, v.review_note, v.created_at, v.reviewed_at, ` + ownerColumns
	versionTables = " FROM versions v JOIN plugins p ON p.id = v.plugin_id LEFT JOIN publishers b ON b.id = p.publisher_id "
	selectVersion = "SELECT v.manifest, v.hook_secret, " + versionState + versionTables
)

func (po versionPO) domain() plugin.Version {
	m, v := po.Manifest.V, po.versionStatePO.domain()
	v.Manifest, v.HookSecret = &m, po.HookSecret
	return v
}

func (po versionStatePO) domain() plugin.Version {
	return plugin.Version{PluginID: po.PluginID, Version: po.Version, Integrity: po.Integrity, PackageDigest: po.PackageDigest, Review: plugin.Review(po.Review),
		ReviewNote: po.ReviewNote, CreatedAt: po.CreatedAt.UTC(), ReviewedAt: timeOf(po.ReviewedAt),
		OwnerApp: po.OwnerApp, Publisher: po.publisher(), Stopped: po.Suspended || po.PublisherSuspended}
}

func (s *Store) versions(ctx context.Context, where string, args cask.Args) ([]plugin.Version, error) {
	pos, err := s.db.List[versionPO](ctx, selectVersion+where, args)
	out := make([]plugin.Version, len(pos))
	for i, po := range pos {
		out[i] = po.domain()
	}
	return out, err
}

func (s *Store) AddVersion(ctx context.Context, v plugin.Version) error {
	if _, err := s.db.Exec(ctx, `INSERT INTO plugins (id, name, runtime) VALUES (@id, @name, @runtime) ON CONFLICT (id) DO NOTHING`,
		cask.Args{"id": v.PluginID, "name": v.Manifest.Name, "runtime": string(v.Manifest.Runtime)}); err != nil {
		return err
	}
	_, err := s.db.Exec(ctx, `INSERT INTO versions (`+versionFields+`) VALUES (@plugin, @version, @integrity, @digest, @review, @note, @manifest, @secret, @created)`,
		cask.Args{"plugin": v.PluginID, "version": v.Version, "integrity": v.Integrity, "digest": v.PackageDigest, "review": string(v.Review), "note": v.ReviewNote,
			"manifest": cask.JSON[plugin.Manifest]{V: *v.Manifest}, "secret": v.HookSecret, "created": v.CreatedAt})
	if errors.Is(err, cask.ErrConflict) {
		return plugin.ErrConflict
	}
	return err
}

func (s *Store) Version(ctx context.Context, pluginID, version string) (plugin.Version, error) {
	po, err := s.db.Get[versionPO](ctx, selectVersion+"WHERE v.plugin_id = @plugin AND v.version = @version",
		cask.Args{"plugin": pluginID, "version": version})
	if err != nil {
		return plugin.Version{}, notFound(err)
	}
	return po.domain(), nil
}

func (s *Store) Versions(ctx context.Context, pluginID string) ([]plugin.Version, error) {
	return s.versions(ctx, "WHERE v.plugin_id = @plugin ORDER BY v.created_at DESC, v.version DESC", cask.Args{"plugin": pluginID})
}

func (s *Store) InstalledVersions(ctx context.Context, installs []*plugin.Install) ([]plugin.Version, error) {
	type ref struct {
		PluginID string `json:"plugin_id"`
		Version  string `json:"version"`
	}
	refs := make([]ref, len(installs))
	for i, in := range installs {
		refs[i] = ref{in.PluginID, in.Version}
	}
	return s.versions(ctx, `WHERE (v.plugin_id, v.version) IN
		(SELECT plugin_id, version FROM jsonb_to_recordset(@refs) AS r (plugin_id TEXT, version TEXT))`, cask.Args{"refs": cask.JSON[[]ref]{V: refs}})
}

func (s *Store) SetReview(ctx context.Context, pluginID, version string, review plugin.Review, note string) error {
	res, err := s.db.Exec(ctx, "UPDATE versions SET review = @review, review_note = @note WHERE plugin_id = @plugin AND version = @version",
		cask.Args{"plugin": pluginID, "version": version, "review": string(review), "note": note})
	return affected(res, err)
}

// App decisions.

type appPluginPO struct {
	App         string                                  `db:"app_id"`
	PluginID    string                                  `db:"plugin_id"`
	Allowed     bool                                    `db:"allowed"`
	Pinned      string                                  `db:"pinned"`
	Permissions cask.JSON[map[string]plugin.Permission] `db:"permissions"`
}

const appPluginColumns = "app_id, plugin_id, allowed, pinned, permissions"

func (po appPluginPO) domain() plugin.AppPlugin {
	return plugin.AppPlugin{App: po.App, PluginID: po.PluginID, Allowed: po.Allowed, Pinned: po.Pinned, Permissions: po.Permissions.V}
}

func (s *Store) AppPlugin(ctx context.Context, app, pluginID string) (plugin.AppPlugin, bool, error) {
	po, err := s.db.Get[appPluginPO](ctx, "SELECT "+appPluginColumns+" FROM app_plugins WHERE app_id = @app AND plugin_id = @plugin",
		cask.Args{"app": app, "plugin": pluginID})
	if errors.Is(err, cask.ErrNotFound) {
		return plugin.AppPlugin{App: app, PluginID: pluginID}, false, nil
	}
	if err != nil {
		return plugin.AppPlugin{}, false, err
	}
	return po.domain(), true, nil
}

func (s *Store) AppPlugins(ctx context.Context, app string, pluginIDs ...string) ([]plugin.AppPlugin, error) {
	q, args := "SELECT "+appPluginColumns+" FROM app_plugins WHERE app_id = @app", cask.Args{"app": app}
	if len(pluginIDs) > 0 {
		q += " AND plugin_id IN (@plugins)"
		args["plugins"] = pluginIDs
	}
	pos, err := s.db.List[appPluginPO](ctx, q+" ORDER BY plugin_id", args)
	out := make([]plugin.AppPlugin, len(pos))
	for i, po := range pos {
		out[i] = po.domain()
	}
	return out, err
}

func (s *Store) SaveAppPlugin(ctx context.Context, a plugin.AppPlugin) error {
	perms := a.Permissions
	if perms == nil {
		perms = map[string]plugin.Permission{}
	}
	_, err := s.db.Exec(ctx, `INSERT INTO app_plugins (`+appPluginColumns+`) VALUES (@app, @plugin, @allowed, @pinned, @perms)
		ON CONFLICT (app_id, plugin_id) DO UPDATE SET allowed = EXCLUDED.allowed, pinned = EXCLUDED.pinned, permissions = EXCLUDED.permissions`,
		cask.Args{"app": a.App, "plugin": a.PluginID, "allowed": a.Allowed, "pinned": a.Pinned, "perms": cask.JSON[map[string]plugin.Permission]{V: perms}})
	return err
}

// Installs.

type installPO struct {
	ID            string                                  `db:"id"`
	App           string                                  `db:"app_id"`
	Scope         string                                  `db:"scope"`
	Owner         string                                  `db:"owner_id"`
	PluginID      string                                  `db:"plugin_id"`
	Version       string                                  `db:"version"`
	Enabled       bool                                    `db:"enabled"`
	Options       cask.JSON[map[string]any]               `db:"options"`
	Permissions   cask.JSON[map[string]plugin.Permission] `db:"permissions"`
	AgentsDefault bool                                    `db:"agents_default"`
	Agents        cask.JSON[map[string]bool]              `db:"agents"`
	Revision      int64                                   `db:"revision"`
	CreatedAt     time.Time                               `db:"created_at"`
	UpdatedAt     time.Time                               `db:"updated_at"`
}

const installColumns = "id, app_id, scope, owner_id, plugin_id, version, enabled, options, permissions, agents_default, agents, revision, created_at, updated_at"

func (po installPO) domain() *plugin.Install {
	in := &plugin.Install{
		Root: writ.LoadRoot(po.ID, po.Revision), App: po.App, Scope: plugin.Scope(po.Scope), Owner: po.Owner, PluginID: po.PluginID,
		Version: po.Version, Enabled: po.Enabled, Options: po.Options.V, Permissions: po.Permissions.V, AgentsDefault: po.AgentsDefault,
		Agents: po.Agents.V, CreatedAt: po.CreatedAt.UTC(), UpdatedAt: po.UpdatedAt.UTC(),
	}
	if in.Options == nil {
		in.Options = map[string]any{}
	}
	if in.Permissions == nil {
		in.Permissions = map[string]plugin.Permission{}
	}
	if in.Agents == nil {
		in.Agents = map[string]bool{}
	}
	return in
}

func (s *Store) SaveInstall(ctx context.Context, in *plugin.Install) error {
	args := cask.Args{
		"id": in.ID(), "app": in.App, "scope": string(in.Scope), "owner": in.Owner, "plugin": in.PluginID, "version": in.Version,
		"enabled": in.Enabled, "options": cask.JSON[map[string]any]{V: in.Options}, "perms": cask.JSON[map[string]plugin.Permission]{V: in.Permissions},
		"agents_default": in.AgentsDefault, "agents": cask.JSON[map[string]bool]{V: in.Agents}, "revision": in.Next(),
		"prev": in.Root.Version(), "created": in.CreatedAt, "updated": in.UpdatedAt,
	}
	if in.Root.Version() == 0 {
		_, err := s.db.Exec(ctx, `INSERT INTO installs (`+installColumns+`) VALUES (@id, @app, @scope, @owner, @plugin, @version, @enabled,
			@options, @perms, @agents_default, @agents, @revision, @created, @updated)`, args)
		if errors.Is(err, cask.ErrConflict) {
			return plugin.ErrConflict
		}
		if err != nil {
			return err
		}
	} else {
		res, err := s.db.Exec(ctx, `UPDATE installs SET version = @version, enabled = @enabled, options = @options, permissions = @perms,
			agents_default = @agents_default, agents = @agents, revision = @revision, updated_at = @updated WHERE id = @id AND revision = @prev`, args)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return writ.Conflict("install", in.ID(), in.Root.Version())
		}
	}
	writ.Track(ctx, &in.Root)
	return nil
}

func (s *Store) DeleteInstall(ctx context.Context, in *plugin.Install) error {
	res, err := s.db.Exec(ctx, "DELETE FROM installs WHERE id = @id", cask.Args{"id": in.ID()})
	if err := affected(res, err); err != nil {
		return err
	}
	writ.Track(ctx, &in.Root)
	return nil
}

func (s *Store) Install(ctx context.Context, id string) (*plugin.Install, error) {
	po, err := s.db.Get[installPO](ctx, "SELECT "+installColumns+" FROM installs WHERE id = @id", cask.Args{"id": id})
	if err != nil {
		return nil, notFound(err)
	}
	return po.domain(), nil
}

func (s *Store) FindInstall(ctx context.Context, app string, scope plugin.Scope, owner, pluginID string) (*plugin.Install, error) {
	po, err := s.db.Get[installPO](ctx, "SELECT "+installColumns+" FROM installs WHERE app_id = @app AND scope = @scope AND owner_id = @owner AND plugin_id = @plugin",
		cask.Args{"app": app, "scope": string(scope), "owner": owner, "plugin": pluginID})
	if err != nil {
		return nil, notFound(err)
	}
	return po.domain(), nil
}

func (s *Store) Installs(ctx context.Context, app string, owners ...plugins.Owner) ([]*plugin.Install, error) {
	var out []*plugin.Install
	for _, o := range owners {
		pos, err := s.db.List[installPO](ctx, "SELECT "+installColumns+" FROM installs WHERE app_id = @app AND scope = @scope AND owner_id = @owner ORDER BY plugin_id",
			cask.Args{"app": app, "scope": string(o.Scope), "owner": o.ID})
		if err != nil {
			return nil, err
		}
		for _, po := range pos {
			out = append(out, po.domain())
		}
	}
	return out, nil
}

func (s *Store) InstallsOf(ctx context.Context, app, pluginID string) ([]*plugin.Install, error) {
	pos, err := s.db.List[installPO](ctx, "SELECT "+installColumns+" FROM installs WHERE app_id = @app AND plugin_id = @plugin AND enabled ORDER BY id",
		cask.Args{"app": app, "plugin": pluginID})
	out := make([]*plugin.Install, len(pos))
	for i, po := range pos {
		out[i] = po.domain()
	}
	return out, err
}

// Credentials.

func (s *Store) SetCredential(ctx context.Context, installID, name, sealed string) error {
	_, err := s.db.Exec(ctx, `INSERT INTO credentials (install_id, name, sealed, updated_at) VALUES (@install, @name, @sealed, now())
		ON CONFLICT (install_id, name) DO UPDATE SET sealed = EXCLUDED.sealed, updated_at = now()`,
		cask.Args{"install": installID, "name": name, "sealed": sealed})
	return err
}

type credentialPO struct {
	Name   string `db:"name"`
	Sealed string `db:"sealed"`
}

func (s *Store) Credentials(ctx context.Context, installID string) (map[string]string, error) {
	pos, err := s.db.List[credentialPO](ctx, "SELECT name, sealed FROM credentials WHERE install_id = @install", cask.Args{"install": installID})
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(pos))
	for _, po := range pos {
		out[po.Name] = po.Sealed
	}
	return out, nil
}

func (s *Store) LockCredential(ctx context.Context, installID, name string) (string, error) {
	po, err := s.db.Get[credentialPO](ctx, "SELECT name, sealed FROM credentials WHERE install_id = @install AND name = @name FOR UPDATE",
		cask.Args{"install": installID, "name": name})
	return po.Sealed, notFound(err)
}

func (s *Store) DeleteCredential(ctx context.Context, installID, name string) error {
	res, err := s.db.Exec(ctx, "DELETE FROM credentials WHERE install_id = @install AND name = @name", cask.Args{"install": installID, "name": name})
	return affected(res, err)
}

// Sign-ins.

type authStatePO struct {
	State     string    `db:"state"`
	InstallID string    `db:"install_id"`
	App       string    `db:"app_id"`
	User      string    `db:"user_id"`
	Flow      string    `db:"flow"`
	ReturnURL string    `db:"return_url"`
	ExpiresAt time.Time `db:"expires_at"`
}

func (s *Store) SaveAuthState(ctx context.Context, a plugins.AuthState) error {
	_, err := s.db.Exec(ctx, `INSERT INTO oauth_states (state, install_id, app_id, user_id, flow, return_url, expires_at)
		VALUES (@state, @install, @app, @user, @flow, @return, @expires)
		ON CONFLICT (install_id) WHERE claimed IS NOT NULL DO UPDATE SET
			state=EXCLUDED.state, app_id=EXCLUDED.app_id, user_id=EXCLUDED.user_id,
			flow=EXCLUDED.flow, return_url=EXCLUDED.return_url, expires_at=EXCLUDED.expires_at, claimed=false`,
		cask.Args{"state": a.State, "install": a.InstallID, "app": a.App, "user": a.User, "flow": a.Flow, "return": a.ReturnURL, "expires": a.ExpiresAt})
	if err != nil {
		return err
	}
	_, err = s.db.Exec(ctx, "DELETE FROM oauth_states WHERE expires_at < now() - interval '1 day'")
	return err
}

func (s *Store) AuthState(ctx context.Context, state string) (plugins.AuthState, error) {
	return s.authState(ctx, `SELECT state, install_id, app_id, user_id, flow, return_url, expires_at
		FROM oauth_states WHERE state = @state AND NOT claimed`, state)
}

func (s *Store) TakeAuthState(ctx context.Context, state string) (plugins.AuthState, error) {
	return s.authState(ctx, `UPDATE oauth_states SET claimed=true WHERE state = @state AND NOT claimed
		RETURNING state, install_id, app_id, user_id, flow, return_url, expires_at`, state)
}

func (s *Store) authState(ctx context.Context, query, state string) (plugins.AuthState, error) {
	po, err := s.db.Get[authStatePO](ctx, query, cask.Args{"state": state})
	if err != nil {
		return plugins.AuthState{}, notFound(err)
	}
	return plugins.AuthState{State: po.State, InstallID: po.InstallID, App: po.App, User: po.User, Flow: po.Flow, ReturnURL: po.ReturnURL, ExpiresAt: po.ExpiresAt.UTC()}, nil
}

// FinishAuthState serializes with upgrades and rejects a callback displaced
// by a newer login, including one begun during the token exchange.
func (s *Store) FinishAuthState(ctx context.Context, state, installID string, revision int64) error {
	res, err := s.db.Exec(ctx, `DELETE FROM oauth_states WHERE state=@state AND install_id=@install AND claimed
		AND expires_at>clock_timestamp() AND EXISTS (SELECT FROM installs WHERE id=@install AND revision=@revision FOR UPDATE)`,
		cask.Args{"install": installID, "revision": revision, "state": state})
	return affected(res, err)
}

// Approvals.

type approvalPO struct {
	ID              string          `db:"id"`
	App             string          `db:"app_id"`
	InstallID       string          `db:"install_id"`
	InstallRevision int64           `db:"install_revision"`
	PluginID        string          `db:"plugin_id"`
	Tool            string          `db:"tool"`
	Endpoint        string          `db:"endpoint"`
	Call            json.RawMessage `db:"call"`
	Digest          string          `db:"digest"`
	Caller          string          `db:"caller_id"`
	Owner           string          `db:"owner_id"`
	State           string          `db:"state"`
	Reason          string          `db:"reason"`
	Result          []byte          `db:"result"`
	DecidedBy       string          `db:"decided_by"`
	Revision        int64           `db:"revision"`
	CreatedAt       time.Time       `db:"created_at"`
	DecidedAt       sql.NullTime    `db:"decided_at"`
	ExpiresAt       time.Time       `db:"expires_at"`
}

const approvalColumns = "id, app_id, install_id, install_revision, plugin_id, tool, endpoint, call, digest, caller_id, owner_id, state, reason, result, decided_by, revision, created_at, decided_at, expires_at"

func (po approvalPO) domain() *plugin.Approval {
	return &plugin.Approval{
		Root: writ.LoadRoot(po.ID, po.Revision), App: po.App, InstallID: po.InstallID, InstallRevision: po.InstallRevision,
		PluginID: po.PluginID, Tool: po.Tool,
		Endpoint: po.Endpoint, Call: po.Call, Digest: po.Digest, Caller: po.Caller, Owner: po.Owner, State: plugin.ApprovalState(po.State),
		Reason: po.Reason, Result: po.Result, DecidedBy: po.DecidedBy, CreatedAt: po.CreatedAt.UTC(), DecidedAt: timeOf(po.DecidedAt),
		ExpiresAt: po.ExpiresAt.UTC(),
	}
}

func (s *Store) SaveApproval(ctx context.Context, a *plugin.Approval) error {
	var result any
	if len(a.Result) > 0 {
		result = string(a.Result)
	}
	args := cask.Args{
		"id": a.ID(), "app": a.App, "install": a.InstallID, "plugin": a.PluginID, "tool": a.Tool, "endpoint": a.Endpoint,
		"call": string(a.Call), "digest": a.Digest, "caller": a.Caller, "owner": a.Owner, "state": string(a.State), "reason": a.Reason,
		"result": result, "decided_by": a.DecidedBy, "revision": a.Next(), "prev": a.Version(), "created": a.CreatedAt,
		"decided": nullTime(a.DecidedAt), "expires": a.ExpiresAt, "install_revision": a.InstallRevision,
	}
	if a.Version() == 0 {
		if _, err := s.db.Exec(ctx, `INSERT INTO approvals (`+approvalColumns+`) VALUES (@id, @app, @install, @install_revision, @plugin, @tool, @endpoint,
			CAST(@call AS jsonb), @digest, @caller, @owner, @state, @reason, CAST(@result AS jsonb), @decided_by, @revision, @created, @decided, @expires)`, args); err != nil {
			return err
		}
	} else {
		res, err := s.db.Exec(ctx, `UPDATE approvals SET state = @state, reason = @reason, result = CAST(@result AS jsonb), decided_by = @decided_by,
			revision = @revision, decided_at = @decided WHERE id = @id AND revision = @prev`, args)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return writ.Conflict("approval", a.ID(), a.Version())
		}
	}
	writ.Track(ctx, a)
	return nil
}

func (s *Store) approval(ctx context.Context, where string, args cask.Args) (*plugin.Approval, error) {
	po, err := s.db.Get[approvalPO](ctx, "SELECT "+approvalColumns+" FROM approvals "+where, args)
	if err != nil {
		return nil, notFound(err)
	}
	return po.domain(), nil
}

func (s *Store) LockApproval(ctx context.Context, id string) (*plugin.Approval, error) {
	return s.approval(ctx, "WHERE id = @id FOR UPDATE", cask.Args{"id": id})
}

func (s *Store) Approval(ctx context.Context, id string) (*plugin.Approval, error) {
	return s.approval(ctx, "WHERE id = @id", cask.Args{"id": id})
}

func (s *Store) FindApproval(ctx context.Context, key plugins.ApprovalKey) (*plugin.Approval, error) {
	return s.approval(ctx, `WHERE app_id = @app AND install_id = @install AND install_revision = @revision
		AND caller_id = @caller AND endpoint = @endpoint AND digest = @digest ORDER BY created_at DESC LIMIT 1`,
		cask.Args{"app": key.App, "install": key.InstallID, "revision": key.InstallRevision,
			"caller": key.Caller, "endpoint": key.Endpoint, "digest": key.Digest})
}

func (s *Store) Approvals(ctx context.Context, f plugins.ApprovalFilter) ([]*plugin.Approval, error) {
	q := "SELECT " + approvalColumns + " FROM approvals WHERE app_id = @app"
	args := cask.Args{"app": f.App, "limit": f.Limit}
	if len(f.Owners) > 0 {
		q += " AND owner_id IN (@owners)"
		args["owners"] = f.Owners
	}
	if f.CallerID != "" {
		q += " AND caller_id = @caller"
		args["caller"] = f.CallerID
	}
	if f.BeforeID != "" {
		q += " AND (created_at, id) < (@before, @id)"
		args["before"], args["id"] = f.BeforeTime, f.BeforeID
	}
	if f.State != "" {
		q += " AND state = @state"
		args["state"] = string(f.State)
	}
	pos, err := s.db.List[approvalPO](ctx, q+" ORDER BY created_at DESC, id DESC LIMIT @limit", args)
	out := make([]*plugin.Approval, len(pos))
	for i, po := range pos {
		out[i] = po.domain()
	}
	return out, err
}

func (s *Store) ExpiredApprovals(ctx context.Context, now time.Time, limit int) ([]*plugin.Approval, error) {
	pos, err := s.db.List[approvalPO](ctx, "SELECT "+approvalColumns+" FROM approvals WHERE state = 'pending' AND expires_at <= @now ORDER BY expires_at LIMIT @limit",
		cask.Args{"now": now, "limit": limit})
	out := make([]*plugin.Approval, len(pos))
	for i, po := range pos {
		out[i] = po.domain()
	}
	return out, err
}

func (s *Store) StaleApprovals(ctx context.Context, before time.Time, limit int) ([]*plugin.Approval, error) {
	pos, err := s.db.List[approvalPO](ctx, "SELECT "+approvalColumns+" FROM approvals WHERE state = 'running' AND decided_at <= @before ORDER BY decided_at LIMIT @limit",
		cask.Args{"before": before, "limit": limit})
	out := make([]*plugin.Approval, len(pos))
	for i, po := range pos {
		out[i] = po.domain()
	}
	return out, err
}

func (s *Store) UndecidedApprovals(ctx context.Context, app, caller string, now time.Time) (int, error) {
	return s.db.Get[int](ctx, `SELECT count(*) FROM approvals
		WHERE app_id = @app AND caller_id = @caller AND state IN ('pending', 'cancelled') AND expires_at > @now`,
		cask.Args{"app": app, "caller": caller, "now": now})
}

func (s *Store) PruneApprovals(ctx context.Context, before time.Time, limit int) (int, error) {
	res, err := s.db.Exec(ctx, `DELETE FROM approvals WHERE id IN (SELECT id FROM approvals
		WHERE state NOT IN ('pending', 'running') AND decided_at < @before ORDER BY decided_at LIMIT @limit)`,
		cask.Args{"before": before, "limit": limit})
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	return int(n), err
}

func (s *Store) LockCall(ctx context.Context, key plugins.ApprovalKey) error {
	raw, err := json.Marshal(key)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended(@key, 0))",
		cask.Args{"key": "berth.approval\x1f" + string(raw)})
	return err
}

func (s *Store) DeleteApprovals(ctx context.Context, installID string) error {
	_, err := s.db.Exec(ctx, "DELETE FROM approvals WHERE install_id = @install", cask.Args{"install": installID})
	return err
}
