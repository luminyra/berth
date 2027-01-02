// Package berth assembles and runs the berth process: its configuration,
// its adapters and the servers, workers and jobs that srv runs. It is the
// only package that knows every layer.
package berth

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"io"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/luminyra/berth/internal/adapter/oauth"
	"github.com/luminyra/berth/internal/domain/plugin"
	"github.com/luminyra/berth/internal/port/rpc"
	"github.com/luminyra/cask"
	"github.com/luminyra/codec/toml"
	"github.com/luminyra/conf"
	"github.com/luminyra/hail"
	"github.com/luminyra/obs/telemetry"
	"github.com/luminyra/seal"
	"github.com/luminyra/seal/box"
	"github.com/luminyra/seal/safe"
	"github.com/luminyra/silo"
	"github.com/luminyra/sl"
	"github.com/luminyra/srv"
	"github.com/luminyra/veto"
)

// Config is the whole configuration. berth reads it at start; a change
// takes effect after a restart.
type Config struct {
	// Apps are the ward apps berth serves, each with its own users,
	// installs and policy.
	Apps []App `toml:"apps"`
	// OAuthClients are operator-owned registrations for remote plugins.
	OAuthClients []oauth.Registration `toml:"oauth_clients"`
	// Operators are the keys of berth's operators, who run the market:
	// sources, imports and reviews.
	Operators []Key `toml:"operators"`
	// Auth checks ward's access tokens, and a gateway's signed headers.
	Auth Auth `toml:"auth" env:"AUTH"`
	// Ward, when set, is ward's gRPC API, from which berth reads the owner
	// of a machine whose identity does not say, behind a gateway. The
	// apps' secret keys are used.
	Ward      *WardAPI         `toml:"ward"`
	Database  cask.PoolConfig  `toml:"database" env:"DATABASE"`
	HTTP      HTTP             `toml:"http" env:"HTTP"`
	GRPC      GRPC             `toml:"grpc" env:"GRPC"`
	Internal  Internal         `toml:"internal" env:"INTERNAL"`
	Pages     Pages            `toml:"pages" env:"PAGES"`
	Secrets   Secrets          `toml:"secrets" env:"SECRETS"`
	Storage   Storage          `toml:"storage" env:"STORAGE"`
	Hosted    Hosted           `toml:"hosted" env:"HOSTED"`
	Network   Network          `toml:"network" env:"NETWORK"`
	Limits    Limits           `toml:"limits" env:"LIMITS"`
	Approvals Approvals        `toml:"approvals" env:"APPROVALS"`
	Market    Market           `toml:"market" env:"MARKET"`
	Log       sl.Config        `toml:"log" env:"LOG"`
	Telemetry telemetry.Config `toml:"telemetry" env:"TELEMETRY"`
	Lifecycle srv.Config       `toml:"lifecycle" env:"LIFECYCLE"`
}

// App is a ward app that berth serves.
type App struct {
	// ID is the app's ID, the aud of its access tokens.
	ID string `toml:"id"`
	// SecretKey is one of the app's ward secret keys (sk_...), with which
	// berth asks ward who owns a machine.
	SecretKey string `toml:"secret_key" secret:"true"`
	// Plugins is open, where the app's users may install every approved
	// plugin the app has not forbidden, or closed, where only those it
	// allowed with SetAppPlugin. Empty is closed.
	Plugins string `toml:"plugins"`
	// DefaultPermission decides the tools nothing else decides: allow, ask
	// or deny. Empty is ask.
	DefaultPermission string `toml:"default_permission"`
	// ReturnURLs are the prefixes that plugin sign-ins may return to.
	ReturnURLs []string `toml:"return_urls"`
	// FrameAncestors are the origins that may show the plugins' pages,
	// such as https://app.example; a native webview needs none.
	FrameAncestors []string `toml:"frame_ancestors"`
	// Optional Ward app roles for interactive console access.
	ConsoleAdminRole    string `toml:"console_admin_role"`
	ConsoleOperatorRole string `toml:"console_operator_role"`
	// ConsoleApp is the ward app of the platform's operators, as in the other
	// services. Those who hold the roles above there manage this app, and are no
	// users of it. berth does not serve it otherwise.
	ConsoleApp string `toml:"console_app"`
	// An app may be deployed dormant and activated by a delegated human.
	RequiresEnrollment bool     `toml:"requires_enrollment"`
	EnrollmentRole     string   `toml:"enrollment_role"`
	EnrollmentTargets  []string `toml:"enrollment_targets"`
	// AdminKeys are the app backend's keys, as berth admin-key prints them.
	AdminKeys []Key `toml:"admin_keys"`
	// Webhook is where berth tells the app's backend what happened:
	// installs, approvals to ask for and their decisions. Only an enabled
	// one is sent to.
	Webhook Webhook `toml:"webhook"`
}

