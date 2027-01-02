package plugins

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"time"

	"github.com/luminyra/berth/internal/domain/plugin"
	"github.com/luminyra/errs"
	"github.com/luminyra/veto"
	"github.com/luminyra/writ"
)

// Submission is a version of a content plugin as its publisher sends it.
type Submission struct {
	// PluginID is the plugin it is a version of. A user leaves it empty for
	// a new one; an admin chooses it.
	PluginID    string
	Name        string
	Summary     string
	Icon        string
	Version     string
	ReleaseNote string
	// Archive is a .zip or .tgz, and Files the files one by one: one of the
	// two.
	Archive []byte
	Files   []plugin.FileData
}

// CheckedSubmission is what the checks found, and the files as berth would
// keep them.
type CheckedSubmission struct {
	Findings []plugin.Finding
	Files    []plugin.File
}

// Submitted is a stored version, or why it was not stored.
type Submitted struct {
	// Version has an empty PluginID when there are findings.
	Version  plugin.Version
	Findings []plugin.Finding
}

// SubmitRequest submits a version for review, as a user or, with Admin, as
// the app's official publisher.
type SubmitRequest struct {
	Caller     Caller
	Submission Submission
	// Admin publishes for the app itself, and PublisherName names its
	// publisher when there is none yet.
	Admin         *Admin
	PublisherName string
}

// Validate checks that the submission says what people need to know of it.
func (r SubmitRequest) Validate() error {
	return veto.All(
		veto.Field("name", r.Submission.Name, veto.Required),
		veto.Field("summary", r.Submission.Summary, veto.Required),
		veto.Field("version", r.Submission.Version, veto.Required),
	)
}

// WithdrawRequest takes back a pending version of the caller's.
type WithdrawRequest struct {
	Caller            Caller
	PluginID, Version string
}

// ReviewSubmissionRequest decides on a version of an app's content plugin.
type ReviewSubmissionRequest struct {
	Admin             Admin
	PluginID, Version string
	Review            plugin.Review
	Note              string
	// Digest is the one of the version that the admin looked at, and Seen its
	// review then. Without Seen only a pending version is decided on.
	Digest string
	Seen   plugin.Review
}

// Validate checks the request.
func (r ReviewSubmissionRequest) Validate() error {
	if r.Review != plugin.Approved && r.Review != plugin.Rejected {
		return plugin.Invalid("review", "must be approved or rejected")
	}
	if r.Review == plugin.Rejected && strings.TrimSpace(r.Note) == "" {
		return plugin.Invalid("note", "must say why the version is rejected")
	}
	return veto.Field("digest", r.Digest, veto.Required)
}

// SuspendPluginRequest suspends a content plugin, or lifts that.
type SuspendPluginRequest struct {
	Admin     Admin
	PluginID  string
	Suspended bool
	Reason    string
}

// Validate checks the request.
func (r SuspendPluginRequest) Validate() error {
	return veto.Field("plugin_id", r.PluginID, veto.Required)
}

// storeSubmissionCmd stores a version whose files are kept already.
type storeSubmissionCmd struct {
	version   plugin.Version
	publisher plugin.Publisher
	// fresh says that the plugin is new, and admin who publishes it for the
	// app, if not a user.
	fresh    bool
	settings plugin.MarketSettings
	admin    *Admin
}

// checked is a submission after its checks.
type checked struct {
	manifest *plugin.Manifest
	files    []plugin.FileData
	findings []plugin.Finding
}

