package plugins

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"mime"
	"net/url"
	"path"
	"slices"
	"strings"

	"github.com/luminyra/berth/internal/domain/plugin"
	"github.com/luminyra/errs"
	"github.com/luminyra/veto"
)

// registry is a registry.json: magpie's market list, with berth's own
// fields for what magpie has no word for.
type registry struct {
	Version int             `json:"version"`
	Plugins []registryEntry `json:"plugins"`
}

type registryEntry struct {
	Package   string          `json:"package"`
	Name      string          `json:"name"`
	Icon      string          `json:"icon"`
	Kind      string          `json:"kind"`
	Providers []string        `json:"providers"`
	Summary   json.RawMessage `json:"summary"`
	// berth's: an ID other than the package's, a remote plugin's runtime
	// and manifest, and a hosted version's tarball and integrity.
	ID        string          `json:"id"`
	Runtime   string          `json:"runtime"`
	Manifest  json.RawMessage `json:"manifest"`
	Version   string          `json:"version"`
	Tarball   string          `json:"tarball"`
	Integrity string          `json:"integrity"`
}

// listing is what the entry says of the plugin.
func (e registryEntry) listing() plugin.Listing {
	l := plugin.Listing{ID: e.ID, Name: e.Name, Icon: e.Icon}
	var s string
	if json.Unmarshal(e.Summary, &s) == nil {
		l.Summary = s
	} else {
		var m map[string]string
		if json.Unmarshal(e.Summary, &m) == nil {
			l.Summaries = m
			l.Summary = m["en"]
		}
	}
	return l
}

// distIndex is a magpie community dist branch's index.json.
type distIndex struct {
	Packages map[string]struct {
		Latest   string `json:"latest"`
		Versions map[string]struct {
			File      string `json:"file"`
			Integrity string `json:"integrity"`
		} `json:"versions"`
	} `json:"packages"`
}

// npmDocument is what berth reads of an npm registry's package document.
type npmDocument struct {
	DistTags map[string]string `json:"dist-tags"`
	Versions map[string]struct {
		Dist struct {
			Tarball   string `json:"tarball"`
			Integrity string `json:"integrity"`
		} `json:"dist"`
	} `json:"versions"`
}

// SyncResult is what a sync did.
type SyncResult struct {
	Source  plugin.Source
	Added   []string
	Skipped []string
}

// AddSourceRequest adds a plugin registry source.
type AddSourceRequest struct {
	Source plugin.Source
}

// Validate checks the source URLs.
func (r AddSourceRequest) Validate() error { return r.Source.Validate() }

// RemoveSourceRequest stops syncing a registry source.
type RemoveSourceRequest struct {
	SourceID string
}

// Validate checks the request.
func (r RemoveSourceRequest) Validate() error {
	return veto.Field("source_id", r.SourceID, veto.Required)
}

// SyncSourceRequest syncs one registry source.
type SyncSourceRequest struct {
	SourceID string
}

// Validate checks the request.
func (r SyncSourceRequest) Validate() error {
	return veto.Field("source_id", r.SourceID, veto.Required)
}

// SyncAllRequest syncs every configured registry source.
type SyncAllRequest struct{}

// ImportPackageRequest imports a hosted plugin version from a tarball.
type ImportPackageRequest struct {
	PluginID  string
	Tarball   []byte
	Integrity string
	Approve   bool
}

// AddRemotePluginRequest adds a remote plugin version from its manifest.
type AddRemotePluginRequest struct {
	PluginID string
	Version  string
	Manifest json.RawMessage
	Approve  bool
}

// Validate checks the request.
func (r AddRemotePluginRequest) Validate() error {
	if len(r.Manifest) == 0 {
		return plugin.BadManifest("a remote plugin needs its manifest")
	}
	return nil
}

// ReviewVersionRequest approves, rejects, or resets a plugin version's review.
type ReviewVersionRequest struct {
	PluginID string
	Version  string
	Review   plugin.Review
	Note     string
}

