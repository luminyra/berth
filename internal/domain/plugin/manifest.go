package plugin

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"path"
	"slices"
	"strings"
)

// Runtime says where a plugin's tools run.
type Runtime string

// Runtimes.
const (
	// Hosted plugins are npm packages in magpie's community plugin format,
	// which berth runs in its Bun host.
	Hosted Runtime = "hosted"
	// Remote plugins are MCP servers that berth calls for the user.
	Remote Runtime = "remote"
	// Content plugins are instructions, reference files and scripts that
	// agents read. They have no tools, and berth runs nothing of them.
	ContentOnly Runtime = "content"
)

// Manifest is what one version of a plugin gives and needs, as berth reads
// it from a package's package.json or a remote plugin's manifest.
type Manifest struct {
	ID        string            `json:"id"`
	Name      string            `json:"name"`
	Summary   string            `json:"summary,omitempty"`
	Summaries map[string]string `json:"summaries,omitempty"`
	Icon      string            `json:"icon,omitempty"`
	Runtime   Runtime           `json:"runtime"`
	// Package is the npm package of a hosted plugin.
	Package string `json:"package,omitempty"`
	Version string `json:"version"`
	// Tools are the tools the version gives. A hosted version's are what
	// its tool hook returned when berth loaded it; a remote version's are
	// those its manifest lists, or none, when berth lists them from the
	// server for each install.
	Tools []Tool `json:"tools,omitempty"`
	// ToolRules are the manifest's own rules for tools, by name, which the
	// tools that a hosted plugin reports take.
	ToolRules map[string]ToolRule `json:"tool_rules,omitempty"`
	// DefaultPermission applies to the version's tools that set none.
	DefaultPermission Permission `json:"default_permission,omitempty"`
	Pages             []Page     `json:"pages,omitempty"`
	// Permissions are the reads the pages make through the bridge, such as
	// "profile:read".
	Permissions []string `json:"permissions,omitempty"`
	// Options are the plugin's options and their defaults.
	Options     map[string]any `json:"options,omitempty"`
	Credentials []Credential   `json:"credentials,omitempty"`
	// Network lists the hosts a hosted plugin may reach.
	Network []string `json:"network,omitempty"`
	// Events are the app events the plugin's hook takes.
	Events []string `json:"events,omitempty"`
	// Dependencies says that the package has runtime dependencies that the
	// host installs before it loads it.
	Dependencies bool    `json:"dependencies,omitempty"`
	Server       *Server `json:"server,omitempty"`
	Hooks        *Hooks  `json:"hooks,omitempty"`
	// Description, Files and ReleaseNote are a content version's: what its
	// SKILL.md says it is for, its files by path, and what is new in it.
	Description string `json:"description,omitempty"`
	Files       []File `json:"files,omitempty"`
	ReleaseNote string `json:"release_note,omitempty"`
}

// Tool is a tool a version gives.
type Tool struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Input       json.RawMessage `json:"input_schema"`
	Permission  Permission      `json:"permission,omitempty"`
	ReadOnly    bool            `json:"read_only,omitempty"`
}

// ToolRule is what a manifest says of one of its tools.
type ToolRule struct {
	Permission Permission `json:"permission,omitempty"`
	ReadOnly   bool       `json:"read_only,omitempty"`
}

// Page is a page a version ships: a file of a hosted package, or a URL of
// a remote plugin's own.
type Page struct {
	ID     string            `json:"id"`
	Title  string            `json:"title"`
	Titles map[string]string `json:"titles,omitempty"`
	File   string            `json:"file,omitempty"`
	Icon   string            `json:"icon,omitempty"`
	URL    string            `json:"url,omitempty"`
}

// Dir is the directory of the page's file, whose files berth serves with
// it.
func (p Page) Dir() string { return path.Dir(p.File) }

// Credential is a credential a plugin needs from the user.
type Credential struct {
	Name     string `json:"name"`
	Label    string `json:"label,omitempty"`
	Kind     string `json:"kind"`
	Required bool   `json:"required,omitempty"`
	// Env is the environment variable a hosted plugin reads it from.
	Env string `json:"env,omitempty"`
}

// Credential kinds.
const (
	SecretCredential = "secret"
	OAuthCredential  = "oauth2"
)

// Server is a remote plugin's MCP server.
type Server struct {
	// URL is its Streamable HTTP endpoint.
	URL  string `json:"url"`
	Auth Auth   `json:"auth"`
}