// check runs every check of a submission, as publisher p. It leaves out those
// of empty fields, so that a package can be checked before its texts are
// written.
func (s *Service) check(ctx context.Context, app string, p plugin.Publisher, sub Submission, m plugin.MarketSettings) (checked, error) {
	var out checked
	texts := []struct {
		field string
		value *string
		most  int
	}{{"summary", &sub.Summary, maxSummary}, {"release_note", &sub.ReleaseNote, maxReleaseNote}}
	for _, t := range texts {
		v, err := plugin.CheckText(t.field, *t.value, t.most, t.field == "release_note")
		if err != nil {
			return out, err
		}
		*t.value = v
	}
	if sub.Name != "" {
		name, err := plugin.CheckName("name", sub.Name, 2, maxPluginName)
		if err != nil {
			return out, err
		}
		sub.Name = name
	}
	if err := plugin.CheckIcon(sub.Icon); err != nil {
		return out, err
	}
	if sub.Version != "" && !plugin.ValidContentVersion(sub.Version) {
		return out, plugin.Invalid("version", "must be a semantic version, such as 1.2.0")
	}
	if (len(sub.Archive) > 0) == (len(sub.Files) > 0) {
		return out, plugin.Invalid("archive", "send either an archive or files")
	}
	files, rules := sub.Files, m.Rules(p)
	var found []plugin.Finding
	if len(sub.Archive) > 0 {
		var err error
		if files, found, err = plugin.ReadContent(sub.Archive, rules.MaxBytes); err != nil {
			return out, err
		}
	}
	// Without files the archive was past a bound, which is all there is to say.
	var c plugin.Content
	if len(files) > 0 || len(found) == 0 {
		var more []plugin.Finding
		c, more = plugin.CheckContent(files, rules)
		found = append(found, more...)
	}
	found = append(found, plugin.CheckListing([2]string{"name", sub.Name}, [2]string{"summary", sub.Summary}, [2]string{"release_note", sub.ReleaseNote})...)
	if sub.Name != "" && !p.Official {
		official, err := s.o.Store.OfficialNames(ctx, app)
		if err != nil {
			return out, err
		}
		if why := m.Reserved(sub.Name, official); why != "" {
			found = append(found, plugin.Finding{Code: plugin.FindingName, Detail: why})
		}
	}
	out.files, out.findings = c.Files, found
	out.manifest = &plugin.Manifest{ID: sub.PluginID, Name: sub.Name, Summary: sub.Summary, Icon: sub.Icon, Runtime: plugin.ContentOnly,
		Version: sub.Version, Description: c.Description, Files: plugin.Describe(c.Files), ReleaseNote: sub.ReleaseNote}
	return out, nil
}

// newest returns the highest version among versions, or "".
func newest(versions []plugin.Version, take func(plugin.Version) bool) (plugin.Version, bool) {
	var out plugin.Version
	found := false
	for _, v := range versions {
		if take(v) && (!found || plugin.CompareVersions(v.Version, out.Version) > 0) {
			out, found = v, true
		}
	}
	return out, found
}

// above checks that version is above every version of a plugin, withdrawn and
// rejected ones included: a version that someone saw never changes.
func above(version string, versions []plugin.Version) error {
	last, ok := newest(versions, func(plugin.Version) bool { return true })
	if ok && version != "" && plugin.CompareVersions(version, last.Version) <= 0 {
		return plugin.Invalid("version", "must be above "+last.Version)
	}
	return nil
}

// own returns the versions of a plugin of publisher p, without manifests.
func (s *Service) own(ctx context.Context, p plugin.Publisher, pluginID string) ([]plugin.Version, error) {
	versions, err := s.o.Store.VersionStates(ctx, pluginID)
	if err != nil {
		return nil, err
	}
	if len(versions) == 0 || p.ID == "" || versions[0].Publisher.ID != p.ID {
		return nil, plugin.ErrNotFound
	}
	return versions, nil
}

// CheckSubmission runs the checks of Submit for a user and stores nothing.
func (s *Service) CheckSubmission(ctx context.Context, c Caller, sub Submission) (CheckedSubmission, error) {
	status, err := s.mayPublish(ctx, c)
	if err != nil {
		return CheckedSubmission{}, err
	}
	out, err := s.check(ctx, c.App, status.Publisher, sub, status.Settings)
	if err != nil {
		return CheckedSubmission{}, err
	}
	if sub.PluginID != "" {
		versions, err := s.own(ctx, status.Publisher, sub.PluginID)
		if err != nil {
			return CheckedSubmission{}, err
		}
		if err := above(sub.Version, versions); err != nil {
			return CheckedSubmission{}, err
		}
	}
	return CheckedSubmission{Findings: out.findings, Files: out.manifest.Files}, nil
}

