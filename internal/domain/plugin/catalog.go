package plugin

import (
	"net/url"
	"time"
)

// Review is where an operator's review of a version stands.
type Review string

// Reviews.
const (
	Pending  Review = "pending"
	Approved Review = "approved"
	Rejected Review = "rejected"
	// Withdrawn versions were taken back by their publisher while pending.
	Withdrawn Review = "withdrawn"
)

// Plugin is an entry of the market.
type Plugin struct {
	ID        string
	Package   string
	Name      string
	Runtime   Runtime
	Kind      string
	Summary   string
	Summaries map[string]string
	Icon      string
	// Latest is the newest approved version, empty when none is.
	Latest   string
	SourceID string
	// OwnerApp is the app that a content plugin exists for alone, empty for
	// a plugin of the platform.
	OwnerApp string
	// Publisher is who a content plugin comes from, without its times.
	Publisher Publisher
	// HasScripts says whether Latest brings scripts.
	HasScripts bool
	// Suspended and SuspendReason are what an admin of the app decided of
	// the plugin itself; see Stopped.
	Suspended     bool
	SuspendReason string
}

// Stopped reports whether nobody can install or use the plugin, since it or
// its publisher is suspended.
func (p *Plugin) Stopped() bool { return p.Suspended || p.Publisher.Suspended }

// As returns the plugin as a version's manifest describes it.
func (p Plugin) As(m *Manifest) Plugin {
	p.Name, p.Summary, p.Summaries, p.Icon = m.Name, m.Summary, m.Summaries, m.Icon
	p.Runtime, p.Kind, p.Package = m.Runtime, m.Kind(), m.Package
	return p
}

// Version is one version of a plugin.
type Version struct {
	PluginID string
	Version  string
	// Integrity is the tarball's sha512-<base64>, empty for a remote
	// plugin.
	Integrity string
	// PackageDigest selects immutable package and page blobs. Empty on
	// remote plugins and hosted versions published before digest storage.
	// A content version's identifies its files: see FilesDigest.
	PackageDigest string
	Review        Review
	ReviewNote    string
	Manifest      *Manifest
	// HookSecret is the sealed secret that signs the plugin's hooks.
	HookSecret string
	CreatedAt  time.Time
	// ReviewedAt is when an app's admin decided on a content version.
	ReviewedAt time.Time
	// OwnerApp, Publisher and Stopped are those of its plugin when the
	// version was read.
	OwnerApp  string
	Publisher Publisher
	Stopped   bool
}

// Approved reports whether the review lets users install the version.
func (v *Version) Approved() bool { return v.Review == Approved }

// Installable reports whether users may install and use the version: it is
// approved, and neither its plugin nor its publisher is suspended.
func (v *Version) Installable() bool { return v.Approved() && !v.Stopped }

// Source is a registry berth reads plugins from.
type Source struct {
	ID        string
	URL       string
	NPMURL    string
	DistURL   string
	Trusted   bool
	SyncedAt  time.Time
	SyncError string
}

// Validate checks a source's URLs. loopback admits plain http to a
// loopback host, for tests and local registries.
func (s *Source) Validate() error {
	if err := checkURL("url", s.URL, true); err != nil {
		return err
	}
	if s.NPMURL != "" {
		if err := checkURL("npm_url", s.NPMURL, false); err != nil {
			return err
		}
	}
	if s.DistURL != "" {
		if err := checkURL("dist_url", s.DistURL, false); err != nil {
			return err
		}
	}
	return nil
}

func checkURL(field, raw string, required bool) error {
	if raw == "" && !required {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.Scheme != "https" && u.Scheme != "http" {
		return Invalid(field, "must be an http(s) URL")
	}
	return nil
}

// AppPlugin is an app's decision on a plugin.
type AppPlugin struct {
	App      string
	PluginID string
	Allowed  bool
	// Pinned is the version the app's users install, or empty for the
	// latest approved one.
	Pinned string
	// Permissions override the version's for every install in the app.
	Permissions map[string]Permission
}