// Key is the record of an admin or operator key: berth keeps its hash.
type Key struct {
	Name string `toml:"name"`
	ID   string `toml:"id"`
	// Hash is the hex SHA-256 of the key.
	Hash string `toml:"hash"`
}

// Webhook is an app backend's webhook endpoint.
type Webhook struct {
	// Enabled sends to the endpoint. One not enabled gets nothing, and its
	// URL and secrets are not checked.
	Enabled bool   `toml:"enabled"`
	URL     string `toml:"url"`
	// Secrets sign each webhook, Standard Webhooks' whsec_ secrets, every
	// one of them, for rotation.
	Secrets []string `toml:"secrets" secret:"true"`
}

// Auth checks ward's access tokens.
type Auth struct {
	// Issuer is ward's issuer setting. ward's keys are read from
	// <issuer>/.well-known/jwks.json, unless JWKSURL says otherwise.
	Issuer  string          `toml:"issuer" env:"ISSUER" required:"true"`
	JWKSURL string          `toml:"jwks_url" env:"JWKS_URL"`
	JWKS    seal.JWKSConfig `toml:"jwks" env:"JWKS"`
	Leeway  time.Duration   `toml:"leeway" env:"LEEWAY" default:"30s"`
	// GatewaySecrets are the secrets with which a gateway such as quay
	// signs the Identity-* headers, each base64 of at least 32 bytes.
	// Empty accepts access tokens alone.
	GatewaySecrets []string `toml:"gateway_secrets" env:"GATEWAY_SECRETS" secret:"true"`
}

// WardAPI is ward's gRPC API.
type WardAPI struct {
	Address  string        `toml:"address" env:"ADDRESS"`
	Insecure bool          `toml:"insecure" env:"INSECURE"`
	CacheTTL time.Duration `toml:"cache_ttl" env:"CACHE_TTL" default:"5m"`
}

// HTTP serves the API over HTTP/JSON and the MCP endpoints.
type HTTP struct {
	Addr string `toml:"addr" env:"ADDR" default:":8080"`
	// PublicURL is how clients reach it, such as https://berth.example: the
	// bridge's URL, the OAuth callback and the pages' connect-src.
	PublicURL      string         `toml:"public_url" env:"PUBLIC_URL" required:"true"`
	TrustedProxies []netip.Prefix `toml:"trusted_proxies" env:"TRUSTED_PROXIES"`
	// MCPHosts are the Host headers the MCP endpoints accept, against DNS
	// rebinding; empty accepts any, but loopback names on a loopback
	// listener.
	MCPHosts []string `toml:"mcp_hosts" env:"MCP_HOSTS"`
}

// GRPC serves the API over gRPC.
type GRPC struct {
	Addr string `toml:"addr" env:"ADDR" default:":9090"`
}

// Internal serves /metrics, /livez, /readyz and the cell API that hosted
// plugins' sandboxes fetch their jobs from: clients must not reach it.
type Internal struct {
	Addr     string `toml:"addr" env:"ADDR" default:":9100"`
	Disabled bool   `toml:"disabled" env:"DISABLED"`
}

// Pages serves plugin pages from an origin of their own.
type Pages struct {
	Addr string `toml:"addr" env:"ADDR" default:":8081"`
	// PublicURL is the pages' origin, such as https://pages.berth.example:
	// another site than the app's and berth's API.
	PublicURL string `toml:"public_url" env:"PUBLIC_URL" required:"true"`
	// TokenTTL bounds a page's bridge token.
	TokenTTL time.Duration `toml:"token_ttl" env:"TOKEN_TTL" default:"15m"`
}

