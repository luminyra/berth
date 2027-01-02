package persistence

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/luminyra/berth/internal/application/plugins"
	"github.com/luminyra/berth/internal/domain/plugin"
	"github.com/luminyra/cask"
)

// changed turns a conditional update that changed no row into a conflict.
func changed(res sql.Result, err error) error {
	if err = affected(res, err); errors.Is(err, plugin.ErrNotFound) {
		return plugin.ErrConflict
	}
	return err
}

// page adds the position of f to a query whose list is ordered by at and id,
// newest first.
func page(q string, args cask.Args, f plugins.PageFilter, at, id string) string {
	if f.BeforeID != "" {
		q += " AND (" + at + ", " + id + ") < (@before, @id)"
		args["before"], args["id"] = f.BeforeTime, f.BeforeID
	}
	args["limit"] = f.Limit
	return q + " ORDER BY " + at + " DESC, " + id + " DESC LIMIT @limit"
}

// Publishers.

type publisherPO struct {
	ID        string    `db:"id"`
	App       string    `db:"app_id"`
	User      string    `db:"user_id"`
	Official  bool      `db:"official"`
	Verified  bool      `db:"verified"`
	Suspended bool      `db:"suspended"`
	Name      string    `db:"name"`
	CreatedAt time.Time `db:"created_at"`
	UpdatedAt time.Time `db:"updated_at"`
}

const publisherColumns = "id, app_id, user_id, official, verified, suspended, name, created_at, updated_at"

func (po publisherPO) domain() plugin.Publisher {
	return plugin.Publisher{ID: po.ID, App: po.App, User: po.User, Official: po.Official, Verified: po.Verified, Suspended: po.Suspended,
		Name: po.Name, CreatedAt: po.CreatedAt.UTC(), UpdatedAt: po.UpdatedAt.UTC()}
}

func (s *Store) AddPublisher(ctx context.Context, p plugin.Publisher) error {
	return changed(s.db.Exec(ctx, `INSERT INTO publishers (`+publisherColumns+`)
		VALUES (@id, @app, @user, @official, @verified, @suspended, @name, @created, @updated) ON CONFLICT (app_id, user_id) DO NOTHING`,
		cask.Args{"id": p.ID, "app": p.App, "user": p.User, "official": p.Official, "verified": p.Verified, "suspended": p.Suspended,
			"name": p.Name, "created": p.CreatedAt, "updated": p.UpdatedAt}))
}

func (s *Store) SavePublisher(ctx context.Context, p plugin.Publisher) error {
	return affected(s.db.Exec(ctx, `UPDATE publishers SET name = @name, verified = @verified, suspended = @suspended, updated_at = @updated
		WHERE id = @id AND app_id = @app`,
		cask.Args{"id": p.ID, "app": p.App, "name": p.Name, "verified": p.Verified, "suspended": p.Suspended, "updated": p.UpdatedAt}))
}

func (s *Store) publisher(ctx context.Context, where string, args cask.Args) (plugin.Publisher, error) {
	po, err := s.db.Get[publisherPO](ctx, "SELECT "+publisherColumns+" FROM publishers WHERE app_id = @app AND "+where, args)
	return po.domain(), notFound(err)
}

func (s *Store) LockPublisher(ctx context.Context, app, id string) (plugin.Publisher, error) {
	return s.publisher(ctx, "id = @id FOR UPDATE", cask.Args{"app": app, "id": id})
}

func (s *Store) PublisherOf(ctx context.Context, app, user string) (plugin.Publisher, error) {
	return s.publisher(ctx, "user_id = @user", cask.Args{"app": app, "user": user})
}

func (s *Store) Publishers(ctx context.Context, app string, f plugins.PageFilter) ([]plugin.Publisher, error) {
	args := cask.Args{"app": app}
	pos, err := s.db.List[publisherPO](ctx, page("SELECT "+publisherColumns+" FROM publishers WHERE app_id = @app", args, f, "created_at", "id"), args)
	out := make([]plugin.Publisher, len(pos))
	for i, po := range pos {
		out[i] = po.domain()
	}
	return out, err
}

