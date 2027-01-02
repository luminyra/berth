package plugin

import (
	"regexp"
	"strings"
)

var (
	pluginID = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)
	// toolName is magpie's rule for the tools of its plugins.
	toolName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,48}$`)
	version  = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z.+_-]{0,63}$`)
	pageID   = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)
	credName = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)
	envName  = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)
	// eventType is an app event: dotted lower-case words, or a prefix
	// ending in ".*".
	eventType = regexp.MustCompile(`^[a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*)*(\.\*)?$`)
)

// Separator joins a plugin's ID and its tool's name in the aggregated MCP
// endpoint: <plugin>__<tool>. Plugin IDs have no underscore, so the first
// separator splits a name.
const Separator = "__"

// ValidID reports whether id is a plugin ID: 1 to 32 lowercase letters,
// digits and hyphens, starting with a letter.
func ValidID(id string) bool { return pluginID.MatchString(id) }

// officialPrefix starts the IDs of apps' official plugins, which the platform's
// plugins do not get, so that neither takes an ID from the other.
const officialPrefix = "o-"

// OfficialID reports whether id is one of an app's official plugin.
func OfficialID(id string) bool {
	return ValidID(id) && len(id) > len(officialPrefix) && strings.HasPrefix(id, officialPrefix)
}

// ValidTool reports whether name is a tool name as magpie allows them.
func ValidTool(name string) bool { return toolName.MatchString(name) }

// ValidVersion reports whether v is a version berth can key on.
func ValidVersion(v string) bool { return version.MatchString(v) }

// ValidEvent reports whether t is an app event type or a prefix of them.
func ValidEvent(t string) bool { return len(t) <= 128 && eventType.MatchString(t) }

// Qualified is the name of a plugin's tool in the aggregated endpoint.
func Qualified(plugin, tool string) string { return plugin + Separator + tool }

// Split returns the plugin and tool of a qualified name.
func Split(name string) (plugin, tool string, ok bool) {
	plugin, tool, ok = strings.Cut(name, Separator)
	return plugin, tool, ok && ValidID(plugin) && tool != ""
}

// IDFromPackage derives a plugin ID from an npm package name: its last
// segment, without the prefixes magpie's community packages carry, such as
// @magpie-community/tools-calc → calc.
func IDFromPackage(pkg string) string {
	name := pkg
	if _, last, ok := strings.CutLast(name, "/"); ok {
		name = last
	}
	for _, prefix := range []string{"tools-", "page-", "opencode-", "magpie-", "berth-"} {
		name = strings.TrimPrefix(name, prefix)
	}
	name = strings.ToLower(name)
	var b strings.Builder
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	id := strings.Trim(b.String(), "-")
	for strings.Contains(id, "--") {
		id = strings.ReplaceAll(id, "--", "-")
	}
	if len(id) > 32 {
		id = strings.TrimRight(id[:32], "-")
	}
	if id != "" && (id[0] < 'a' || id[0] > 'z') {
		id = "p-" + id
		if len(id) > 32 {
			id = strings.TrimRight(id[:32], "-")
		}
	}
	return id
}