// Secrets are berth's own keys.
type Secrets struct {
	// Keyring seals credentials at rest: seal/safe keys, "id:base64 ...",
	// the first sealing, every one opening, for rotation.
	Keyring string `toml:"keyring" env:"KEYRING" secret:"true" required:"true"`
	// BridgeKey signs pages' bridge tokens: base64 of 32 bytes or more.
	BridgeKey string `toml:"bridge_key" env:"BRIDGE_KEY" secret:"true" required:"true"`
}

// Storage keeps package tarballs and page files: a bucket, or a directory
// for one replica.
type Storage struct {
	Bucket *silo.Config `toml:"bucket"`
	Prefix string       `toml:"prefix" env:"PREFIX" default:"berth/"`
	Dir    string       `toml:"dir" env:"DIR"`
}

// Hosted runs hosted plugins.
type Hosted struct {
	// Runtime is isle (sandboxes, for plugins from anyone), process (local
	// Bun processes, for development and trusted plugins) or off.
	Runtime string `toml:"runtime" env:"RUNTIME" default:"off"`
	Bun     string `toml:"bun" env:"BUN" default:"bun"`
	// Dir is where process cells keep packages and work.
	Dir string `toml:"dir" env:"DIR"`
	// MaxCells bounds the running cells; Idle reaps the unused.
	MaxCells int           `toml:"max_cells" env:"MAX_CELLS" default:"200"`
	Idle     time.Duration `toml:"idle" env:"IDLE" default:"10m"`
	Isle     IsleConfig    `toml:"isle" env:"ISLE"`
}

// IsleConfig is the sandbox service of isle cells.
type IsleConfig struct {
	// Provider is opensandbox.
	Provider string `toml:"provider" env:"PROVIDER" default:"opensandbox"`
	Origin   string `toml:"origin" env:"ORIGIN"`
	APIKey   string `toml:"api_key" env:"API_KEY" secret:"true"`
	Template string `toml:"template" env:"TEMPLATE" default:"berth-host"`
	// Image has Bun and berth's host, and no secrets: deploy/host.Dockerfile.
	Image     string `toml:"image" env:"IMAGE"`
	CPU       int    `toml:"cpu" env:"CPU" default:"1"`
	MemoryMiB int    `toml:"memory_mib" env:"MEMORY_MIB" default:"512"`
	// Network is the network capability required of the provider,
	// restricted by default; "-" requires none.
	Network string `toml:"network" env:"NETWORK" default:"restricted"`
	// CellURL is where sandboxes reach berth's cell API, such as
	// http://berth:9100/cell.
	CellURL string `toml:"cell_url" env:"CELL_URL"`
	// CellAddr, when set, serves the cell API on a listener of its own,
	// apart from the internal listener's metrics and probes, which
	// sandboxes then cannot reach. Empty serves it on the internal one.
	CellAddr string `toml:"cell_addr" env:"CELL_ADDR"`
}

func (c IsleConfig) usesTickets() bool {
	return c.Network != "" && c.Network != "restricted"
}

// Network is what berth may reach for plugins: registries, packages,
// remote servers and sign-ins.
type Network struct {
	// Allow lists private prefixes berth may reach, which are refused
	// otherwise, such as 10.0.0.0/8 for in-cluster MCP servers.
	Allow []netip.Prefix `toml:"allow" env:"ALLOW"`
}

// Limits bound each caller's tool calls.
type Limits struct {
	PerMinute float64 `toml:"per_minute" env:"PER_MINUTE" default:"120"`
	Burst     int     `toml:"burst" env:"BURST" default:"30"`
}

// Approvals tune the approvals of ask tools.
type Approvals struct {
	TTL   time.Duration `toml:"ttl" env:"TTL" default:"24h"`
	Reuse time.Duration `toml:"reuse" env:"REUSE" default:"10m"`
	// Keep is how long an approval, with its arguments and result, is kept
	// after it ended. The audit trail still tells of it.
	Keep time.Duration `toml:"keep" env:"KEEP" default:"2160h"`
	// MaxPending bounds the approvals that one caller has waiting. Those it
	// withdrew count until they would have expired.
	MaxPending int `toml:"max_pending" env:"MAX_PENDING" default:"100"`
}