// mayPublish charges a submission to the caller's rate, since checking one
// takes a while, and returns as whom they may send it.
func (s *Service) mayPublish(ctx context.Context, c Caller) (PublisherStatus, error) {
	status, err := s.Publisher(ctx, c)
	if err != nil {
		return status, err
	}
	if !status.Settings.Open {
		return status, errClosed
	}
	if status.Publisher.Suspended {
		return status, errSuspended
	}
	return status, s.admit(ctx, c)
}

// Submit checks a version and stores it for review when nothing was found.
func (s *Service) Submit(ctx context.Context, r SubmitRequest) (Submitted, error) {
	return s.commands().submit.Handle(ctx, r)
}

func (s *Service) handleSubmit(ctx context.Context, r SubmitRequest) (Submitted, error) {
	sub := r.Submission
	cmd := storeSubmissionCmd{admin: r.Admin}
	app := r.Caller.App
	var err error
	if r.Admin != nil {
		app = r.Admin.App
		if !plugin.OfficialID(sub.PluginID) {
			return Submitted{}, plugin.Invalid("plugin_id", "must be o- and then 1 to 30 lowercase letters, digits and hyphens")
		}
		if cmd.settings, err = s.MarketSettings(ctx, app); err != nil {
			return Submitted{}, err
		}
		if cmd.publisher, err = s.officialPublisher(ctx, app, r.PublisherName); err != nil {
			return Submitted{}, err
		}
	} else {
		status, err := s.mayPublish(ctx, r.Caller)
		if err != nil {
			return Submitted{}, err
		}
		if status.Publisher.ID == "" {
			return Submitted{}, refused("Choose a publisher name first.")
		}
		cmd.publisher, cmd.settings = status.Publisher, status.Settings
		if sub.PluginID == "" {
			cmd.fresh, sub.PluginID = true, communityID()
		} else if versions, err := s.own(ctx, cmd.publisher, sub.PluginID); err != nil {
			return Submitted{}, err
		} else if err := above(sub.Version, versions); err != nil {
			return Submitted{}, err
		}
		if err := s.room(ctx, cmd); err != nil {
			return Submitted{}, err
		}
	}
	out, err := s.check(ctx, app, cmd.publisher, sub, cmd.settings)
	if err != nil || len(out.findings) > 0 {
		return Submitted{Findings: out.findings}, err
	}
	if out.manifest.Summary == "" {
		return Submitted{}, plugin.Invalid("summary", "must not be empty")
	}
	cmd.version = plugin.Version{PluginID: sub.PluginID, Version: sub.Version, PackageDigest: plugin.FilesDigest(out.manifest.Files),
		Review: plugin.Pending, Manifest: out.manifest, CreatedAt: s.now()}
	tgz, err := plugin.PackFiles(out.files)
	if err != nil {
		return Submitted{}, err
	}
	if err := s.o.Blobs.Put(ctx, packagePrefix(cmd.version)+"package.tgz", tgz, "application/gzip"); err != nil {
		return Submitted{}, err
	}
	v, err := s.commands().storeSubmission.Handle(ctx, cmd)
	if err != nil {
		s.dropUnused(ctx, cmd.version)
	}
	return Submitted{Version: v}, err
}

// dropUnused deletes the package of a version that was refused after all. The
// same version may have come twice, and be stored from the other request.
func (s *Service) dropUnused(ctx context.Context, v plugin.Version) {
	// A caller that hung up leaves nothing behind either.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	stored, err := s.o.Store.Version(ctx, v.PluginID, v.Version)
	if errors.Is(err, plugin.ErrNotFound) || err == nil && (stored.PackageDigest != v.PackageDigest || stored.Review == plugin.Withdrawn) {
		s.dropPackage(ctx, v)
	}
}

// dropPackage deletes the package of a content version that nobody reads any
// more. What cannot be deleted stays, out of reach.
func (s *Service) dropPackage(ctx context.Context, v plugin.Version) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if err := s.o.Blobs.Delete(ctx, packagePrefix(v)+"package.tgz"); err != nil {
		s.logger().WarnContext(ctx, "package not deleted", slog.String("version", SubmissionID(v)), slog.Any("error", err))
	}
}