// Validate checks the request.
func (r ReviewVersionRequest) Validate() error {
	if r.Review != plugin.Approved && r.Review != plugin.Rejected && r.Review != plugin.Pending {
		return plugin.Invalid("review", "must be approved, rejected or pending")
	}
	return nil
}

// SetAppPluginRequest records an app's policy decision on a plugin.
type SetAppPluginRequest struct {
	AppPlugin plugin.AppPlugin
}

// Validate checks the tool permissions in the request.
func (r SetAppPluginRequest) Validate() error {
	for tool, p := range r.AppPlugin.Permissions {
		if !plugin.ValidTool(tool) || p > plugin.Deny {
			return plugin.Invalid("tool_permissions", "names a tool that is not valid")
		}
	}
	return nil
}

type storeVersionCmd struct {
	version plugin.Version
	source  plugin.Source
}

// AddSource adds a registry.
func (s *Service) AddSource(ctx context.Context, src plugin.Source) (plugin.Source, error) {
	return s.commands().addSource.Handle(ctx, AddSourceRequest{Source: src})
}

func (s *Service) handleAddSource(ctx context.Context, r AddSourceRequest) (plugin.Source, error) {
	src := r.Source
	src.ID = s.o.IDs.New()
	return src, s.o.Store.SaveSource(ctx, &src)
}

// RemoveSource stops syncing a registry.
func (s *Service) RemoveSource(ctx context.Context, id string) error {
	_, err := s.commands().removeSource.Handle(ctx, RemoveSourceRequest{SourceID: id})
	return err
}

func (s *Service) handleRemoveSource(ctx context.Context, r RemoveSourceRequest) (struct{}, error) {
	return struct{}{}, s.o.Store.DeleteSource(ctx, r.SourceID)
}

// SyncAll syncs every registry, for the periodic job.
func (s *Service) SyncAll(ctx context.Context) error {
	_, err := s.commands().syncAll.Handle(ctx, SyncAllRequest{})
	return err
}

func (s *Service) handleSyncAll(ctx context.Context, _ SyncAllRequest) (struct{}, error) {
	sources, err := s.o.Store.Sources(ctx)
	if err != nil {
		return struct{}{}, err
	}
	var failures []error
	for _, src := range sources {
		if _, err := s.Sync(ctx, src.ID); err != nil {
			failures = append(failures, fmt.Errorf("source %s: %w", src.ID, err))
		}
	}
	return struct{}{}, errors.Join(failures...)
}

// Sync reads a registry and adds the newest version of each entry that
// berth does not have yet.
func (s *Service) Sync(ctx context.Context, id string) (SyncResult, error) {
	return s.commands().syncSource.Handle(ctx, SyncSourceRequest{SourceID: id})
}

func (s *Service) handleSync(ctx context.Context, r SyncSourceRequest) (SyncResult, error) {
	src, err := s.o.Store.Source(ctx, r.SourceID)
	if err != nil {
		return SyncResult{}, err
	}
	res := SyncResult{}
	runErr := s.sync(ctx, src, &res)
	src.SyncedAt = s.now()
	src.SyncError = ""
	if runErr != nil {
		src.SyncError = runErr.Error()
	}
	if err := s.o.Store.FinishSync(ctx, src); err != nil {
		return res, err
	}
	res.Source = src
	return res, runErr
}

func (s *Service) sync(ctx context.Context, src plugin.Source, res *SyncResult) error {
	raw, err := s.o.Fetcher.Get(ctx, src.URL, 8<<20)
	if err != nil {
		return fmt.Errorf("registry: %w", err)
	}
	var reg registry
	if err := json.Unmarshal(raw, &reg); err != nil {
		return fmt.Errorf("registry: %w", err)
	}
	var dist *distIndex
	if src.DistURL != "" {
		if raw, err := s.o.Fetcher.Get(ctx, src.DistURL, 32<<20); err == nil {
			dist = &distIndex{}
			if json.Unmarshal(raw, dist) != nil {
				dist = nil
			}
		}
	}
	for _, e := range reg.Plugins {
		label := cmpOr(e.Package, e.ID)
		added, why := s.syncEntry(ctx, src, e, dist)
		switch {
		case why != "":
			res.Skipped = append(res.Skipped, label+": "+why)
		case added != "":
			res.Added = append(res.Added, added)
		}
	}
	return nil
}

