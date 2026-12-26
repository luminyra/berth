<img align="right" src="https://images.luminyra.dev/luminyra/github/berth/logo-v5.webp" alt="A brass mooring bollard wrapped in coral rope." width="96" height="96">

# berth

berth is the plugin platform of luminyra's apps. An app's users install plugins. The plugins give the users' AI agents tools over MCP, and give the app pages. The app stops adapting each integration by hand: a mail account, a knowledge base or a mini app is a plugin, installed and switched on per user or organization.

<p align="center"><img src="https://images.luminyra.dev/luminyra/github/berth/cover.webp" alt="Two rowboats are tied to a wooden pier with one berth open." width="640"></p>

- **Two runtimes.** A *remote* plugin is an MCP server at a URL, with a manifest. berth proxies its tools with the user's credential or OAuth 2.1 sign-in. A *hosted* plugin is an npm package in [magpie](https://github.com/yetone/magpie)'s community format. berth runs it in a Bun host, so magpie-community tool plugins run unchanged.
- **One MCP endpoint per agent.** `/mcp` serves every tool the caller's installs give, named `<plugin>__<tool>`. `/mcp/plugins/{plugin}` serves one plugin's tools by their own names. Both speak Streamable HTTP through [dock](https://github.com/luminyra/dock), and calls run as the agent's owner.
- **A market.** Operators add registries (magpie's `registry.json`) and import packages. Every tarball is checked against its sha512 integrity. A version from an untrusted source waits for review. Each app allows plugins, pins versions and overrides tool permissions.
- **Permissions and approvals.** Each tool call is allowed, denied, or waits for approval. The app, the user's install, the manifest and the app's default decide, in that order. A waiting call becomes an approval. The app's backend hears of it by webhook and puts it before the owner. Once approved, the call runs once, as sent, and the agent asking again gets the result.
- **Per-agent switches.** An install serves every agent of its owner, or only those the owner picked.
- **Pages.** A plugin's page is served from a sandboxed origin of its own under a strict Content-Security-Policy. A bridge script lets the page call its plugin's tools and options with a short-lived token. The [bridge contract](#the-page-bridge) is all a host app implements, whether in a webview or an iframe.
- **Events.** berth tells the app's backend of installs and approvals with signed webhooks. The backend publishes its own events to the remote plugins that subscribe to them.
- **Audit and limits.** Every call, decision and change is in a hash-chained audit trail ([wake](https://github.com/luminyra/wake)). Each caller's calls are rate-limited.

## Contents

- [Status](#status) · [Quick start](#quick-start) · [How it works](#how-it-works) · [Plugins](#plugins) · [Magpie compatibility](#magpie-compatibility)
- [Agents' MCP endpoints](#agents-mcp-endpoints) · [Permissions and approvals](#permissions-and-approvals) · [The page bridge](#the-page-bridge) · [Events](#events)
- [API](#api) · [Errors](#errors) · [Security](#security) · [Configuration](#configuration) · [Limitations](#limitations) · [Development](#development)

## Status

Unreleased. The configuration, the API, the manifest and the error codes may change.

## Quick start

berth needs PostgreSQL and a [ward](https://github.com/luminyra/ward) that signs users in. `make dev` runs berth and PostgreSQL with Compose. The first time, it writes `deploy/berth.local.toml` from [deploy/berth.toml](deploy/berth.toml), with fresh keys:

```sh
make dev                                # Writes deploy/berth.local.toml and stops
go run ./cmd/berth admin-key -name ops -operator
go run ./cmd/berth admin-key -name backend
$EDITOR deploy/berth.local.toml         # The app's ID, ward's issuer and the two key records
make dev                                # API and MCP on :8080, pages on :8081, gRPC on :9090, metrics on :9100
```

Import a plugin with the operator's key, then install it as a user:

```sh
curl -s localhost:8080/v1/admin/plugins:import -H "Authorization: Bearer $OPERATOR_KEY" \
  -d "{\"pluginId\":\"calc\",\"tarball\":\"$(base64 < calc-0.1.0.tgz)\",\"approve\":true}"
curl -s localhost:8080/v1/installs -H "Authorization: Bearer $USER_TOKEN" -d '{"pluginId":"calc","scope":"SCOPE_USER"}'
```

The user's agents, ward machines whose tokens name their owner, then call `calc__eval` at `http://localhost:8080/mcp`.

## How it works

```
 app client ──ward token──▶ PluginService ─┐
 app backend ──admin key──▶ AdminService   ├─▶ plugins (application) ─▶ PostgreSQL: catalog, installs,
 operator ──operator key──▶ AdminService   │                               sealed credentials, approvals,
 agent (ward machine) ──▶ /mcp ────────────┤                               webhooks (hail), audit (wake)
 plugin page ──bridge token──▶ /v1/bridge ─┘
                                            ├─▶ remote MCP servers (guarded HTTP, OAuth 2.1)
                                            └─▶ hosted cells: Bun host, one per install (isle sandbox or process)
 pages origin :8081 ─▶ /v/{plugin}/{version}/{file}  (package files, bridge.js)
```

berth is stateless apart from PostgreSQL and its blob store (a [silo](https://github.com/luminyra/silo) bucket, or a directory for one replica). The hosted cells of a replica are its own cache. Rate limits are per replica.

## Plugins

A plugin has an ID (`[a-z][a-z0-9-]*`), versions, and a manifest per version.

**Hosted plugins** are npm tarballs. berth reads `package.json`:

```json
{
  "name": "@acme/tools-notes",
  "version": "1.0.0",
  "main": "./index.mjs",
  "magpie": {
    "page": { "title": "Notes", "file": "page/index.html" },
    "permissions": ["notes:read"],
    "options": { "greeting": "hello" }
  },
  "berth": {
    "id": "notes",
    "tools": { "delete": { "permission": "ask" }, "list": { "read_only": true } },
    "default_permission": "allow",
    "credentials": [{ "name": "api_key", "label": "API key", "kind": "secret", "required": true, "env": "NOTES_API_KEY" }],
    "network": ["api.notes.example", "*.notes.example"],
    "pages": [{ "id": "main", "title": "Notes", "file": "page/index.html" }]
  }
}
```

The `magpie` section is magpie's own. The optional `berth` section adds what magpie has no word for, and wins over it: the ID, rules over tools, credentials (given to the plugin as environment variables), the hosts it may reach, and several pages. Tools are not declared: berth loads the package once at import and lists the tools it registers.

**Remote plugins** are added by an operator with a manifest, or listed in a registry entry with `"runtime": "remote"`:

```json
{
  "name": "Mail",
  "version": "1.0.0",
  "url": "https://mcp.mail.example/mcp",
  "auth": { "type": "oauth2", "oauth": { "scopes": ["mail.read"] } },
  "tools": [{ "name": "inbox" }, { "name": "send", "permission": "ask" }],
  "pages": [{ "id": "main", "title": "Mail", "url": "https://mail.example/berth" }],
  "hooks": { "url": "https://mail.example/berth/events", "secret": "whsec_...", "events": ["message.*"] }
}
```

`auth.type` is `none`, `bearer` or `header` (with `credential` naming one of `credentials`, and `header` its header), or `oauth2`. With `oauth2`, berth discovers the authorization server from the server's RFC 9728 metadata (or `oauth.issuer`), registers itself dynamically unless `oauth.client_id` is given, and signs in with PKCE (S256) and a resource indicator. Its authorization, token and registration endpoints must be https (http only on loopback), and metadata naming another issuer is refused. Tokens are sealed at rest and refreshed a minute before they expire, one renewal per install at a time: concurrent calls share one, and replicas take turns on the sign-in's row lock and renew from the latest refresh token, so a rotated one is never spent twice. The server's `tools/list` is the list of tools, cached for five minutes. When the manifest lists tools, they pin the reviewed set: the server cannot add one, and each entry may set its `permission` and `readOnly`. The hook secret is sealed apart from the manifest.

**Registries** are magpie's `registry.json`: `{"version": 1, "plugins": [{"package", "name", "icon", "kind", "summary", ...}]}`. berth takes kinds `tools` and `page`, and skips model providers and themes. A hosted entry is resolved from the entry's own `tarball` and `integrity`, else the source's dist index (`dist_url`), else the npm registry's `dist-tags.latest` (`npm_url`). Every tarball must match its sha512 integrity. Versions from a source added with `trusted` are approved at once. Others wait for `ReviewVersion`. Sources sync every `market.sync_every`.

## Magpie compatibility

The hosted host ([host.mjs](internal/adapter/hosted/host.mjs)) follows magpie's plugin host: it imports the package's entry points, calls every exported plugin function with an OpenCode-style input and the options, and serves each tool of the returned `tool` hook. Arguments may be zod schemas (v3 or v4) or JSON Schema. Results are text, or JSON, which becomes structured content. Each call has 55 seconds, as in magpie. It also gives `input.magpie.option(name)` and `.options()`.

What differs, on purpose:

- `input.$` (Bun's shell) throws: berth runs no shell commands for plugins.
- `input.client`, the OpenCode client, is a stub: there is no OpenCode server.
- `fetch` reaches only the hosts the manifest's `network` lists. In a process cell this is a guard, not a boundary; see [Security](#security).
- Packages with `dependencies` are accepted only if they bundle them. berth runs no `npm install`.
- Event hooks other than `tool` are ignored.

magpie-community's `packages/calc` runs unchanged; the end-to-end tests import it from [testdata/calc](testdata/calc). Pages written for magpie load `_magpie/bridge.js` and use `window.magpie`. berth serves the same script there, with the same API.

## Agents' MCP endpoints

| Endpoint | Tools |
|---|---|
| `POST /mcp` | every tool of the caller's installs, `<plugin>__<tool>` |
| `POST /mcp/plugins/{plugin}` | one plugin's tools, by their own names |

<p align="center"><a href="https://images.luminyra.dev/luminyra/github/berth/demo.webp"><img src="https://images.luminyra.dev/luminyra/github/berth/demo.webp" alt="The calculator tool is calc__eval at /mcp and eval at /mcp/plugins/calc. Both return 3/10 for 0.1 + 0.2." width="760"></a></p>

The caller is authenticated by a ward access token (or a gateway's signed identity). A machine's token names its owner with `owner_id`; otherwise, with `[ward]` configured, berth asks ward. The caller's tools are those of its owner's user installs and of its organization's installs, a user's own install winning over the organization's, that are enabled, serve that agent, are offered by the app and are at an approved version. Hosts are checked against `http.mcp_hosts` against DNS rebinding. Calls are rate-limited per app and caller, and every call is audited.

## Permissions and approvals

Each call's permission is decided as follows: the app's override (`SetAppPlugin.tool_permissions`) if it denies or asks; else the user's install setting; else the app's; else the manifest's tool rule or `default_permission`; else the app's `default_permission`; else `ask`. A user may tighten but not loosen an app's `ask`.

- `allow` runs the call.
- `deny` fails it as a tool error the model reads.
- `ask` stores the call as an approval and answers the model that it waits, as ticket *id*, and asks it not to repeat the call. The app's backend receives `approval.requested`. The owner decides with `DecideApproval`, or the backend with `DecideAppApproval`. An organization's installs are decided by its owners and admins. Approving runs the call at once, as the agent, and stores the result, even when the decider gives up or its deadline passes first. A run still `running` ten minutes after its approval, such as one a stopped replica left, fails, and the backend hears `approval.decided`. The agent calling again with the same arguments within `approvals.reuse` gets that result without a second run. Undecided approvals expire after `approvals.ttl`. The same call arriving twice at once opens one approval.

## The page bridge

A page is opened with `PluginService.OpenPage(install_id, page_id)`, which answers the page's `url`, a bridge `token`, the `bridge_url` and when the token expires. The host app loads the URL in a webview or in an `<iframe sandbox="allow-scripts allow-forms allow-popups">`. The page includes `_berth/bridge.js` (or `_magpie/bridge.js`) and talks to the host in JSON messages:

```
page -> host   {"berth": 1, "id": 7, "method": "hello", "params": ...}
host -> page   {"berth": 1, "id": 7, "result": ...}   or   {"berth": 1, "id": 7, "error": "message"}
host -> page   {"berth": 1, "event": "theme" | "visibility" | "token" | "action", "data": ...}
```

Transport: when the page's window has `BerthHost.postMessage` (a Flutter `JavaScriptChannel` named `BerthHost`), the page sends `JSON.stringify(message)` through it, and the host answers by running `window.berthReceive(message)` (an object or a JSON string). Otherwise the page uses `parent.postMessage(message, "*")`, and the host answers with `postMessage` to the frame. A frame host must check that `event.source` is the frame's window. The page accepts only messages from its parent.

Methods the host must answer:

| Method | Params | Result |
|---|---|---|
| `hello` | none | `{token, bridge_url, permissions, context, theme, visible}`: `token` and `bridge_url` from `OpenPage`; `permissions`, the version's declared reads; `context`, anything the app says of where the page is; `theme` as below; `visible`, a boolean |
| `read` | `{name, params}` | the data of a read the plugin declared in `permissions`, which the host fetches from the app as the user; the host refuses undeclared reads |
| `action` | `{name, params}` | the result of an app action, such as navigating; the host decides which it offers |

Notices the page sends, with no `id` and no answer: `size {height}` (the content's height in CSS pixels, for hosts that size the view), and `error {message}` (uncaught errors, for logs).

Events the host sends: `theme` (data as in `hello`), `visibility {visible}`, `token {token}` (a fresh token before the old one expires; call `OpenPage` again), and `action` (data the page's `onAction` handler receives).

`theme` is `{dark: bool, lang: "en", tokens: {bg, fg, ...}}`. The bridge sets `data-theme` and `lang` on the root element, and each token as CSS variables `--berth-<name>` and `--magpie-<name>`.

The page calls berth directly with the token: `GET` and `PUT {bridge_url}/options` (the install's options, `{"values": {...}}`) and `POST {bridge_url}/tools/{tool}:call` with `{"arguments": {...}}`, answering `{text, isError, structured, resultJson}`. These calls run as the user who opened the page, with the install's permissions: a tool set to `ask` fails with `BERTH_NEEDS_APPROVAL`, since a page has its user at hand and asks itself. Bridge routes answer CORS requests from any origin without credentials. The page API is:

```js
await berth.ready                 // the theme, once the host answered hello
berth.theme; berth.onTheme(fn)
berth.context; berth.visible; berth.onVisibility(fn); berth.onAction(fn)
await berth.options.get(); await berth.options.set(values)
await berth.tools.call(name, args)   // {text, isError, structured, result}
await berth.read(name, params)
await berth.action(name, params)
```

Errors reject with `Error(detail)`, with `code` (the `BERTH_` reason) and `status`.

A remote plugin's page is its own `url`. berth hands it the same token, and the same bridge applies if it loads the script from berth's pages origin.

## Events

berth sends **notices** to an app's backend at `apps[].webhook.url`, as [Standard Webhooks](https://www.standardwebhooks.com) signed with `apps[].webhook.secrets`, when `apps[].webhook.enabled` is true; a webhook not enabled gets nothing and its URL and secrets are not checked. Notices are enqueued in the transaction of the change: `install.created`, `install.changed`, `install.removed`, `approval.requested` and `approval.decided`. The body is `{"type", "data"}`. The types are in the dependency-free module [`github.com/luminyra/berth/event`](event), and [`sdk`](sdk) has a handler that verifies and decodes them.

The backend publishes **app events** with `AdminService.PublishEvent` (`type`, `user_ids`, `organization_id`, `data_json`). berth queues one webhook per enabled install of those users or that organization whose remote plugin's `hooks.events` take the type (exactly, or by a prefix ending in `*`), signed with the plugin's hook secret. The body is `event.AppEvent`.

Deferred: events for hosted plugins (they would need a running cell per event), delivery over NATS, and usage metering.

## API

Three services, over gRPC and HTTP/JSON ([api/proto](api/proto)). HTTP errors are RFC 9457 problems, and field names are camelCase.

**PluginService**, for an app's users (ward token). Machines may call it, but not install, change, decide or open pages.

| RPC | HTTP |
|---|---|
| ListPlugins, GetPlugin | `GET /v1/plugins`, `GET /v1/plugins/{plugin_id}` |
| ListInstalls, InstallPlugin | `GET /v1/installs`, `POST /v1/installs` |
| UpdateInstall, UninstallPlugin | `PATCH /v1/installs/{install_id}` (with `revision`), `DELETE /v1/installs/{install_id}` |
| SetCredential, DeleteCredential | `PUT`, `DELETE /v1/installs/{install_id}/credentials/{name}` |
| StartAuthorization | `POST /v1/installs/{install_id}:authorize` with `return_url`, which must have the scheme and host of one of the app's `return_urls`, no user info, and a path under its path (at a `/` boundary); the browser comes back with `berth_install` and `berth_auth=ok\|denied\|expired\|failed` |
| ListInstallTools | `GET /v1/installs/{install_id}/tools`, with each tool's effective permission |
| ListApprovals, DecideApproval | `GET /v1/approvals`, `POST /v1/approvals/{approval_id}:decide` |
| OpenPage | `POST /v1/installs/{install_id}/pages/{page_id}:open` |

**BridgeService**, for pages (bridge token): `GET`/`PUT /v1/bridge/options` and `POST /v1/bridge/tools/{tool}:call`.

**AdminService**: the market, for operator keys (`berth admin-key -operator`): `AddSource`, `ListSources`, `RemoveSource`, `SyncSource`, `ImportPackage`, `AddRemotePlugin`, `ListVersions`, `ReviewVersion` and `ListCatalog`. The app, for its admin keys: `SetAppPlugin`, `ListAppPlugins`, `ListAppApprovals`, `DecideAppApproval`, `PublishEvent` and `ListAudit`.

OAuth callbacks arrive at `GET /oauth/callback`. Pages are served at `GET /v/{plugin}/{version}/{path}` on the pages listener.

## Errors

| Reason | Status | Meaning |
|---|---|---|
| `BERTH_NOT_FOUND` | 404 | no such plugin, install or approval for the caller |
| `BERTH_NOT_ALLOWED` | 403 | the app does not offer the plugin |
| `BERTH_FORBIDDEN` | 403 | the caller may not do that |
| `BERTH_INVALID_ARGUMENT`, `BERTH_MANIFEST`, `BERTH_INTEGRITY` | 400 | a bad request, manifest or tarball |
| `BERTH_CONFLICT`, `WRIT_CONFLICT` | 409 | changed since read: read it again |
| `BERTH_NOT_REVIEWED`, `BERTH_DISABLED`, `BERTH_CREDENTIALS_REQUIRED`, `BERTH_AUTHORIZATION`, `BERTH_ALREADY_DECIDED`, `BERTH_NEEDS_APPROVAL` | 400 | a precondition is not met |
| `BERTH_DENIED` | 403 | the tool is denied |
| `BERTH_RATE_LIMITED` | 429 | too many calls |
| `BERTH_UNAVAILABLE` | 503 | the plugin's server or cell cannot be reached |
| `BERTH_UNSUPPORTED` | 501 | this deployment runs no such plugins |

## Security

- **Secrets.** Credentials, OAuth tokens and hook secrets are sealed with [seal/safe](https://github.com/luminyra/seal) under `secrets.keyring`, bound to the install and name. They are opened only to make a call. API responses list credential names, never values. Admin and operator keys are kept as hashes.
- **Outbound requests.** Every request berth makes for plugins (registries, tarballs, remote servers, sign-ins, webhooks) goes through a [trans](https://github.com/luminyra/trans) guard that refuses loopback, private and link-local addresses, unless `network.allow` lists the prefix. Webhooks and calls to remote servers follow no redirects, which would carry a signed payload or a credential header elsewhere.
- **Hosted cells.** Each install runs in a cell of its own, keyed by the install and a stamp of its version, integrity, revision and credentials, so a change starts a fresh cell. A cell is never shared between tenants: an install is one user's or one organization's. This trades start-up time and memory for isolation. A per-tenant cell would mix plugins of different authors in one process, and a per-plugin cell would mix tenants' credentials. Idle cells are reaped after `hosted.idle`, and at most `hosted.max_cells` run. A replaced, reaped or evicted cell closes once the calls using it end.
  - `runtime = "isle"`: each cell is an [isle](https://github.com/luminyra/isle) sandbox (OpenSandbox) running `deploy/host.Dockerfile`'s image, Bun and the host alone. berth requires the provider to restrict the network (`hosted.isle.network = "restricted"`) and refuses to start a cell otherwise. Each call runs `bun host.mjs job <cell_url>/jobs/<ticket> <ticket>`. The host fetches its package, credentials and arguments from berth's cell API with a one-time ticket valid for two minutes, so no secret is in the image, the sandbox's labels or the command line. Sandboxes carry the label `isle-owner=berth`, so other applications, such as atoll, can share the server; clean up by that label. The ticket in the path is the only credential. The cell API must be reachable from sandboxes and not from clients. It is served on the internal listener, beside `/metrics` and the probes, unless `hosted.isle.cell_addr` gives it a listener of its own, which keeps the metrics out of the sandboxes' reach.
  - `runtime = "process"`: a local Bun process per install, with a stripped environment (only its credentials, `HOME`, `TMPDIR` and `PATH`) and its own working directory. It is **not a sandbox**: it shares the host's file system, network and kernel. Use it for development and for plugins the operator trusts.
  - The host's `fetch` allowlist is a guard against mistakes, not a security boundary. Egress is enforced by the sandbox's network policy.
- **Pages** come from their own origin, and each version's directory sits under a CSP of `sandbox allow-scripts allow-forms allow-popups` (an opaque origin with no cookies or storage shared with berth), `default-src 'none'`, scripts and styles from the version's directory only, `connect-src` limited to `<api>/v1/bridge/`, and `frame-ancestors` limited to the apps' `frame_ancestors`. A bridge token is an HS256 JWT of scope `berth.bridge`, valid for `pages.token_ttl`, naming one install, page and user. It reaches only the bridge routes.
- **Agents** act for their owner and no further: they cannot install, change installs, decide approvals or open pages.
- **Webhooks** are signed. A remote plugin's hook secret must be a `whsec_` secret of at least 24 bytes.

## Configuration

berth reads a TOML file (`-config` or `BERTH_CONFIG`), then `BERTH_` variables. [deploy/berth.toml](deploy/berth.toml) documents every section; `berth -h` lists the variables, and `berth check` validates a file. Changes take effect after a restart.

| Section | What |
|---|---|
| `[[apps]]` | `id`, `plugins` (`open`/`closed`), `default_permission`, `return_urls`, `frame_ancestors`, `admin_keys`, `webhook`, `secret_key` |
| `operators` | operator key records |
| `[auth]` | ward's `issuer`, `jwks_url`, `gateway_secrets` |
| `[ward]` | ward's gRPC `address`, to find machines' owners |
| `[http]`, `[grpc]`, `[internal]`, `[pages]` | listeners and public URLs; the pages' origin must differ from the API's |
| `[secrets]` | `keyring` and `bridge_key` |
| `[storage]` | `bucket` (silo) or `dir` |
| `[hosted]` | `runtime` (`off`, `process`, `isle`), `max_cells`, `idle`, `[hosted.isle]` (with `cell_url` and the optional `cell_addr`) |
| `[network]` | `allow`: private prefixes berth may reach |
| `[limits]`, `[approvals]`, `[market]` | rates, approval lifetimes, sync interval and package size |

## Limitations

- Isle cells are tested against a local stand-in for isle's provider. They have not run on OpenSandbox, and egress restriction depends on a provider that reports `restricted` networking, which isle's OpenSandbox adapter does not: until it does, `isle` cells start only with `network = "-"` and a network restricted another way.
- Hosted plugins receive no app events, and their pages run no server-side code of their own beyond their tools.
- Rate limits and hosted cells are per replica.
- The OAuth sign-in is tested against a stand-in authorization server, not real providers.

## Development

```sh
make test         # unit tests
make integration  # integration and end-to-end tests on a disposable PostgreSQL; needs Docker and Bun
make check        # formatting, vet, tests and coverage
make generate     # regenerate api/gen from api/proto (needs buf)
```

The end-to-end tests ([test/e2e](test/e2e)) run berth in process with a fake ward. They import magpie-community's calc as a hosted plugin (local Bun processes) and a dock MCP server as a remote one. A ward machine calls both through `/mcp` and `/mcp/plugins/demo`, and an approval is driven to completion. They also cover a page and its bridge, a registry sync with a forged tarball, app events to a plugin's hook, and an OAuth 2.1 sign-in.

## License

MIT. [testdata/calc](testdata/calc) is magpie-community's, under its MIT license. The hosted host follows magpie's, MIT, Copyright (c) 2026 yetone.