func (s *Store) OfficialNames(ctx context.Context, app string) ([]string, error) {
	return s.db.List[string](ctx, `SELECT name FROM publishers WHERE app_id = @app AND official
		UNION SELECT p.name FROM plugins p JOIN publishers b ON b.id = p.publisher_id WHERE b.app_id = @app AND b.official`, cask.Args{"app": app})
}

// Plugins of an app.

func (s *Store) ClaimPlugin(ctx context.Context, p plugin.Plugin) (plugin.Plugin, error) {
	if _, err := s.db.Exec(ctx, `INSERT INTO plugins (id, name, runtime, owner_app_id, publisher_id) VALUES (@id, @name, @runtime, @app, @publisher)
		ON CONFLICT (id) DO NOTHING`,
		cask.Args{"id": p.ID, "name": p.Name, "runtime": string(p.Runtime), "app": p.OwnerApp, "publisher": p.Publisher.ID}); err != nil {
		return plugin.Plugin{}, err
	}
	return s.plugin(ctx, "WHERE p.id = @id FOR UPDATE OF p", cask.Args{"id": p.ID})
}

func (s *Store) LockPlugin(ctx context.Context, app, id string) (plugin.Plugin, error) {
	return s.plugin(ctx, "WHERE p.id = @id AND p.owner_app_id = @app AND p.publisher_id IS NOT NULL FOR UPDATE OF p", cask.Args{"id": id, "app": app})
}

func (s *Store) SuspendPlugin(ctx context.Context, p plugin.Plugin) error {
	return affected(s.db.Exec(ctx, "UPDATE plugins SET suspended = @suspended, suspend_reason = @reason WHERE id = @id AND owner_app_id = @app",
		cask.Args{"id": p.ID, "app": p.OwnerApp, "suspended": p.Suspended, "reason": p.SuspendReason}))
}

func (s *Store) PluginsByID(ctx context.Context, ids ...string) ([]plugin.Plugin, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	return s.plugins(ctx, "WHERE p.id IN (@ids)", cask.Args{"ids": ids})
}

func (s *Store) PublishedBy(ctx context.Context, publisherID string) ([]plugin.Plugin, error) {
	return s.plugins(ctx, "WHERE p.publisher_id = @publisher ORDER BY p.id", cask.Args{"publisher": publisherID})
}

func (s *Store) VersionsOf(ctx context.Context, newest int, pluginIDs ...string) ([]plugin.Version, error) {
	if len(pluginIDs) == 0 {
		return nil, nil
	}
	return s.versions(ctx, `WHERE v.plugin_id IN (@ids) AND (v.version = p.latest OR (v.plugin_id, v.version) IN
		(SELECT plugin_id, version FROM (SELECT plugin_id, version, row_number() OVER (PARTITION BY plugin_id ORDER BY created_at DESC, version DESC) AS n
			FROM versions WHERE plugin_id IN (@ids)) AS numbered WHERE n <= @newest))
		ORDER BY v.created_at DESC, v.version DESC`, cask.Args{"ids": pluginIDs, "newest": newest})
}

func (s *Store) VersionStates(ctx context.Context, pluginID string) ([]plugin.Version, error) {
	pos, err := s.db.List[versionStatePO](ctx, "SELECT "+versionState+versionTables+"WHERE v.plugin_id = @plugin ORDER BY v.created_at DESC, v.version DESC",
		cask.Args{"plugin": pluginID})
	out := make([]plugin.Version, len(pos))
	for i, po := range pos {
		out[i] = po.domain()
	}
	return out, err
}

func (s *Store) PendingOf(ctx context.Context, publisherID string) (int, error) {
	return s.db.Get[int](ctx, `SELECT count(*) FROM versions v JOIN plugins p ON p.id = v.plugin_id
		WHERE p.publisher_id = @publisher AND v.review = 'pending'`, cask.Args{"publisher": publisherID})
}

func (s *Store) SubmittedSince(ctx context.Context, publisherID string, since time.Time) (int, error) {
	return s.db.Get[int](ctx, `SELECT count(*) FROM versions v JOIN plugins p ON p.id = v.plugin_id
		WHERE p.publisher_id = @publisher AND v.created_at > @since`, cask.Args{"publisher": publisherID, "since": since})
}