// Auth is how berth authenticates to a remote server for a user.
type Auth struct {
	// Type is none, bearer (the credential as a bearer token), header (the
	// credential in Header) or oauth2 (an OAuth 2.1 sign-in).
	Type string `json:"type"`
	// Header names the header of type header, such as X-Api-Key.
	Header string `json:"header,omitempty"`
	// Credential names the credential of type bearer or header.
	Credential string `json:"credential,omitempty"`
	OAuth      *OAuth `json:"oauth,omitempty"`
}

// Auth types.
const (
	AuthNone   = "none"
	AuthBearer = "bearer"
	AuthHeader = "header"
	AuthOAuth  = "oauth2"
)

// OAuth configures a remote plugin's OAuth 2.1 sign-in. Without ClientID,
// berth registers itself with the authorization server dynamically.
type OAuth struct {
	ClientID string   `json:"client_id,omitempty"`
	Scopes   []string `json:"scopes,omitempty"`
	// Issuer is the authorization server, when the server's protected
	// resource metadata does not name it.
	Issuer string `json:"issuer,omitempty"`
}

// Hooks is where a remote plugin takes the app events it subscribes to.
// The secret that signs them is kept apart from the manifest.
type Hooks struct {
	URL    string   `json:"url"`
	Events []string `json:"events"`
}

// OAuthName is the credential under which an OAuth sign-in's tokens are
// kept.
const OAuthName = "oauth"

// Tool returns the version's tool name and whether it has it.
func (m *Manifest) Tool(name string) (Tool, bool) {
	i := slices.IndexFunc(m.Tools, func(t Tool) bool { return t.Name == name })
	if i < 0 {
		return Tool{}, false
	}
	return m.Tools[i], true
}

// Page returns the version's page id.
func (m *Manifest) Page(id string) (Page, bool) {
	i := slices.IndexFunc(m.Pages, func(p Page) bool { return p.ID == id })
	if i < 0 {
		return Page{}, false
	}
	return m.Pages[i], true
}

// Credential returns the credential name.
func (m *Manifest) Credential(name string) (Credential, bool) {
	i := slices.IndexFunc(m.Credentials, func(c Credential) bool { return c.Name == name })
	if i < 0 {
		return Credential{}, false
	}
	return m.Credentials[i], true
}

// NeedsSignIn reports whether the plugin's server takes an OAuth sign-in.
func (m *Manifest) NeedsSignIn() bool {
	return m.Server != nil && m.Server.Auth.Type == AuthOAuth
}

// Kind keeps the original tool and page categories for existing clients.
// Event subscriptions are listed separately on the version.
func (m *Manifest) Kind() string {
	if m.Runtime == ContentOnly {
		return "content"
	}
	var kinds []string
	if len(m.Tools) > 0 || m.Runtime == Remote {
		kinds = append(kinds, "tools")
	}
	if len(m.Pages) > 0 {
		kinds = append(kinds, "page")
	}
	if len(kinds) == 0 && len(m.Events) > 0 {
		return "events"
	}
	return strings.Join(kinds, ",")
}

// SetTools sets the tools a hosted plugin reported, with the rules of the
// manifest applied, and checks them.
func (m *Manifest) SetTools(tools []Tool) error {
	out := make([]Tool, 0, len(tools))
	for _, t := range tools {
		if !ValidTool(t.Name) {
			return BadManifest(fmt.Sprintf("tool %q is not a valid name", t.Name))
		}
		if len(t.Input) == 0 {
			t.Input = json.RawMessage(`{"type":"object","properties":{}}`)
		}
		if r, ok := m.ToolRules[t.Name]; ok {
			if r.Permission != Unset {
				t.Permission = r.Permission
			}
			t.ReadOnly = t.ReadOnly || r.ReadOnly
		}
		out = append(out, t)
	}
	slices.SortFunc(out, func(a, b Tool) int { return strings.Compare(a.Name, b.Name) })
	m.Tools = out
	return nil
}

// packageJSON is what berth reads of a package's package.json.
type packageJSON struct {
	Name         string            `json:"name"`
	Version      string            `json:"version"`
	Description  string            `json:"description"`
	Main         string            `json:"main"`
	Exports      json.RawMessage   `json:"exports"`
	Dependencies map[string]string `json:"dependencies"`
	Magpie       *magpieManifest   `json:"magpie"`
	Berth        *berthManifest    `json:"berth"`
}

// magpieManifest is the magpie section of a community plugin's
// package.json.
type magpieManifest struct {
	Page *struct {
		Title  string            `json:"title"`
		Titles map[string]string `json:"titles"`
		File   string            `json:"file"`
		Icon   string            `json:"icon"`
	} `json:"page"`
	Permissions []string       `json:"permissions"`
	Options     map[string]any `json:"options"`
}