// Market tunes the sync of the sources.
type Market struct {
	SyncEvery  time.Duration `toml:"sync_every" env:"SYNC_EVERY" default:"1h"`
	MaxPackage int64         `toml:"max_package" env:"MAX_PACKAGE" default:"20971520"`
}

// Decode reads TOML.
func Decode(data []byte, v any) error { return toml.Unmarshal(data, v) }

// Program is how berth loads its configuration: the file that -config or
// BERTH_CONFIG names, then BERTH_ variables.
func Program(lookup func(string) (string, bool)) conf.Program {
	if lookup == nil {
		lookup = os.LookupEnv
	}
	return conf.Program{Name: "berth", Decode: Decode, Keys: "toml", Env: true, Lookup: lookup}
}

// Load reads and validates the configuration.
func Load(args []string, lookup func(string) (string, bool), out io.Writer) (Config, error) {
	program := Program(lookup)
	program.Output = out
	cfg, err := program.Load[Config](args)
	if err != nil && !errors.Is(err, flag.ErrHelp) {
		return cfg, srv.UsageError(err)
	}
	return cfg, err
}

// AppIDs returns the IDs of the apps.
func (c *Config) AppIDs() []string {
	ids := make([]string, len(c.Apps))
	for i, a := range c.Apps {
		ids[i] = a.ID
	}
	return ids
}

// Keys returns the records of the admin and operator keys.
func (c *Config) Keys() []seal.APIKey {
	var keys []seal.APIKey
	for _, a := range c.Apps {
		for _, k := range a.AdminKeys {
			hash, _ := keyHash(k.Hash)
			keys = append(keys, seal.APIKey{ID: k.ID, Hash: hash, Subject: k.Name, Tenant: a.ID, Scopes: []string{rpc.AdminScope}})
		}
	}
	for _, k := range c.Operators {
		hash, _ := keyHash(k.Hash)
		keys = append(keys, seal.APIKey{ID: k.ID, Hash: hash, Subject: k.Name, Tenant: rpc.OperatorTenant, Scopes: []string{rpc.OperatorScope}})
	}
	return keys
}

func keyHash(s string) ([sha256.Size]byte, error) {
	var hash [sha256.Size]byte
	b, err := hex.DecodeString(s)
	if err != nil || len(b) != sha256.Size {
		return hash, errors.New("must be the hex SHA-256 that berth admin-key printed")
	}
	copy(hash[:], b)
	return hash, nil
}

// bridgeKey decodes the bridge key.
func (s Secrets) bridgeKey() ([]byte, error) {
	b, err := box.DecodeBase64(s.BridgeKey)
	if err != nil {
		return nil, errors.New("must be base64")
	}
	if len(b) < 32 {
		return nil, errors.New("must be at least 32 bytes")
	}
	return b, nil
}

func at(list string, i int) string { return list + "[" + strconv.Itoa(i) + "]" }

func checkOrigin(p *veto.Collector, field, raw string) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || (u.Path != "" && u.Path != "/") || u.RawQuery != "" {
		p.Addf(field, "must be an http(s) origin, such as https://berth.example")
	}
}