// syncEntry adds an entry's newest version, and returns it as
// plugin@version, or why it skipped the entry.
func (s *Service) syncEntry(ctx context.Context, src plugin.Source, e registryEntry, dist *distIndex) (added, why string) {
	switch {
	case len(e.Providers) > 0:
		return "", "model providers are not plugins berth serves"
	case e.Runtime == string(plugin.Remote):
		v, err := s.addRemote(ctx, e.ID, e.Version, e.Manifest, e.listing(), src, src.Trusted, true)
		if errors.Is(err, plugin.ErrConflict) {
			return "", ""
		}
		if err != nil {
			return "", err.Error()
		}
		return v.PluginID + "@" + v.Version, ""
	case e.Kind != "" && e.Kind != "tools" && e.Kind != "page" && e.Kind != "events":
		return "", "kind " + e.Kind + " is not supported"
	case e.Package == "":
		return "", "names no package"
	}
	version, tarball, integrity, err := s.resolve(ctx, src, e, dist)
	if err != nil {
		return "", err.Error()
	}
	listing := e.listing()
	id := cmpOr(listing.ID, plugin.IDFromPackage(e.Package))
	if _, err := s.o.Store.Version(ctx, id, version); err == nil {
		return "", ""
	}
	data, err := s.o.Fetcher.Get(ctx, tarball, s.o.MaxPackage)
	if err != nil {
		return "", "tarball: " + err.Error()
	}
	v, err := s.ingest(ctx, data, integrity, listing, src, src.Trusted)
	if errors.Is(err, plugin.ErrConflict) {
		return "", ""
	}
	if err != nil {
		return "", err.Error()
	}
	return v.PluginID + "@" + v.Version, ""
}

// resolve finds the newest version of a hosted entry, its tarball and its
// integrity: from the entry, else the dist index, else npm.
func (s *Service) resolve(ctx context.Context, src plugin.Source, e registryEntry, dist *distIndex) (version, tarball, integrity string, err error) {
	if e.Tarball != "" {
		if e.Integrity == "" || e.Version == "" {
			return "", "", "", errors.New("a tarball needs its version and integrity")
		}
		u, err := resolveURL(src.URL, e.Tarball)
		return e.Version, u, e.Integrity, err
	}
	if dist != nil {
		if p, ok := dist.Packages[e.Package]; ok {
			if v, ok := p.Versions[p.Latest]; ok && v.Integrity != "" {
				u, err := resolveURL(src.DistURL, v.File)
				return p.Latest, u, v.Integrity, err
			}
		}
	}
	if src.NPMURL == "" {
		return "", "", "", errors.New("not in the dist index, and the source has no npm registry")
	}
	name := url.PathEscape(e.Package)
	raw, err := s.o.Fetcher.Get(ctx, strings.TrimSuffix(src.NPMURL, "/")+"/"+name, 32<<20)
	if err != nil {
		return "", "", "", fmt.Errorf("npm: %w", err)
	}
	var doc npmDocument
	if err := json.Unmarshal(raw, &doc); err != nil {
		return "", "", "", fmt.Errorf("npm: %w", err)
	}
	latest := doc.DistTags["latest"]
	v, ok := doc.Versions[latest]
	if !ok || v.Dist.Tarball == "" || v.Dist.Integrity == "" {
		return "", "", "", errors.New("npm has no latest version with an integrity")
	}
	return latest, v.Dist.Tarball, v.Dist.Integrity, nil
}

func resolveURL(base, ref string) (string, error) {
	b, err := url.Parse(base)
	if err != nil {
		return "", err
	}
	r, err := url.Parse(ref)
	if err != nil {
		return "", err
	}
	u := b.ResolveReference(r)
	if u.Scheme != "https" && u.Scheme != "http" {
		return "", errors.New("the tarball URL is not http(s)")
	}
	return u.String(), nil
}