// berthManifest is the berth section, which a package adds for what magpie
// has no word for. Each field wins over magpie's.
type berthManifest struct {
	ID                string              `json:"id"`
	Name              string              `json:"name"`
	Summary           string              `json:"summary"`
	Summaries         map[string]string   `json:"summaries"`
	Icon              string              `json:"icon"`
	Tools             map[string]ToolRule `json:"tools"`
	DefaultPermission Permission          `json:"default_permission"`
	Pages             []Page              `json:"pages"`
	Permissions       []string            `json:"permissions"`
	Options           map[string]any      `json:"options"`
	Credentials       []Credential        `json:"credentials"`
	Network           []string            `json:"network"`
	Events            []string            `json:"events"`
}

// Listing is what a registry says of a plugin, which fills what its
// manifest leaves out.
type Listing struct {
	ID        string
	Name      string
	Summary   string
	Summaries map[string]string
	Icon      string
}

// ParsePackage reads the manifest of a hosted plugin from its
// package.json. has reports whether the package holds a file, for the
// pages. The tools are not known until the host loads the package.
func ParsePackage(raw []byte, listing Listing, has func(name string) bool) (*Manifest, error) {
	var p packageJSON
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, BadManifest("package.json: " + err.Error())
	}
	if p.Name == "" || !ValidVersion(p.Version) {
		return nil, BadManifest("package.json needs a name and a version")
	}
	m := &Manifest{
		Runtime: Hosted, Package: p.Name, Version: p.Version,
		ID: listing.ID, Name: listing.Name, Summary: listing.Summary, Summaries: listing.Summaries, Icon: listing.Icon,
		Dependencies: len(p.Dependencies) > 0,
	}
	if m.Summary == "" {
		m.Summary = p.Description
	}
	if g := p.Magpie; g != nil {
		if g.Page != nil {
			m.Pages = []Page{{ID: "main", Title: g.Page.Title, Titles: g.Page.Titles, File: g.Page.File, Icon: g.Page.Icon}}
		}
		m.Permissions = g.Permissions
		m.Options = g.Options
	}
	if b := p.Berth; b != nil {
		m.ID = cmpOr(b.ID, m.ID)
		m.Name = cmpOr(b.Name, m.Name)
		m.Summary = cmpOr(b.Summary, m.Summary)
		if b.Summaries != nil {
			m.Summaries = b.Summaries
		}
		m.Icon = cmpOr(b.Icon, m.Icon)
		m.ToolRules = b.Tools
		m.DefaultPermission = b.DefaultPermission
		if b.Pages != nil {
			m.Pages = b.Pages
		}
		if b.Permissions != nil {
			m.Permissions = b.Permissions
		}
		if b.Options != nil {
			m.Options = b.Options
		}
		m.Credentials = b.Credentials
		m.Network = b.Network
		m.Events = b.Events
	}
	m.ID = cmpOr(m.ID, IDFromPackage(p.Name))
	m.Name = cmpOr(m.Name, p.Name)
	if err := m.validate(); err != nil {
		return nil, err
	}
	for _, page := range m.Pages {
		if page.URL != "" {
			return nil, BadManifest("a hosted plugin's page is a file of its package, not a URL")
		}
		if has != nil && !has(page.File) {
			return nil, BadManifest(fmt.Sprintf("page %q names %s, which the package lacks", page.ID, page.File))
		}
	}
	return m, nil
}

// remoteManifest is the manifest of a remote plugin, as an operator or a
// registry gives it.
type remoteManifest struct {
	ID                string            `json:"id"`
	Name              string            `json:"name"`
	Summary           string            `json:"summary"`
	Summaries         map[string]string `json:"summaries"`
	Icon              string            `json:"icon"`
	Version           string            `json:"version"`
	URL               string            `json:"url"`
	Auth              *Auth             `json:"auth"`
	Credentials       []Credential      `json:"credentials"`
	DefaultPermission Permission        `json:"default_permission"`
	Tools             []struct {
		Name        string          `json:"name"`
		Description string          `json:"description"`
		InputSchema json.RawMessage `json:"inputSchema"`
		Permission  Permission      `json:"permission"`
		ReadOnly    bool            `json:"readOnly"`
	} `json:"tools"`
	Pages       []Page         `json:"pages"`
	Permissions []string       `json:"permissions"`
	Options     map[string]any `json:"options"`
	Hooks       *struct {
		URL    string   `json:"url"`
		Secret string   `json:"secret"`
		Events []string `json:"events"`
	} `json:"hooks"`
}