// communityID makes the ID of a community plugin, which berth chooses so that
// nobody takes names away.
func communityID() string { return "c-" + strings.ToLower(rand.Text()[:20]) }

// officialPublisher returns the app's own publisher, or one to be made with
// the name when it has none.
func (s *Service) officialPublisher(ctx context.Context, app, name string) (plugin.Publisher, error) {
	p, err := s.o.Store.PublisherOf(ctx, app, "")
	if !errors.Is(err, plugin.ErrNotFound) {
		return p, err
	}
	if name, err = publisherName("publisher_name", name); err != nil {
		return p, err
	}
	now := s.now()
	return plugin.Publisher{App: app, Official: true, Name: name, CreatedAt: now, UpdatedAt: now}, nil
}

// room checks the limits of a community publisher.
func (s *Service) room(ctx context.Context, r storeSubmissionCmd) error {
	if r.fresh {
		published, err := s.o.Store.PublishedBy(ctx, r.publisher.ID)
		if err != nil {
			return err
		}
		if len(published) >= r.settings.MaxPlugins {
			return full(fmt.Sprintf("You have %d plugins, which is as many as a publisher may have.", len(published)))
		}
	}
	pending, err := s.o.Store.PendingOf(ctx, r.publisher.ID)
	if err != nil {
		return err
	}
	if pending >= r.settings.MaxPending {
		return full(fmt.Sprintf("%d of your versions wait for review. Withdraw one or wait.", pending))
	}
	today, err := s.o.Store.SubmittedSince(ctx, r.publisher.ID, s.now().Add(-24*time.Hour))
	if err != nil {
		return err
	}
	if today >= maxDaily {
		return full(fmt.Sprintf("You submitted %d versions within a day, which is as many as a publisher may. Try again tomorrow.", today))
	}
	return nil
}

func full(message string) error {
	return errs.Wrap(plugin.ErrRateLimited, message, errs.Public.Attr(message))
}

// handleStoreSubmission checks again, while it holds the publisher and the
// plugin, what may have changed since the package was checked.
func (s *Service) handleStoreSubmission(ctx context.Context, r storeSubmissionCmd) (plugin.Version, error) {
	v, p, none := r.version, r.publisher, plugin.Version{}
	if p.ID == "" {
		p.ID = s.o.IDs.New()
		if err := s.o.Store.AddPublisher(ctx, p); err != nil {
			return none, err // another admin made it at the same time
		}
	}
	p, err := s.o.Store.LockPublisher(ctx, p.App, p.ID)
	if err != nil {
		return none, err
	}
	if p.Suspended {
		return none, errSuspended
	}
	if v.Manifest.HasScripts() && !p.Official && !p.Verified {
		return none, plugin.ErrConflict
	}
	r.publisher = p
	if !p.Official {
		if err := s.room(ctx, r); err != nil {
			return none, err
		}
	}
	entry := plugin.Plugin{ID: v.PluginID, Name: v.Manifest.Name, Runtime: plugin.ContentOnly, OwnerApp: p.App, Publisher: p}
	if p.Official || r.fresh {
		entry, err = s.o.Store.ClaimPlugin(ctx, entry)
	} else {
		entry, err = s.o.Store.LockPlugin(ctx, p.App, v.PluginID)
	}
	if err != nil {
		return none, err
	}
	if entry.OwnerApp != p.App || entry.Publisher.ID != p.ID {
		return none, errs.Wrap(plugin.ErrConflict, "the ID "+v.PluginID+" is taken", errs.Public.Attr("Another plugin has that ID. Choose another."))
	}
	versions, err := s.o.Store.VersionStates(ctx, v.PluginID)
	if err != nil {
		return none, err
	}
	if r.fresh && len(versions) > 0 {
		return none, plugin.ErrConflict
	}
	if !p.Official && len(versions) >= maxVersions {
		return none, full(fmt.Sprintf("This plugin has %d versions, which is as many as a plugin may have.", len(versions)))
	}
	if err := above(v.Version, versions); err != nil {
		return none, err
	}
	if err := s.o.Store.AddVersion(ctx, v); err != nil {
		return none, err
	}
	if err := s.refresh(ctx, v.PluginID, v.Manifest, ""); err != nil {
		return none, err
	}
	e := AuditEvent{App: p.App, ActorKind: "user", ActorID: p.User, Action: "submission.create", Resource: "plugin", ResourceID: v.PluginID,
		Outcome: "success", Attrs: map[string]any{"version": v.Version, "name": v.Manifest.Name, "digest": v.PackageDigest}}
	if r.admin != nil {
		s.auditAdmin(ctx, *r.admin, e)
	} else {
		s.audit(ctx, e)
	}
	return s.o.Store.Version(ctx, v.PluginID, v.Version)
}