// Import adds a version of a hosted plugin from its tarball.
func (s *Service) Import(ctx context.Context, id string, tarball []byte, integrity string, approve bool) (plugin.Version, error) {
	return s.commands().importPackage.Handle(ctx, ImportPackageRequest{
		PluginID: id, Tarball: tarball, Integrity: integrity, Approve: approve,
	})
}

func (s *Service) handleImport(ctx context.Context, r ImportPackageRequest) (plugin.Version, error) {
	if int64(len(r.Tarball)) > s.o.MaxPackage {
		return plugin.Version{}, plugin.Invalid("tarball", "is too large")
	}
	integrity := r.Integrity
	if integrity == "" {
		integrity = plugin.Integrity(r.Tarball)
	}
	return s.ingest(ctx, r.Tarball, integrity, plugin.Listing{ID: r.PluginID}, plugin.Source{}, r.Approve)
}

// ingest checks a package against its integrity, reads its manifest,
// lists its tools, keeps its files and stores the version.
func (s *Service) ingest(ctx context.Context, tgz []byte, integrity string, listing plugin.Listing, src plugin.Source, approve bool) (plugin.Version, error) {
	integrity, err := plugin.VerifiedIntegrity(tgz, integrity)
	if err != nil {
		return plugin.Version{}, err
	}
	archive, err := plugin.ReadArchive(tgz)
	if err != nil {
		return plugin.Version{}, err
	}
	m, err := plugin.ParsePackage(archive.Files["package.json"], listing, archive.Has)
	if err != nil {
		return plugin.Version{}, err
	}
	if existing, err := s.o.Store.Version(ctx, m.ID, m.Version); err == nil {
		if existing.Integrity != integrity {
			return plugin.Version{}, errs.Wrap(plugin.ErrIntegrity, m.ID+"@"+m.Version+" is already stored with another integrity")
		}
		return existing, plugin.ErrConflict
	}
	if p, err := s.o.Store.Plugin(ctx, m.ID); err == nil && (p.Package != m.Package || p.Runtime != plugin.Hosted) {
		return plugin.Version{}, plugin.BadManifest(fmt.Sprintf("plugin %s is already %s", m.ID, cmpOr(p.Package, "a remote plugin")))
	}
	if hasEntry(archive) {
		if s.o.Inspector == nil {
			return plugin.Version{}, errs.Wrap(plugin.ErrUnsupported, "no runtime can load hosted packages")
		}
		tools, err := s.o.Inspector.Inspect(ctx, Package{
			PluginID: m.ID, Version: m.Version, Integrity: integrity, Tarball: tgz, RequireEvents: len(m.Events) > 0,
		})
		if err != nil {
			return plugin.Version{}, plugin.BadManifest("the package did not load: " + err.Error())
		}
		if err := m.SetTools(tools); err != nil {
			return plugin.Version{}, err
		}
	} else if len(m.Events) > 0 {
		return plugin.Version{}, plugin.BadManifest("event subscriptions require a server entry")
	}
	if len(m.Tools) == 0 && len(m.Pages) == 0 && len(m.Events) == 0 {
		return plugin.Version{}, plugin.BadManifest("the package gives no tools, pages or events")
	}
	// Concurrent imports can pass the initial lookup. Address the actual
	// bytes (one SRI value can admit several digests), then publish the
	// winning prefix with the version, after every object is ready.
	v := plugin.Version{
		PluginID: m.ID, Version: m.Version, Integrity: integrity,
		PackageDigest: fmt.Sprintf("%x", sha256.Sum256(tgz)),
		Review:        plugin.Pending, Manifest: m, CreatedAt: s.now(),
	}
	prefix := packagePrefix(v)
	if err := s.o.Blobs.Put(ctx, prefix+"package.tgz", tgz, "application/gzip"); err != nil {
		return plugin.Version{}, err
	}
	for name, data := range archive.Files {
		if !servedFile(m, name) {
			continue
		}
		if err := s.o.Blobs.Put(ctx, prefix+"files/"+name, data, contentType(name)); err != nil {
			return plugin.Version{}, err
		}
	}
	if approve {
		v.Review = plugin.Approved
	}
	return v, s.store(ctx, v, src)
}