// Validate reports every invalid setting at once, as a *veto.Error. The
// sections check themselves, in methods that conf does not call a second
// time; what is left relates one to another.
func (c *Config) Validate() error {
	var p veto.Collector
	if len(c.Apps) == 0 {
		p.Addf("apps", "must list at least one app")
	}
	apps := map[string]bool{}
	for i, a := range c.Apps {
		p.Check(at("apps", i), a.validate())
		if a.ID != "" && apps[a.ID] {
			p.Addf(at("apps", i)+".id", "is listed twice")
		}
		apps[a.ID] = true
		if c.Ward != nil && a.SecretKey == "" {
			p.Addf(at("apps", i)+".secret_key", "is required to ask ward who owns a machine")
		}
	}
	consoles := map[string]bool{}
	for i, a := range c.Apps {
		field := at("apps", i)
		if a.ConsoleApp != "" {
			if apps[a.ConsoleApp] || consoles[a.ConsoleApp] || a.ConsoleApp == rpc.OperatorTenant {
				p.Addf(field+".console_app", "must be an app that berth does not serve, and the console of one app alone")
			}
			if a.ConsoleAdminRole == "" {
				p.Addf(field+".console_admin_role", "is required with console_app")
			}
			consoles[a.ConsoleApp] = true
		}
		if (a.EnrollmentRole != "") != (len(a.EnrollmentTargets) > 0) {
			p.Addf(field, "enrollment_role and enrollment_targets must be configured together")
		}
		if a.EnrollmentRole != "" && (strings.TrimSpace(a.EnrollmentRole) != a.EnrollmentRole || a.EnrollmentRole == a.ConsoleAdminRole || a.EnrollmentRole == a.ConsoleOperatorRole || a.RequiresEnrollment) {
			p.Addf(field+".enrollment_role", "use a dedicated role on a statically enabled controller app")
		}
		if (a.RequiresEnrollment || a.EnrollmentRole != "") && a.ID == rpc.OperatorTenant {
			p.Addf(field+".id", "the operator tenant cannot enroll apps or be enrolled")
		}
		if a.RequiresEnrollment && a.ConsoleOperatorRole != "" {
			p.Addf(field+".console_operator_role", "a pending workload cannot grant platform-wide operator access")
		}
		seen := map[string]bool{}
		for _, id := range a.EnrollmentTargets {
			if id == "" || id == "*" || id == a.ID || !apps[id] || seen[id] {
				p.Addf(field+".enrollment_targets", "must name distinct configured target apps, excluding the controller")
			}
			seen[id] = true
		}
	}
	seenClients := map[[2]string]bool{}
	for i, r := range c.OAuthClients {
		field := at("oauth_clients", i)
		if !apps[r.App] {
			p.Addf(field+".app", "must name a configured app")
		}
		k := [2]string{r.App, r.Plugin}
		if seenClients[k] {
			p.Addf(field, "duplicate registration for this app and plugin")
		}
		seenClients[k] = true
		p.Check(field, r.Check())
	}
	for i, k := range c.Operators {
		p.Check(at("operators", i), k.validate())
	}
	c.checkKeyIDs(&p)
	if c.Ward != nil {
		p.Check("ward", c.Ward.validate())
	}
	p.Check("http", c.HTTP.validate())
	p.Check("pages", c.Pages.validate())
	if c.Pages.PublicURL != "" && c.Pages.PublicURL == c.HTTP.PublicURL {
		p.Addf("pages.public_url", "must be another origin than http.public_url")
	}
	p.Check("secrets", c.Secrets.validate())
	p.Check("storage", c.Storage.validate())
	p.Check("hosted", c.Hosted.validate())
	if c.Hosted.Runtime == "isle" && c.Hosted.Isle.usesTickets() && c.Internal.Disabled && c.Hosted.Isle.CellAddr == "" {
		p.Addf("internal.disabled", "isle cells fetch their jobs from the internal listener unless hosted.isle.cell_addr is set")
	}
	p.Check("limits", c.Limits.validate())
	p.Check("approvals", c.Approvals.validate())
	return p.Err()
}

// checkKeyIDs reports the admin and operator keys that share an ID.
func (c *Config) checkKeyIDs(p *veto.Collector) {
	seen := map[string]bool{}
	check := func(field string, keys []Key) {
		for i, k := range keys {
			if seen[k.ID] {
				p.Addf(at(field, i)+".id", "is used twice")
			}
			seen[k.ID] = true
		}
	}
	for i, a := range c.Apps {
		check(at("apps", i)+".admin_keys", a.AdminKeys)
	}
	check("operators", c.Operators)
}

