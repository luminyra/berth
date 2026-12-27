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
	PackageDigest string
	Review        Review
	ReviewNote    string
	Manifest      *Manifest
	// HookSecret is the sealed secret that signs the plugin's hooks.
	HookSecret string
	CreatedAt  time.Time
}

// Installable reports whether users may install the version.
func (v *Version) Installable() bool { return v.Review == Approved }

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