// ParseRemote reads a remote plugin's manifest. It returns the hooks'
// signing secret apart, for berth to seal; the manifest keeps none.
// An explicit id or version takes precedence over the manifest's.
func ParseRemote(raw []byte, listing Listing, id, version string) (m *Manifest, hookSecret string, err error) {
	var r remoteManifest
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&r); err != nil {
		return nil, "", BadManifest(err.Error())
	}
	if err := dec.Decode(new(json.RawMessage)); err != io.EOF {
		return nil, "", BadManifest("unexpected data after the manifest")
	}
	m = &Manifest{
		Runtime: Remote, ID: cmpOr(id, cmpOr(r.ID, listing.ID)), Name: cmpOr(r.Name, listing.Name),
		Summary: cmpOr(r.Summary, listing.Summary), Summaries: r.Summaries, Icon: cmpOr(r.Icon, listing.Icon),
		Version: cmpOr(version, r.Version), Credentials: r.Credentials, DefaultPermission: r.DefaultPermission,
		Pages: r.Pages, Permissions: r.Permissions, Options: r.Options,
		Server: &Server{URL: r.URL, Auth: Auth{Type: AuthNone}},
	}
	if m.Summaries == nil {
		m.Summaries = listing.Summaries
	}
	if r.Auth != nil {
		m.Server.Auth = *r.Auth
	}
	for _, t := range r.Tools {
		input := t.InputSchema
		if len(input) == 0 {
			input = json.RawMessage(`{"type":"object","properties":{}}`)
		}
		m.Tools = append(m.Tools, Tool{Name: t.Name, Description: t.Description, Input: input, Permission: t.Permission, ReadOnly: t.ReadOnly})
		// The server's tools/list is the list; the manifest's entries are
		// rules over it, and the list shown until the server is reached.
		if t.Permission != Unset || t.ReadOnly {
			if m.ToolRules == nil {
				m.ToolRules = map[string]ToolRule{}
			}
			m.ToolRules[t.Name] = ToolRule{Permission: t.Permission, ReadOnly: t.ReadOnly}
		}
	}
	if r.Hooks != nil {
		m.Hooks = &Hooks{URL: r.Hooks.URL, Events: r.Hooks.Events}
		m.Events = r.Hooks.Events
		hookSecret = r.Hooks.Secret
		if !strings.HasPrefix(hookSecret, "whsec_") || len(hookSecret) < 30 {
			return nil, "", BadManifest("hooks need a Standard Webhooks secret, whsec_ and at least 24 bytes in base64")
		}
	}
	if err := m.validate(); err != nil {
		return nil, "", err
	}
	return m, hookSecret, nil
}

func (m *Manifest) validate() error {
	if !ValidID(m.ID) {
		return BadManifest(fmt.Sprintf("id %q must be 1 to 32 lowercase letters, digits and hyphens, starting with a letter", m.ID))
	}
	if !ValidVersion(m.Version) {
		return BadManifest(fmt.Sprintf("version %q is not valid", m.Version))
	}
	if m.Name == "" || len(m.Name) > 100 {
		m.Name = cmpOr(m.Name, m.ID)
		if len(m.Name) > 100 {
			return BadManifest("name is longer than 100 bytes")
		}
	}
	if m.Icon != "" && !strings.HasPrefix(m.Icon, "https://") && !strings.HasPrefix(m.Icon, "data:image/") {
		// magpie names icons it ships; berth has none of those.
		m.Icon = ""
	}
	seen := map[string]bool{}
	for _, t := range m.Tools {
		if !ValidTool(t.Name) || seen[t.Name] {
			return BadManifest(fmt.Sprintf("tool %q is not a valid name, or is listed twice", t.Name))
		}
		seen[t.Name] = true
		if !json.Valid(t.Input) {
			return BadManifest(fmt.Sprintf("tool %q: inputSchema is not JSON", t.Name))
		}
	}
	for name := range m.ToolRules {
		if !ValidTool(name) {
			return BadManifest(fmt.Sprintf("tools.%s is not a valid tool name", name))
		}
	}
	seen = map[string]bool{}
	for _, p := range m.Pages {
		if !pageID.MatchString(p.ID) || seen[p.ID] {
			return BadManifest(fmt.Sprintf("page id %q is not valid, or is listed twice", p.ID))
		}
		seen[p.ID] = true
		if p.Title == "" {
			return BadManifest(fmt.Sprintf("page %q needs a title", p.ID))
		}
		switch {
		case p.File != "" && p.URL != "":
			return BadManifest(fmt.Sprintf("page %q names both a file and a URL", p.ID))
		case p.File != "":
			if !safePath(p.File) || !strings.HasSuffix(p.File, ".html") {
				return BadManifest(fmt.Sprintf("page %q: file must be a relative .html path inside the package", p.ID))
			}
		case p.URL != "":
			if u, err := url.Parse(p.URL); err != nil || u.Scheme != "https" || u.Host == "" {
				return BadManifest(fmt.Sprintf("page %q: url must be https", p.ID))
			}
		default:
			return BadManifest(fmt.Sprintf("page %q names no file or URL", p.ID))
		}
	}
	for _, perm := range m.Permissions {
		if perm == "" || len(perm) > 64 || strings.ContainsAny(perm, " \t\n") {
			return BadManifest(fmt.Sprintf("permission %q is not valid", perm))
		}
	}
	seen = map[string]bool{}
	for _, c := range m.Credentials {
		if !credName.MatchString(c.Name) || c.Name == OAuthName || seen[c.Name] {
			return BadManifest(fmt.Sprintf("credential %q is not a valid name, or is listed twice", c.Name))
		}
		seen[c.Name] = true
		if c.Kind == "" {
			c.Kind = SecretCredential
		}
		if c.Kind != SecretCredential {
			return BadManifest(fmt.Sprintf("credential %q: kind must be secret; sign-ins are the server's auth", c.Name))
		}
		if c.Env != "" && !envName.MatchString(c.Env) {
			return BadManifest(fmt.Sprintf("credential %q: env %q is not an environment variable name", c.Name, c.Env))
		}
	}
	for i := range m.Credentials {
		m.Credentials[i].Kind = SecretCredential
	}
	for _, h := range m.Network {
		if h == "" || strings.ContainsAny(h, "/:@ ") {
			return BadManifest(fmt.Sprintf("network host %q is not a host name", h))
		}
	}
	for _, e := range m.Events {
		if !ValidEvent(e) {
			return BadManifest(fmt.Sprintf("event %q is not an event type", e))
		}
	}
	switch m.Runtime {
	case Hosted:
		if m.Server != nil || m.Hooks != nil {
			return BadManifest("a hosted plugin has no server or hooks")
		}
	case Remote:
		if err := m.validateServer(); err != nil {
			return err
		}
	default:
		return BadManifest("runtime must be hosted or remote")
	}
	return nil
}

