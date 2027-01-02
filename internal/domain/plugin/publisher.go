package plugin

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/luminyra/writ"
	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

// Publisher is who content plugins come from: a user of an app, or the app
// itself. Only the app's admins say that one is official or verified.
type Publisher struct {
	ID  string
	App string
	// User is the user it belongs to, empty for the official one.
	User      string
	Official  bool
	Verified  bool
	Suspended bool
	Name      string
	CreatedAt time.Time
	UpdatedAt time.Time
}

// Origin says which publishers' plugins to list.
type Origin string

// Origins.
const (
	OfficialOrigin  Origin = "official"
	CommunityOrigin Origin = "community"
)

// MarketSettings are what an app's admins decide about content plugins.
type MarketSettings struct {
	// Open says whether users may submit plugins.
	Open bool
	// MaxPackage bounds a package's files together, in bytes.
	MaxPackage int
	// MaxPlugins and MaxPending bound the plugins of a community publisher
	// and its versions that wait for review.
	MaxPlugins, MaxPending int
	// ReservedWords may not be in the names of community plugins and
	// publishers.
	ReservedWords []string
	// ScriptModules are the Python modules of the app's sandbox besides the
	// standard library.
	ScriptModules []string
	// Revision counts the changes, 0 when the app never set any.
	Revision int64
}

var pythonName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)

// Settle fills the limits that are 0 with their defaults, as an app has them
// that never set any, and checks the rest.
func (m MarketSettings) Settle() (MarketSettings, error) {
	for _, l := range []struct {
		field         string
		value         *int
		standard, max int
	}{
		{"max_package_bytes", &m.MaxPackage, MaxContentBytes, MaxContentBytes},
		{"max_plugins_per_publisher", &m.MaxPlugins, 20, 1000},
		{"max_pending_per_publisher", &m.MaxPending, 5, 100},
	} {
		if *l.value == 0 {
			*l.value = l.standard
		}
		if *l.value < 0 || *l.value > l.max {
			return m, Invalid(l.field, fmt.Sprintf("must be at most %d", l.max))
		}
	}
	m.ReservedWords, m.ScriptModules = trimmed(m.ReservedWords), trimmed(m.ScriptModules)
	if len(m.ReservedWords) > 500 || slices.ContainsFunc(m.ReservedWords, func(w string) bool { return foldName(w) == "" || utf8.RuneCountInString(w) > 40 }) {
		return m, Invalid("reserved_words", "must be at most 500 words of 1 to 40 characters")
	}
	if len(m.ScriptModules) > 500 || slices.ContainsFunc(m.ScriptModules, func(w string) bool { return !pythonName.MatchString(w) }) {
		return m, Invalid("script_modules", "must be at most 500 names of top-level Python modules")
	}
	return m, nil
}

// trimmed returns words without spaces around them, empty ones and repeats.
func trimmed(words []string) []string {
	out := make([]string, 0, len(words))
	for _, w := range words {
		if w = strings.TrimSpace(w); w != "" && !slices.Contains(out, w) {
			out = append(out, w)
		}
	}
	return out
}

// Rules are what p may send in a package, under the settings.
func (m MarketSettings) Rules(p Publisher) ContentRules {
	return ContentRules{MaxBytes: m.MaxPackage, Scripts: p.Official || p.Verified, Modules: m.ScriptModules}
}

// Reserved says why a community plugin or publisher may not have a name, or
// "". official are the names of the app's official plugins and publisher.
func (m MarketSettings) Reserved(name string, official []string) string {
	folded := foldName(name)
	for _, w := range m.ReservedWords {
		if f := foldName(w); f != "" && strings.Contains(folded, f) {
			return "the name contains a reserved word: " + w
		}
	}
	if slices.ContainsFunc(official, func(o string) bool { return foldName(o) == folded }) {
		return "an official plugin or publisher has that name"
	}
	return ""
}

// foldName is what two names have in common that look alike: compatible
// characters count as one, and case, spaces and punctuation do not count.
func foldName(s string) string {
	s = norm.NFKC.String(cases.Fold().String(norm.NFKC.String(s)))
	return strings.Map(func(r rune) rune {
		if unicode.In(r, unicode.L, unicode.N, unicode.M) && !invisible(r) {
			return r
		}
		return -1
	}, s)
}

// CheckName trims a name that people see and checks that it has from least
// to most characters, on one line, and something to read.
func CheckName(field, name string, least, most int) (string, error) {
	name, err := CheckText(field, name, most, false)
	if err != nil {
		return "", err
	}
	if utf8.RuneCountInString(name) < least || foldName(name) == "" {
		return "", Invalid(field, fmt.Sprintf("must be %d to %d characters with letters or digits", least, most))
	}
	return name, nil
}

// CheckText trims a text that people see and checks that it has at most most
// characters, none of which are controls. lines allows more than one line.
func CheckText(field, text string, most int, lines bool) (string, error) {
	text = strings.TrimSpace(text)
	if utf8.RuneCountInString(text) > most {
		return "", Invalid(field, fmt.Sprintf("must be at most %d characters", most))
	}
	if !utf8.ValidString(text) || strings.ContainsFunc(text, func(r rune) bool {
		return unicode.IsControl(r) && !(lines && (r == '\n' || r == '\r' || r == '\t'))
	}) {
		return "", Invalid(field, "has control characters")
	}
	return text, nil
}

// CanBecome reports whether a review may move from r to to: a pending version
// is decided on or withdrawn, and an approved one may still be rejected.
// Everything else needs a new version.
func (r Review) CanBecome(to Review) bool {
	switch r {
	case Pending:
		return to == Approved || to == Rejected || to == Withdrawn
	case Approved:
		return to == Rejected
	}
	return false
}

// ReportState is where a report stands.
type ReportState string

// Report states.
const (
	ReportOpen     ReportState = "open"
	ReportResolved ReportState = "resolved"
)

// ReportReasons are the reasons a user may give.
var ReportReasons = []string{"malicious", "privacy", "infringement", "broken", "other"}

// Report is a user's complaint about a plugin to their app's admins.
type Report struct {
	ID       string
	App      string
	PluginID string
	// PluginName is the plugin's name when the report was read.
	PluginName  string
	User        string
	Reason      string
	Note        string
	State       ReportState
	ResolveNote string
	ResolvedBy  string
	CreatedAt   time.Time
	ResolvedAt  time.Time
}

// Events of content plugins, which berth tells the app's backend of. Their
// name and version are the plugin's, in place of the event's own.
type (
	// SubmissionReviewed is raised when an admin decided on a version.
	SubmissionReviewed struct {
		writ.EventMeta
		App      string `json:"app_id"`
		PluginID string `json:"plugin_id"`
		Name     string `json:"name"`
		Version  string `json:"version"`
		Review   Review `json:"review"`
		Note     string `json:"note"`
		User     string `json:"user_id"`
	}
	// PluginSuspended is raised when an admin suspended a plugin, or lifted
	// that.
	PluginSuspended struct {
		writ.EventMeta
		App       string `json:"app_id"`
		PluginID  string `json:"plugin_id"`
		Name      string `json:"name"`
		Suspended bool   `json:"suspended"`
		Reason    string `json:"reason"`
		User      string `json:"user_id"`
	}
)