// validate checks an app's settings.
func (a App) validate() error {
	var p veto.Collector
	if a.ID == "" || strings.ContainsAny(a.ID, "/ \t") {
		p.Addf("id", "must be an app ID without slashes or spaces")
	}
	if a.SecretKey != "" && !strings.HasPrefix(a.SecretKey, "sk_") {
		p.Addf("secret_key", "must be a secret key that ward issued, starting with sk_")
	}
	if a.Plugins != "" && a.Plugins != "open" && a.Plugins != "closed" {
		p.Addf("plugins", "must be open or closed")
	}
	if _, err := plugin.ParsePermission(a.DefaultPermission); err != nil {
		p.Addf("default_permission", "must be allow, ask or deny")
	}
	for i, r := range a.ReturnURLs {
		if u, err := url.Parse(r); err != nil || u.Scheme == "" || u.User != nil || u.Fragment != "" ||
			u.Host == "" && (u.Scheme == "https" || u.Scheme == "http") {
			p.Addf(at("return_urls", i), "must be an absolute URL prefix with a host and no user info or fragment")
		}
	}
	for i, o := range a.FrameAncestors {
		checkOrigin(&p, at("frame_ancestors", i), o)
	}
	for i, k := range a.AdminKeys {
		p.Check(at("admin_keys", i), k.validate())
	}
	p.Check("webhook", a.Webhook.validate())
	return p.Err()
}

// validate checks a key's record.
func (k Key) validate() error {
	var p veto.Collector
	if k.Name == "" || k.ID == "" {
		p.Addf("", "needs a name and an id")
	}
	_, err := keyHash(k.Hash)
	p.Check("hash", err)
	return p.Err()
}

// validate checks an enabled webhook.
func (w Webhook) validate() error {
	if !w.Enabled {
		return nil
	}
	var p veto.Collector
	if u, err := url.Parse(w.URL); err != nil || u.Scheme != "https" && u.Scheme != "http" || u.Host == "" {
		p.Addf("url", "must be an http(s) URL")
	}
	if len(w.Secrets) == 0 {
		p.Addf("secrets", "must have a secret")
	}
	for i, s := range w.Secrets {
		_, err := hail.ParseSecret(s)
		p.Check(at("secrets", i), err)
	}
	return p.Err()
}

// validate checks how to reach ward.
func (w WardAPI) validate() error {
	return veto.Field("address", w.Address, veto.Required)
}

// validate checks the public URL, which conf requires.
func (h HTTP) validate() error {
	var p veto.Collector
	if h.PublicURL != "" {
		checkOrigin(&p, "public_url", h.PublicURL)
	}
	return p.Err()
}

// validate checks the public URL, which conf requires.
func (c Pages) validate() error {
	var p veto.Collector
	if c.PublicURL != "" {
		checkOrigin(&p, "public_url", c.PublicURL)
	}
	return p.Err()
}

// validate checks the keys, which conf requires.
func (s Secrets) validate() error {
	var p veto.Collector
	if s.Keyring != "" {
		_, err := safe.ParseKeyring(s.Keyring)
		p.Check("keyring", err)
	}
	if s.BridgeKey != "" {
		_, err := s.bridgeKey()
		p.Check("bridge_key", err)
	}
	return p.Err()
}

// validate checks where packages are kept.
func (s Storage) validate() error {
	var p veto.Collector
	if s.Bucket == nil && s.Dir == "" {
		p.Addf("", "needs a bucket or a dir")
	}
	if s.Bucket != nil {
		p.Check("bucket", s.Bucket.Validate())
	}
	return p.Err()
}

// validate checks the runtime of hosted plugins.
func (h Hosted) validate() error {
	var p veto.Collector
	switch h.Runtime {
	case "off", "process":
	case "isle":
		if h.Isle.Provider != "opensandbox" {
			p.Addf("isle.provider", "must be opensandbox")
		}
		if h.Isle.Origin == "" || h.Isle.APIKey == "" || h.Isle.Image == "" {
			p.Addf("isle", "needs origin, api_key and image")
		}
		if h.Isle.usesTickets() && h.Isle.CellURL == "" {
			p.Addf("isle.cell_url", "required for ticket delivery")
		}
	default:
		p.Addf("runtime", "must be isle, process or off")
	}
	return p.Err()
}

// validate checks the limits.
func (l Limits) validate() error {
	if l.PerMinute <= 0 || l.Burst <= 0 {
		return errors.New("per_minute and burst must be positive")
	}
	return nil
}

// validate checks what keeps approvals bounded.
func (a Approvals) validate() error {
	if a.MaxPending <= 0 {
		return errors.New("max_pending must be positive")
	}
	if a.Keep <= 0 || a.Keep < a.Reuse {
		return errors.New("keep must be positive and no shorter than reuse")
	}
	return nil
}