func (m *Manifest) validateServer() error {
	s := m.Server
	if s == nil {
		return BadManifest("a remote plugin needs a url")
	}
	if u, err := url.Parse(s.URL); err != nil || u.Host == "" || u.User != nil || u.Scheme != "https" && u.Scheme != "http" {
		return BadManifest("url must be the http(s) URL of an MCP server")
	}
	switch s.Auth.Type {
	case "", AuthNone:
		s.Auth.Type = AuthNone
	case AuthBearer, AuthHeader:
		if _, ok := m.Credential(s.Auth.Credential); !ok {
			return BadManifest("auth.credential must name one of the credentials")
		}
		if s.Auth.Type == AuthHeader && !validHeader(s.Auth.Header) {
			return BadManifest("auth.header must name a header")
		}
	case AuthOAuth:
		if s.Auth.OAuth == nil {
			s.Auth.OAuth = &OAuth{}
		}
		if o := s.Auth.OAuth; o.Issuer != "" {
			if u, err := url.Parse(o.Issuer); err != nil || u.Scheme != "https" && u.Scheme != "http" || u.Host == "" {
				return BadManifest("auth.oauth.issuer must be an http(s) URL")
			}
		}
	default:
		return BadManifest("auth.type must be none, bearer, header or oauth2")
	}
	if h := m.Hooks; h != nil {
		if u, err := url.Parse(h.URL); err != nil || u.Host == "" || u.Scheme != "https" && u.Scheme != "http" {
			return BadManifest("hooks.url must be an http(s) URL")
		}
		if len(h.Events) == 0 {
			return BadManifest("hooks.events must list the events the plugin takes")
		}
	}
	return nil
}

func validHeader(h string) bool {
	if h == "" || len(h) > 64 {
		return false
	}
	switch strings.ToLower(h) {
	case "host", "content-type", "content-length", "mcp-session-id", "mcp-protocol-version", "accept":
		return false
	}
	for _, r := range h {
		if r == '-' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' {
			continue
		}
		return false
	}
	return true
}

// safePath reports whether p is a clean relative path that stays inside
// its root.
func safePath(p string) bool {
	if p == "" || strings.HasPrefix(p, "/") || strings.Contains(p, "\\") || strings.ContainsRune(p, 0) {
		return false
	}
	clean := path.Clean(p)
	return clean == p && clean != "." && clean != ".." && !strings.HasPrefix(clean, "../")
}

// SafePath reports whether p is a clean relative path inside a package.
func SafePath(p string) bool { return safePath(p) }

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