// PublishedPlugin is a plugin of a publisher with its newest versions, newest
// first, and its newest approved one.
type PublishedPlugin struct {
	Plugin   plugin.Plugin
	Versions []plugin.Version
}

// MySubmissions lists the plugins of the caller's publisher.
func (s *Service) MySubmissions(ctx context.Context, c Caller) ([]PublishedPlugin, error) {
	if err := person(c); err != nil {
		return nil, err
	}
	p, err := s.publisherOf(ctx, c)
	if err != nil || p.ID == "" {
		return nil, err
	}
	plugins, err := s.o.Store.PublishedBy(ctx, p.ID)
	if err != nil {
		return nil, err
	}
	ids := make([]string, len(plugins))
	for i, x := range plugins {
		ids[i] = x.ID
	}
	versions, err := s.o.Store.VersionsOf(ctx, shownVersions, ids...)
	if err != nil {
		return nil, err
	}
	byPlugin := map[string][]plugin.Version{}
	for _, v := range versions {
		byPlugin[v.PluginID] = append(byPlugin[v.PluginID], v)
	}
	out := make([]PublishedPlugin, 0, len(plugins))
	for _, x := range plugins {
		if vs := byPlugin[x.ID]; len(vs) > 0 {
			out = append(out, PublishedPlugin{Plugin: x.As(vs[0].Manifest), Versions: vs})
		}
	}
	return out, nil
}

// Withdraw takes back a pending version of the caller's and deletes its
// package.
func (s *Service) Withdraw(ctx context.Context, r WithdrawRequest) (plugin.Version, error) {
	return s.commands().withdraw.Handle(ctx, r)
}

func (s *Service) handleWithdraw(ctx context.Context, r WithdrawRequest) (plugin.Version, error) {
	c := r.Caller
	if err := person(c); err != nil {
		return plugin.Version{}, err
	}
	v, err := s.submission(ctx, c.App, r.PluginID, r.Version)
	if err == nil && v.Publisher.User != c.User {
		err = plugin.ErrNotFound
	}
	if err != nil {
		return plugin.Version{}, err
	}
	if !v.Review.CanBecome(plugin.Withdrawn) {
		const message = "Only a version that waits for review can be withdrawn."
		return plugin.Version{}, errs.Wrap(plugin.ErrConflict, message, errs.Public.Attr(message))
	}
	if err := s.o.Store.MoveReview(ctx, v, plugin.Withdrawn, "", time.Time{}); err != nil {
		return plugin.Version{}, err
	}
	s.audit(ctx, AuditEvent{App: c.App, ActorKind: "user", ActorID: c.User, Action: "submission.withdraw", Resource: "plugin",
		ResourceID: v.PluginID, Outcome: "success", Attrs: map[string]any{"version": v.Version}})
	return s.o.Store.Version(ctx, v.PluginID, v.Version)
}

// submission returns a version of a content plugin that the app owns.
func (s *Service) submission(ctx context.Context, app, pluginID, version string) (plugin.Version, error) {
	v, err := s.o.Store.Version(ctx, pluginID, version)
	if err != nil {
		return plugin.Version{}, err
	}
	if app == "" || v.OwnerApp != app {
		return plugin.Version{}, plugin.ErrNotFound
	}
	return v, nil
}