// store adds the version and updates its plugin's entry in a transaction.
func (s *Service) store(ctx context.Context, v plugin.Version, src plugin.Source) error {
	_, err := s.commands().storeVersion.Handle(ctx, storeVersionCmd{version: v, source: src})
	return err
}

func (s *Service) handleStoreVersion(ctx context.Context, r storeVersionCmd) (struct{}, error) {
	return struct{}{}, s.persistVersion(ctx, r.version, r.source)
}

func (s *Service) persistVersion(ctx context.Context, v plugin.Version, src plugin.Source) error {
	if src.ID != "" {
		if err := s.o.Store.LockSource(ctx, src); err != nil {
			return err
		}
	}
	if err := s.o.Store.AddVersion(ctx, v); err != nil {
		return err
	}
	return s.refresh(ctx, v.PluginID, v.Manifest, src.ID)
}

// refresh rewrites a plugin's entry from its newest approved version, or
// from m when it has none.
func (s *Service) refresh(ctx context.Context, id string, m *plugin.Manifest, sourceID string) error {
	versions, err := s.o.Store.Versions(ctx, id)
	if err != nil {
		return err
	}
	p, err := s.o.Store.Plugin(ctx, id)
	if err != nil && !errors.Is(err, plugin.ErrNotFound) {
		return err
	}
	p.ID, p.Latest = id, ""
	if sourceID != "" {
		p.SourceID = sourceID
	}
	for _, v := range versions {
		if v.Installable() && (p.Latest == "" || plugin.CompareVersions(v.Version, p.Latest) > 0) {
			p.Latest, m = v.Version, v.Manifest
		}
	}
	if m == nil && len(versions) > 0 {
		m = versions[0].Manifest
	}
	if m != nil {
		p.Package, p.Name, p.Runtime, p.Kind = m.Package, m.Name, m.Runtime, m.Kind()
		p.Summary, p.Summaries, p.Icon = m.Summary, m.Summaries, m.Icon
	}
	return s.o.Store.SavePlugin(ctx, p)
}

// AddRemote adds a version of a remote plugin from its manifest.
func (s *Service) AddRemote(ctx context.Context, id, version string, manifest json.RawMessage, approve bool) (plugin.Version, error) {
	return s.commands().addRemote.Handle(ctx, AddRemotePluginRequest{
		PluginID: id, Version: version, Manifest: manifest, Approve: approve,
	})
}

func (s *Service) handleAddRemote(ctx context.Context, r AddRemotePluginRequest) (plugin.Version, error) {
	return s.addRemote(ctx, r.PluginID, r.Version, r.Manifest, plugin.Listing{ID: r.PluginID}, plugin.Source{}, r.Approve, false)
}

func (s *Service) addRemote(ctx context.Context, id, version string, raw json.RawMessage, listing plugin.Listing, src plugin.Source, approve, transactional bool) (plugin.Version, error) {
	if len(raw) == 0 {
		return plugin.Version{}, plugin.BadManifest("a remote plugin needs its manifest")
	}
	m, secret, err := plugin.ParseRemote(raw, listing, id, version)
	if err != nil {
		return plugin.Version{}, err
	}
	if p, err := s.o.Store.Plugin(ctx, m.ID); err == nil && p.Runtime != plugin.Remote {
		return plugin.Version{}, plugin.BadManifest("plugin " + m.ID + " is a hosted plugin")
	}
	if _, err := s.o.Store.Version(ctx, m.ID, m.Version); err == nil {
		return plugin.Version{}, plugin.ErrConflict
	}
	v := plugin.Version{PluginID: m.ID, Version: m.Version, Review: plugin.Pending, Manifest: m, CreatedAt: s.now()}
	if secret != "" {
		v.HookSecret = s.o.Sealer.Seal(secret, "hook:"+m.ID+"@"+m.Version)
	}
	if approve {
		v.Review = plugin.Approved
	}
	if transactional {
		return v, s.store(ctx, v, src)
	}
	return v, s.persistVersion(ctx, v, src)
}