func (s *Store) MoveReview(ctx context.Context, v plugin.Version, review plugin.Review, note string, at time.Time) error {
	return changed(s.db.Exec(ctx, `UPDATE versions SET review = @review, review_note = @note, reviewed_at = @at
		WHERE plugin_id = @plugin AND version = @version AND review = @from AND package_digest = @digest`,
		cask.Args{"plugin": v.PluginID, "version": v.Version, "from": string(v.Review), "digest": v.PackageDigest,
			"review": string(review), "note": note, "at": nullTime(at)}))
}

func (s *Store) Submissions(ctx context.Context, f plugins.SubmissionFilter) ([]plugin.Version, error) {
	q, args := "WHERE p.owner_app_id = @app AND p.publisher_id IS NOT NULL", cask.Args{"app": f.App}
	if f.Review != "" {
		q += " AND v.review = @review"
		args["review"] = string(f.Review)
	}
	return s.versions(ctx, page(q, args, f.PageFilter, "v.created_at", "(v.plugin_id || '@' || v.version)"), args)
}

type offerPO struct {
	pluginPO

	Offered        string    `db:"offered"`
	OfferedScripts bool      `db:"offered_scripts"`
	OfferedAt      time.Time `db:"offered_at"`
}

// likeEscape takes the wildcards out of what a user searches for.
var likeEscape = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

func (s *Store) Offers(ctx context.Context, f plugins.OfferFilter) ([]plugins.Offer, error) {
	args := cask.Args{"app": f.App}
	q := "SELECT " + pluginColumns + `, v.version AS offered, COALESCE(v.reviewed_at, v.created_at) AS offered_at,
		jsonb_path_exists(v.manifest, '$.files[*].path ? (@ starts with "scripts/")') AS offered_scripts ` + pluginTables + `
		LEFT JOIN app_plugins a ON a.app_id = @app AND a.plugin_id = p.id
		JOIN versions v ON v.plugin_id = p.id AND v.version = COALESCE(NULLIF(a.pinned, ''), p.latest) AND v.review = 'approved'
		WHERE p.owner_app_id = @app AND p.runtime = 'content' AND NOT p.suspended AND NOT b.suspended AND COALESCE(a.allowed, true)`
	if f.Origin != "" {
		q += " AND b.official = @official"
		args["official"] = f.Origin == plugin.OfficialOrigin
	}
	if f.Query != "" {
		q += " AND (p.name ILIKE @query OR p.summary ILIKE @query)"
		args["query"] = "%" + likeEscape.Replace(f.Query) + "%"
	}
	pos, err := s.db.List[offerPO](ctx, page(q, args, f.PageFilter, "COALESCE(v.reviewed_at, v.created_at)", "p.id"), args)
	out := make([]plugins.Offer, len(pos))
	for i, po := range pos {
		out[i] = plugins.Offer{Plugin: po.domain(), At: po.OfferedAt.UTC()}
		out[i].Plugin.Latest, out[i].Plugin.HasScripts = po.Offered, po.OfferedScripts
	}
	return out, err
}

// Reports.

type reportPO struct {
	ID          string       `db:"id"`
	App         string       `db:"app_id"`
	PluginID    string       `db:"plugin_id"`
	PluginName  string       `db:"plugin_name"`
	User        string       `db:"user_id"`
	Reason      string       `db:"reason"`
	Note        string       `db:"note"`
	State       string       `db:"state"`
	ResolveNote string       `db:"resolve_note"`
	ResolvedBy  string       `db:"resolved_by"`
	CreatedAt   time.Time    `db:"created_at"`
	ResolvedAt  sql.NullTime `db:"resolved_at"`
}

const selectReport = `SELECT r.id, r.app_id, r.plugin_id, p.name AS plugin_name, r.user_id, r.reason, r.note, r.state, r.resolve_note, r.resolved_by,
	r.created_at, r.resolved_at FROM plugin_reports r JOIN plugins p ON p.id = r.plugin_id WHERE r.app_id = @app`

func (po reportPO) domain() plugin.Report {
	return plugin.Report{ID: po.ID, App: po.App, PluginID: po.PluginID, PluginName: po.PluginName, User: po.User, Reason: po.Reason, Note: po.Note,
		State: plugin.ReportState(po.State), ResolveNote: po.ResolveNote, ResolvedBy: po.ResolvedBy,
		CreatedAt: po.CreatedAt.UTC(), ResolvedAt: timeOf(po.ResolvedAt)}
}