// Submissions lists the versions of an app's content plugins, newest first,
// in one state or in all.
func (s *Service) Submissions(ctx context.Context, app string, review plugin.Review, token string) ([]ReviewedSubmission, string, error) {
	pos, err := readCursor("page_token", token, app, "submissions", string(review))
	if err != nil {
		return nil, "", err
	}
	rows, err := s.o.Store.Submissions(ctx, SubmissionFilter{PageFilter: pos.filter(marketPage), App: app, Review: review})
	if err != nil {
		return nil, "", err
	}
	rows, next, err := pageOf(rows, marketPage, pos, func(v plugin.Version) (time.Time, string) { return v.CreatedAt, SubmissionID(v) })
	if err != nil {
		return nil, "", err
	}
	ids := make([]string, len(rows))
	for i, v := range rows {
		ids[i] = v.PluginID
	}
	list, err := s.o.Store.PluginsByID(ctx, ids...)
	if err != nil {
		return nil, "", err
	}
	byID := make(map[string]plugin.Plugin, len(list))
	for _, p := range list {
		byID[p.ID] = p
	}
	out := make([]ReviewedSubmission, len(rows))
	for i, v := range rows {
		out[i] = ReviewedSubmission{Plugin: byID[v.PluginID].As(v.Manifest), Version: v}
	}
	return out, next, nil
}

// ReviewedSubmission is a version as an admin looks at it.
type ReviewedSubmission struct {
	// Plugin is as the version describes it.
	Plugin  plugin.Plugin
	Version plugin.Version
	// Previous is the newest approved version besides it, or nil. Lists leave
	// it out.
	Previous *plugin.Version
}

// Submission returns a version of an app's content plugin and what to compare
// it to.
func (s *Service) Submission(ctx context.Context, app, pluginID, version string) (ReviewedSubmission, error) {
	v, err := s.submission(ctx, app, pluginID, version)
	if err != nil {
		return ReviewedSubmission{}, err
	}
	p, err := s.o.Store.Plugin(ctx, pluginID)
	if err != nil {
		return ReviewedSubmission{}, err
	}
	versions, err := s.o.Store.VersionStates(ctx, pluginID)
	if err != nil {
		return ReviewedSubmission{}, err
	}
	out := ReviewedSubmission{Plugin: p.As(v.Manifest), Version: v}
	if last, ok := newest(versions, func(x plugin.Version) bool { return x.Approved() && x.Version != version }); ok {
		prev, err := s.o.Store.Version(ctx, pluginID, last.Version)
		if err != nil {
			return ReviewedSubmission{}, err
		}
		out.Previous = &prev
	}
	return out, nil
}

// SubmissionFile returns a file of a version of an app's content plugin.
func (s *Service) SubmissionFile(ctx context.Context, app, pluginID, version, name string) (plugin.File, []byte, error) {
	v, err := s.submission(ctx, app, pluginID, version)
	if err != nil {
		return plugin.File{}, nil, err
	}
	if v.Review == plugin.Withdrawn {
		const message = "The files of a withdrawn version are deleted."
		return plugin.File{}, nil, errs.Wrap(plugin.ErrNotFound, message, errs.Public.Attr(message))
	}
	return s.contentFile(ctx, v, name)
}

// contentFile returns a file of a content version.
func (s *Service) contentFile(ctx context.Context, v plugin.Version, name string) (plugin.File, []byte, error) {
	f, ok := v.Manifest.File(name)
	if !ok {
		return f, nil, plugin.ErrNotFound
	}
	files, err := s.contentFiles(ctx, v)
	if err != nil {
		return f, nil, err
	}
	for _, x := range files {
		if x.Path == name {
			return f, x.Data, nil
		}
	}
	return f, nil, plugin.ErrIntegrity
}

// contentFiles reads the files of a content version, and checks that they
// are the ones it was reviewed with.
func (s *Service) contentFiles(ctx context.Context, v plugin.Version) ([]plugin.FileData, error) {
	r, _, err := s.o.Blobs.Get(ctx, packagePrefix(v)+"package.tgz")
	if err != nil {
		return nil, fmt.Errorf("the files of %s: %w", SubmissionID(v), err)
	}
	// Compression adds little to files that do not shrink.
	tgz, err := io.ReadAll(io.LimitReader(r, 2*plugin.MaxContentBytes))
	if err := errors.Join(err, r.Close()); err != nil {
		return nil, err
	}
	return plugin.UnpackFiles(tgz, v.Manifest.Files)
}