// Review approves or rejects a version.
func (s *Service) Review(ctx context.Context, id, version string, review plugin.Review, note string) (plugin.Version, error) {
	return s.commands().reviewVersion.Handle(ctx, ReviewVersionRequest{
		PluginID: id, Version: version, Review: review, Note: note,
	})
}

func (s *Service) handleReview(ctx context.Context, r ReviewVersionRequest) (plugin.Version, error) {
	if err := s.o.Store.SetReview(ctx, r.PluginID, r.Version, r.Review, r.Note); err != nil {
		return plugin.Version{}, err
	}
	if err := s.refresh(ctx, r.PluginID, nil, ""); err != nil {
		return plugin.Version{}, err
	}
	return s.o.Store.Version(ctx, r.PluginID, r.Version)
}

// SetAppPlugin records an app's decision on a plugin.
func (s *Service) SetAppPlugin(ctx context.Context, a plugin.AppPlugin) (plugin.AppPlugin, error) {
	return s.commands().setAppPlugin.Handle(ctx, SetAppPluginRequest{AppPlugin: a})
}

func (s *Service) handleSetAppPlugin(ctx context.Context, r SetAppPluginRequest) (plugin.AppPlugin, error) {
	a := r.AppPlugin
	if _, err := s.policy(a.App); err != nil {
		return a, err
	}
	if _, err := s.o.Store.Plugin(ctx, a.PluginID); err != nil {
		return a, err
	}
	if a.Pinned != "" {
		v, err := s.o.Store.Version(ctx, a.PluginID, a.Pinned)
		if err != nil {
			return a, err
		}
		if !v.Installable() {
			return a, plugin.ErrNotApproved
		}
	}
	if a.Permissions != nil {
		a.Permissions = maps.Clone(a.Permissions)
		for tool, p := range a.Permissions {
			if p == plugin.Unset {
				delete(a.Permissions, tool)
			}
		}
	}
	if err := s.o.Store.SaveAppPlugin(ctx, a); err != nil {
		return a, err
	}
	return a, nil
}

func packagePrefix(v plugin.Version) string {
	prefix := "packages/" + v.PluginID + "/" + v.Version + "/"
	if v.PackageDigest != "" {
		prefix += v.PackageDigest + "/"
	}
	return prefix
}

// PageFile is the blob key of a file a version's pages serve, or false
// when the version serves no such file.
func PageFile(v plugin.Version, name string) (string, bool) {
	if !plugin.SafePath(name) || !servedFile(v.Manifest, name) {
		return "", false
	}
	return packagePrefix(v) + "files/" + name, true
}

// servedFile reports whether a file is under a page's directory, or is a
// page's icon.
func servedFile(m *plugin.Manifest, name string) bool {
	return slices.ContainsFunc(m.Pages, func(p plugin.Page) bool {
		if p.File == "" {
			return false
		}
		dir := p.Dir()
		return name == p.Icon || dir == "." && !strings.Contains(name, "/") || strings.HasPrefix(name, dir+"/")
	})
}

// hasEntry reports whether a package names a file to load, as magpie's
// host looks for one: main, exports, or an index file.
func hasEntry(a *plugin.Archive) bool {
	var p struct {
		Main    string          `json:"main"`
		Exports json.RawMessage `json:"exports"`
	}
	_ = json.Unmarshal(a.Files["package.json"], &p)
	if p.Main != "" || len(p.Exports) > 0 {
		return true
	}
	return slices.ContainsFunc([]string{"index.ts", "index.tsx", "index.js", "index.mjs", "index.cjs"}, a.Has)
}

func contentType(name string) string {
	if t := mime.TypeByExtension(path.Ext(name)); t != "" {
		return t
	}
	return "application/octet-stream"
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