func (s *Store) AddReport(ctx context.Context, r plugin.Report) (bool, error) {
	err := changed(s.db.Exec(ctx, `INSERT INTO plugin_reports (id, app_id, plugin_id, user_id, reason, note, state, created_at)
		VALUES (@id, @app, @plugin, @user, @reason, @note, 'open', @created) ON CONFLICT (app_id, plugin_id, user_id) WHERE state = 'open' DO NOTHING`,
		cask.Args{"id": r.ID, "app": r.App, "plugin": r.PluginID, "user": r.User, "reason": r.Reason, "note": r.Note, "created": r.CreatedAt}))
	if errors.Is(err, plugin.ErrConflict) {
		return false, nil
	}
	return err == nil, err
}

func (s *Store) Report(ctx context.Context, app, id string) (plugin.Report, error) {
	po, err := s.db.Get[reportPO](ctx, selectReport+" AND r.id = @id", cask.Args{"app": app, "id": id})
	return po.domain(), notFound(err)
}

func (s *Store) ResolveReport(ctx context.Context, r plugin.Report) error {
	return changed(s.db.Exec(ctx, `UPDATE plugin_reports SET state = 'resolved', resolve_note = @note, resolved_by = @by, resolved_at = @at
		WHERE id = @id AND app_id = @app AND state = 'open'`,
		cask.Args{"id": r.ID, "app": r.App, "note": r.ResolveNote, "by": r.ResolvedBy, "at": r.ResolvedAt}))
}

func (s *Store) Reports(ctx context.Context, f plugins.ReportFilter) ([]plugin.Report, error) {
	q, args := selectReport, cask.Args{"app": f.App}
	if f.State != "" {
		q += " AND r.state = @state"
		args["state"] = string(f.State)
	}
	pos, err := s.db.List[reportPO](ctx, page(q, args, f.PageFilter, "r.created_at", "r.id"), args)
	out := make([]plugin.Report, len(pos))
	for i, po := range pos {
		out[i] = po.domain()
	}
	return out, err
}

// Settings.

type settingsPO struct {
	Open          bool                `db:"open"`
	MaxPackage    int                 `db:"max_package"`
	MaxPlugins    int                 `db:"max_plugins"`
	MaxPending    int                 `db:"max_pending"`
	ReservedWords cask.JSON[[]string] `db:"reserved_words"`
	ScriptModules cask.JSON[[]string] `db:"script_modules"`
	Revision      int64               `db:"revision"`
}

func (s *Store) MarketSettings(ctx context.Context, app string) (plugin.MarketSettings, error) {
	po, err := s.db.Get[settingsPO](ctx, `SELECT open, max_package, max_plugins, max_pending, reserved_words, script_modules, revision
		FROM market_settings WHERE app_id = @app`, cask.Args{"app": app})
	if errors.Is(err, cask.ErrNotFound) {
		return plugin.MarketSettings{}, nil
	}
	return plugin.MarketSettings{Open: po.Open, MaxPackage: po.MaxPackage, MaxPlugins: po.MaxPlugins, MaxPending: po.MaxPending,
		ReservedWords: po.ReservedWords.V, ScriptModules: po.ScriptModules.V, Revision: po.Revision}, err
}

func (s *Store) SaveMarketSettings(ctx context.Context, app string, m plugin.MarketSettings) error {
	q := `UPDATE market_settings SET open = @open, max_package = @package, max_plugins = @plugins, max_pending = @pending,
		reserved_words = @words, script_modules = @modules, revision = revision + 1, updated_at = now() WHERE app_id = @app AND revision = @revision`
	if m.Revision == 0 {
		q = `INSERT INTO market_settings (app_id, open, max_package, max_plugins, max_pending, reserved_words, script_modules, revision)
			VALUES (@app, @open, @package, @plugins, @pending, @words, @modules, @revision + 1) ON CONFLICT (app_id) DO NOTHING`
	}
	return changed(s.db.Exec(ctx, q,
		cask.Args{"app": app, "open": m.Open, "package": m.MaxPackage, "plugins": m.MaxPlugins, "pending": m.MaxPending, "revision": m.Revision,
			"words": cask.JSON[[]string]{V: m.ReservedWords}, "modules": cask.JSON[[]string]{V: m.ScriptModules}}))
}