// ReviewSubmission approves or rejects a version of an app's content plugin.
// It decides on exactly the files with the digest, and only while the review
// stands where the admin saw it.
func (s *Service) ReviewSubmission(ctx context.Context, r ReviewSubmissionRequest) (plugin.Version, error) {
	return s.commands().reviewSubmission.Handle(ctx, r)
}

func (s *Service) handleReviewSubmission(ctx context.Context, r ReviewSubmissionRequest) (plugin.Version, error) {
	note, err := plugin.CheckText("note", r.Note, maxNote, true)
	if err != nil {
		return plugin.Version{}, err
	}
	// What is read here is what the admin decides on. The lock then keeps the
	// plugin's entry in step with its versions, and MoveReview fails when
	// another decision or a withdrawal came first.
	v, err := s.submission(ctx, r.Admin.App, r.PluginID, r.Version)
	if err != nil {
		return plugin.Version{}, err
	}
	if v.PackageDigest != r.Digest || v.Review != cmp.Or(r.Seen, plugin.Pending) || !v.Review.CanBecome(r.Review) {
		return plugin.Version{}, plugin.ErrConflict
	}
	if _, err := s.o.Store.LockPlugin(ctx, r.Admin.App, v.PluginID); err != nil {
		return plugin.Version{}, err
	}
	now := s.now()
	if err := s.o.Store.MoveReview(ctx, v, r.Review, note, now); err != nil {
		return plugin.Version{}, err
	}
	if err := s.refresh(ctx, v.PluginID, nil, ""); err != nil {
		return plugin.Version{}, err
	}
	s.auditAdmin(ctx, r.Admin, AuditEvent{Action: "submission.review", Resource: "plugin", ResourceID: v.PluginID, Reason: note,
		Attrs: map[string]any{"version": v.Version, "review": string(r.Review), "digest": v.PackageDigest}})
	if !v.Publisher.Official {
		writ.Raise(ctx, &plugin.SubmissionReviewed{EventMeta: writ.EventMeta{Name: NoticeSubmissionReviewed, Aggregate: v.PluginID, At: now},
			App: v.OwnerApp, PluginID: v.PluginID, Name: v.Manifest.Name, Version: v.Version, Review: r.Review, Note: note, User: v.Publisher.User})
	}
	return s.o.Store.Version(ctx, v.PluginID, v.Version)
}

// SuspendPlugin suspends a content plugin of an app, which stops every
// install of it at its next use, or lifts that.
func (s *Service) SuspendPlugin(ctx context.Context, r SuspendPluginRequest) (plugin.Plugin, error) {
	return s.commands().suspendPlugin.Handle(ctx, r)
}

func (s *Service) handleSuspendPlugin(ctx context.Context, r SuspendPluginRequest) (plugin.Plugin, error) {
	reason, err := plugin.CheckText("reason", r.Reason, maxNote, true)
	if err != nil {
		return plugin.Plugin{}, err
	}
	p, err := s.o.Store.LockPlugin(ctx, r.Admin.App, r.PluginID)
	if err != nil || p.Suspended == r.Suspended {
		return p, err
	}
	p.Suspended, p.SuspendReason = r.Suspended, ""
	if r.Suspended {
		p.SuspendReason = reason
	}
	if err := s.o.Store.SuspendPlugin(ctx, p); err != nil {
		return plugin.Plugin{}, err
	}
	s.auditAdmin(ctx, r.Admin, AuditEvent{Action: "plugin.suspend", Resource: "plugin", ResourceID: p.ID, Reason: reason,
		Attrs: map[string]any{"suspended": r.Suspended}})
	if !p.Publisher.Official {
		writ.Raise(ctx, &plugin.PluginSuspended{EventMeta: writ.EventMeta{Name: NoticePluginSuspended, Aggregate: p.ID, At: s.now()},
			App: p.OwnerApp, PluginID: p.ID, Name: p.Name, Suspended: r.Suspended, Reason: reason, User: p.Publisher.User})
	}
	return p, nil
}
