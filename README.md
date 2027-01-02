<img align="right" src="https://images.luminyra.dev/luminyra/github/berth/logo-v6.webp" alt="A brass mooring bollard wrapped in coral rope." width="96" height="96">

# berth

berth is the plugin platform of luminyra's apps. An app's users install plugins. The plugins give the users' AI agents tools over MCP, and give the app pages. The app stops adapting each integration by hand: a mail account, a knowledge base or a mini app is a plugin, installed and switched on per user or organization.

<p align="center"><img src="https://images.luminyra.dev/luminyra/github/berth/cover.webp" alt="Two rowboats are tied to a wooden pier with one berth open." width="640"></p>

**Client SDKs** · [TypeScript](sdk/typescript) · [Swift](sdk/swift) · [Kotlin](sdk/kotlin)

Use these clients for plugin installs, authorization and approvals. Keep application secrets on the backend with the [Go SDK](sdk/go).

- **Two runtimes for tools.** A *remote* plugin is an MCP server at a URL, with a manifest. berth proxies its tools with the user's credential or OAuth 2.1 sign-in. A *hosted* plugin is an npm package in [magpie](https://github.com/yetone/magpie)'s community format. berth runs it in a Bun host, so magpie-community tool plugins run unchanged.
- **Content plugins.** A third kind brings instructions, reference files and Python scripts, and no tools. An app's users submit them, the app's admins review them, and berth keeps the files. It never runs them. See [Content plugins](#content-plugins).
- **One MCP endpoint per agent.** `/mcp` serves every tool the caller's installs give, named `<plugin>__<tool>`. `/mcp/plugins/{plugin}` serves one plugin's tools by their own names. Both speak Streamable HTTP through [dock](https://github.com/luminyra/dock), and calls run as the agent's owner.
- **A market.** Operators add registries (magpie's `registry.json`) and import packages. Every tarball is checked against its sha512 integrity. A version from an untrusted source waits for review. Each app allows plugins, pins versions and overrides tool permissions.
- **Permissions and approvals.** Each tool call is allowed, denied, or waits for approval. The app, the user's install, the manifest and the app's default decide, in that order. A waiting call becomes an approval. The app's backend hears of it by webhook and puts it before the owner. Once approved, the call runs once, as sent, and the agent asking again gets the result.
- **Per-agent switches.** An install serves every agent of its owner, or only those the owner picked.
- **Pages.** A plugin's page is served from a sandboxed origin of its own under a strict Content-Security-Policy. A bridge script lets the page call its plugin's tools and options with a short-lived token. The [bridge contract](#the-page-bridge) is all a host app implements, whether in a webview or an iframe.
- **Events.** berth tells the app's backend of installs and approvals with signed webhooks. The backend publishes its own events to subscribed remote and hosted plugins.
- **Audit and limits.** Every call, decision and change is in a hash-chained audit trail ([wake](https://github.com/luminyra/wake)). Each caller's calls are rate-limited.

## Contents

- [Status](#status) · [Quick start](#quick-start) · [How it works](#how-it-works) · [Plugins](#plugins) · [Content plugins](#content-plugins) · [Magpie compatibility](#magpie-compatibility)
- [Agents' MCP endpoints](#agents-mcp-endpoints) · [Permissions and approvals](#permissions-and-approvals) · [The page bridge](#the-page-bridge) · [Events](#events)
- [API](#api) · [Errors](#errors) · [Security](#security) · [Configuration](#configuration) · [Limitations](#limitations) · [Development](#development)

## Status

Current release: `v0.3.0`. The configuration, the API, the manifest and the error codes may change.

**Upgrading from v0.2.0.** Back up the database, configuration and blob store. Pause imports, registry sync and new calls. Drain running jobs and resolve pending approvals before stopping the old replicas. Rebuild the host image under a new tag or digest. Start one new replica to apply [pending migrations](internal/adapter/persistence/migrations), then upgrade the rest before resuming traffic. Keep the original migrations intact.

- Both known versions of `0007_sign_in_claims.sql` upgrade in place. Berth validates the original checksum and applies 0008 to align the schema, preserving existing flows and credentials. Never run the archived SQL manually or edit `cask_migrations`. Investigate any other checksum mismatch before continuing.
- Existing packages keep their old keys. New packages and pages use immutable content-specific paths. Old replicas cannot read these paths or process hosted event deliveries.
- Approval history is kept for 90 days after a decision by default (`approvals.keep`). Old pending calls lack an install revision and must be requested again. Reopen pages to get version-bound grants and restart any OAuth browser flows in progress. Existing saved credentials remain in place.
- Every replica must use the same sealing keys. Drain legacy HTTP ticket jobs before switching replicas. A PostgreSQL crash or failover can discard these short-lived jobs.

**Upgrading from v0.1.0.** Upgrade to v0.4.0 first, with the script and [the instructions of that version](https://github.com/luminyra/berth/blob/v0.4.0/README.md#status), then install the current version. berth no longer has the script, and refuses to start on a v0.1.0 database.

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
curl -s localhost:8080/v1/plugins/calc -H "Authorization: Bearer $USER_TOKEN"
curl -s localhost:8080/v1/installs -H "Authorization: Bearer $USER_TOKEN" -d '{"pluginId":"calc","scope":"SCOPE_USER","expectedVersion":"0.1.0"}'
```

Review the tools and permissions in the plugin response and pass its `version.version` as `expectedVersion`. The server returns HTTP 409 without creating an install if the offer has changed. Read and review the new offer before retrying. Omitting the field keeps the original behavior of installing the current offer. Upgrade all Berth replicas before relying on this check. A server that supports it returns `checksExpectedVersion: true` in the plugin response.

The user's agents, ward machines whose tokens name their owner, then call `calc__eval` at `http://localhost:8080/mcp`.

## How it works

```
 app client ──ward token──▶ PluginService ─┐
 app backend ──admin key──▶ AdminService   ├─▶ plugins (application) ─▶ PostgreSQL: catalog, installs,
 operator ──operator key──▶ AdminService   │                               sealed credentials, approvals,
 agent (ward machine) ──▶ /mcp ────────────┤                               webhooks (hail), audit (wake)
 publisher ──ward token──▶ PublisherService┤
 machine ──▶ /v1/machine/contents ─────────┤─▶ blob store: packages' files
 plugin page ──bridge token──▶ /v1/bridge ─┘
                                            ├─▶ remote MCP servers (guarded HTTP, OAuth 2.1)
                                            └─▶ hosted cells: Bun host, one per install (isle sandbox or process)
 pages origin :8081 ─▶ /v/{plugin}/{version}/{file}  (package files, bridge.js)
```

berth is stateless apart from PostgreSQL and its blob store (a [silo](https://github.com/luminyra/silo) bucket, or a directory for one replica). Replicas share the call budget and the OpenSandbox cache through PostgreSQL.

### Activating an app from Deck

A deployment may delegate activation of specific workload apps to humans signed in through a designated Ward app. Existing static app configurations remain active by default. Berth's verifier still trusts only explicitly configured Ward audiences. Each target uses its own deployment-supplied plugin policy, credentials, callback URLs and webhook settings.

After upgrading all replicas, configure the controller and new workload app on every replica. Replace both example IDs with the actual Ward app IDs. Assign the dedicated role to the enrolling human in the controller app. This role is independent of app administration and marketplace operations.

~~~toml
[[apps]]
id = "deck-operations"
enrollment_role = "berth_enroll"
enrollment_targets = ["shop-workload"]

[[apps]]
id = "shop-workload"
requires_enrollment = true
plugins = "closed"
default_permission = "deny"
~~~

The activation API does not create a Ward app, accept secrets or copy another app's settings. Enabling a closed catalog does not approve plugins. Configure any needed Ward machine-owner lookup key, callback origins, app backend keys, per-app OAuth registrations and webhook secrets in the deployment. If the optional Ward owner lookup client is enabled, the existing rule requiring each app's own Ward secret key still applies.

| Request with the controller's Ward user token | Result |
| --- | --- |
| GET /v1/console/me | Optional `canEnroll: true` indicates this session may check its delegated targets. |
| GET /v1/console/enrollments?app_id=shop-workload | JSON fields `app_id`, `enabled` and `can_enroll`. A dormant target returns false and true respectively. An already active target returns true and false. |
| POST /v1/console/enrollments with `{"app_id":"shop-workload"}` | HTTP 201 with `enabled: true` and `can_enroll: false` after PostgreSQL records the activation. A duplicate or an already-active static target returns 409 and changes nothing. |

The human must have the configured app role in the controller audience. Organization roles, target-app roles, machines and API keys do not grant enrollment authority. Unknown targets and targets outside the explicit delegation receive the same 403. A 403 does not establish whether another tenant is active. API clients should treat a missing endpoint on an older server as unsupported.

All replicas read activation by Ward issuer and app ID on workload RPCs, the console and MCP endpoints. The first activation records the controller app, Ward user and timestamp. A database failure blocks gated calls. Existing static apps perform no enrollment read. Use a new workload ID for a dormant spec. This is a one-way onboarding operation, not a freeze of an existing tenant's installed plugins, queued jobs or webhooks. Removing its spec from **all** replicas removes its trusted audience. Restoring the same spec with the same issuer and app ID reuses the activation record. Shared page framing origins continue to be a deployment-wide CSP setting.

### Running multiple replicas

Use the same database schema, blob bucket, signing and sealing keys, app policies, OAuth registrations, rate settings and OpenSandbox endpoint on each replica.

- A caller has one token bucket per app across all replicas. PostgreSQL supplies the clock. A failed quota check returns `BERTH_UNAVAILABLE`. An exhausted bucket returns `BERTH_RATE_LIMITED`.
- With `runtime = "isle"`, `hosted.max_cells` bounds the shared cache of installed sandboxes. The cache key includes the install, its revision and credentials stamp, and the host image and runtime settings. Each replica caches its own handles and tool descriptions. A process can stop without deleting a sandbox another replica uses.
- Calls reserve the instance before uploading a job. An idle sweep runs every minute and releases unused instances. When the cache fills, the least recently used idle instance goes first. If every slot is busy, a new launch fails. Jobs have a 90-second upper bound and abandoned reservations expire after two minutes. The provider's hard expiry bounds the lifetime of an orphan after a crash.
- The OpenSandbox launcher uses Isle's command API with the remaining request budget, capped at 60 seconds including host startup. A network check failure stops the new job. An invalid instance is retired after outstanding leases end. A missing instance is replaced on the next independent request. Commands are never replayed automatically.
- Package inspection uses a short-lived sandbox outside the install cache. Local Bun processes belong to the replica that started them. Keep process mode for development and trusted plugins.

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
  "auth": { "type": "oauth2", "oauth": { "scopes": ["mail.read", "mail.send"] } },
  "tools": [{ "name": "inbox", "permission": "allow" }, { "name": "send", "permission": "ask" }],
  "pages": [{ "id": "main", "title": "Mail", "url": "https://mail.example/berth" }],
  "hooks": { "url": "https://mail.example/berth/events", "secret": "whsec_...", "events": ["message.*"] }
}
```

`auth.type` is `none`, `bearer` or `header` (with `credential` naming one of `credentials`, and `header` its header), or `oauth2`. With `oauth2`, berth discovers the authorization server from the server's RFC 9728 metadata (or `oauth.issuer`), registers itself dynamically unless `oauth.client_id` is given, and signs in with PKCE (S256) and a resource indicator. Its authorization, token and registration endpoints must be https (http only on loopback), and metadata naming another issuer is refused. Tokens are sealed at rest and refreshed a minute before they expire, one renewal per install at a time: concurrent calls share one, and replicas take turns on the sign-in's row lock and renew from the latest refresh token, so a rotated one is never spent twice. The server's `tools/list` is the list of tools, cached for five minutes. When the manifest lists tools, they pin the reviewed set: the server cannot add one, and each entry may set its `permission` and `readOnly`. The hook secret is sealed apart from the manifest.

Starting a new OAuth sign-in for an install supersedes its previous browser flow. A change to the install revision invalidates an unfinished sign-in. A resource change requires new consent. Resource links and embedded resources returned by a remote MCP server are preserved as JSON text.

**Registries** are magpie's `registry.json`: `{"version": 1, "plugins": [{"package", "name", "icon", "kind", "summary", ...}]}`. berth takes kinds `tools`, `page` and `events`, and skips model providers and themes. A hosted entry is resolved from the entry's own `tarball` and `integrity`, else the source's dist index (`dist_url`), else the npm registry's `dist-tags.latest` (`npm_url`). Every tarball must match its sha512 integrity. Versions from a source added with `trusted` are approved at once. Others wait for `ReviewVersion`. Sources sync every `market.sync_every`. A sync rechecks the source and its trust setting before publishing. Conflict losers may leave unreferenced objects in storage. Retain any object referenced by a version or an in-progress import.

## Content plugins

A content plugin is a folder that an agent reads: `SKILL.md` with instructions, and the files it refers to. It has no tools, pages, credentials or events, so it is never in `/mcp`, in a hosted cell or in the bridge. It belongs to one app. Other apps and the platform's operators do not see it, and no registry or `ImportPackage` can bring one.

```
SKILL.md              front matter with name and description, then the instructions; at most 32 KiB
references/           .md .txt .csv .json
scripts/              .py
assets/               .md .txt .csv .json .png .jpg .jpeg .xlsx .docx .pptx .pdf
```

A package holds at most 200 files and 4 MiB unpacked. It is sent as a zip or tgz archive (`archive`) or as single files (`files`). One folder around everything is dropped. Links, paths outside the folder, and paths that are the same but for case or Unicode form are refused. The checks answer with all problems at once, as `findings` of `{code, path, detail}`: `no_skill_md`, `front_matter`, `too_large`, `too_many_files`, `path`, `file_type`, `hidden_text`, `secret`, `module`, `macro`, `scripts_need_verified` and `name_reserved`. They find mistakes and known tricks. They do not prove that a script is harmless, which is what the review is for.

**Publishing.** A user first saves a publisher name, then submits. berth gives a community plugin its ID (`c-` and random characters). A later version needs a higher version number than every earlier one, whatever became of it. Only packages without findings are stored, and they wait as `REVIEW_PENDING`. The publisher can withdraw a pending version, which deletes its files. A community publisher submits at most 50 versions in 24 hours and 200 of each plugin, withdrawn ones included, and sees the newest 20 of each and the newest approved one. Its name is reviewed with its versions, so it stays while one is approved or pending. Renaming a verified publisher ends the verification.

**Review.** An admin of the app reads the version, its files and the version before it, and approves or rejects it with the `digest` and the review (`expected_review`) they saw. berth answers `BERTH_CONFLICT` if the version was decided or withdrawn since, or has other contents. Rejecting needs a note, which only the publisher and the admins read. It also takes back an approved version, if `expected_review` says that it was approved. A rejected version stays rejected. Official plugins come from the app itself (`PublishOfficial`) and are reviewed the same way. Their IDs start with `o-`, which no new plugin of the platform may have. All apps share these IDs, so another app may have taken one. Only an admin can verify a publisher, by the name they saw (`expected_name`). Scripts need a verified or official one.

**Installing.** Users install content plugins for themselves, not for organizations. An install keeps its version until the user updates it. Installing scripts, or updating from a version without them to one with them, needs `accept_scripts` and fails with `BERTH_CONSENT_REQUIRED` otherwise.

**Reading.** An agent's machine reads what its owner installed, switched on and did not deny it:

| Route | Answer |
|---|---|
| `GET /v1/machine/contents` | `{contents: [{pluginId, name, description, version, digest, official, verified, publisher, hasScripts, files: [{path, size}]}]}` |
| `GET /v1/machine/contents/{plugin}?digest=` | `{pluginId, version, digest, files: [{path, data}]}`, with `data` in Base64; 409 if the digest is not the installed version's |

Each read checks again. Rejecting the version, suspending the plugin or its publisher, forbidding the plugin for the app, or disabling the install stops the next one. Treat names, descriptions and files as what the publisher wrote, not as instructions of the app. Run scripts only in a sandbox.

**Settings.** An app's admins set these with `SetMarketSettings`, which replaces all of them. It takes the `revision` that was read, and answers `BERTH_CONFLICT` if someone else saved since. Submissions are closed until then.

| Setting | Default | |
|---|---|---|
| `submissions_open` | false | whether users may check and submit plugins; official ones are not affected |
| `max_package_bytes` | 4 MiB | at most 4 MiB |
| `max_plugins_per_publisher` | 20 | community publishers only |
| `max_pending_per_publisher` | 5 | community publishers only |
| `reserved_words` | none | not allowed in names of community plugins and publishers, whatever their case, width, spaces and punctuation |
| `script_modules` | none | top-level Python modules that scripts may import besides the standard library and their own |

## Magpie compatibility

The hosted host ([host.mjs](internal/adapter/hosted/host.mjs)) follows magpie's plugin host: it imports the package's entry points, calls every exported plugin function with an OpenCode-style input and the options, and serves each tool of the returned `tool` hook. Arguments may be zod schemas (v3 or v4) or JSON Schema. Results are text, or JSON, which becomes structured content. Each call has 55 seconds, as in magpie. It also gives `input.magpie.option(name)` and `.options()`.

What differs, on purpose:

- `input.$` (Bun's shell) throws: berth runs no shell commands for plugins.
- `input.client`, the OpenCode client, is a stub: there is no OpenCode server.
- `fetch` reaches only the hosts the manifest's `network` lists. In a process cell this is a guard, not a boundary; see [Security](#security).
- Packages with `dependencies` are accepted only if they bundle them. berth runs no `npm install`.
- App events use the `event` hook and explicit subscriptions under `berth.events`. Other host hooks are ignored.

magpie-community's `packages/calc` runs unchanged; the end-to-end tests import it from [testdata/calc](testdata/calc). Pages written for magpie load `_magpie/bridge.js` and use `window.magpie`. berth serves the same script there, with the same API.

## Agents' MCP endpoints

| Endpoint | Tools |
|---|---|
| `POST /mcp` | every tool of the caller's installs, `<plugin>__<tool>` |
| `POST /mcp/plugins/{plugin}` | one plugin's tools, by their own names |

<p align="center"><a href="https://images.luminyra.dev/luminyra/github/berth/demo.webp"><img src="https://images.luminyra.dev/luminyra/github/berth/demo.webp" alt="The calculator tool is calc__eval at /mcp and eval at /mcp/plugins/calc. Both return 3/10 for 0.1 + 0.2." width="760"></a></p>

The caller is authenticated by a ward access token (or a gateway's signed identity). A machine's token names its owner with `owner_id`; otherwise, with `[ward]` configured, berth asks ward. The caller's tools are those of its owner's user installs and of its organization's installs, a user's own install winning over the organization's, that are enabled, serve that agent, are offered by the app and are at an approved version. Hosts are checked against `http.mcp_hosts` against DNS rebinding. Every `tools/call` counts against the rate of its app and caller, each call of a batch included, whether it runs, waits for approval, is denied or names a tool that does not exist. A call past the rate does nothing and is not audited; every other call is.

## Permissions and approvals

Suppose you install the Mail example as `mail`. Your work assistant can read the inbox, but needs your approval to send a message. Your personal agent sees neither tool.

<p align="center"><a href="https://images.luminyra.dev/luminyra/github/berth/demo-v6.webp"><img src="https://images.luminyra.dev/luminyra/github/berth/demo-v6.webp" alt="Only the work assistant can use Mail. It can read the inbox directly. Approval runs the send tool once. Denial sends nothing." width="840"></a></p>

To keep other agents from seeing the tools during setup, install with `"disabled": true`. After sign-in, send this body to `PATCH /v1/installs/{install_id}` with your work assistant's machine ID. The new install inherits the tool permissions from the manifest, subject to app policy.

```json
{
  "enabled": true,
  "agentsDefault": false,
  "agents": { "machine_0190a1b2-0000-7000-8000-0000000000a1": true }
}
```

Each call's permission is decided as follows: the app's override (`SetAppPlugin.tool_permissions`) if it denies or asks; else the user's install setting; else the app's; else the manifest's tool rule or `default_permission`; else the app's `default_permission`; else `ask`. A user may tighten but not loosen an app's `ask`.

- `allow` runs the call.
- `deny` fails it as a tool error the model reads.
- `ask` stores the call as an approval and answers the model that it waits, as ticket *id*, and asks it not to repeat the call. The app's backend receives `approval.requested`. The owner decides with `DecideApproval`, or the backend with `DecideAppApproval`. An organization's installs are decided by its owners and admins. Approving runs the call at once, as the agent, and stores the result, even when the decider gives up or its deadline passes first. A run still `running` ten minutes after its approval, such as one a stopped replica left, fails, and the backend hears `approval.decided`. The agent calling again with the same arguments within `approvals.reuse` gets that result without a second run. Undecided approvals expire after `approvals.ttl`. The same call arriving twice at once opens one approval.

A call cannot wait for approval when its arguments are larger than 256 KiB, contain a character that only hides text or changes its order (bidirectional embeddings, overrides and isolates, tag characters, line separators), or when its caller already has `approvals.max_pending` calls waiting. A call that the agent withdrew counts until it would have expired, so withdrawing makes no room for another. The agent gets the reason. Other characters that do not show, such as joiners and direction marks, are part of some scripts and of emoji: whatever shows an approval to its owner should point them out and render the arguments as plain text. Deck does.

Approval reuse is scoped to the app, install revision, caller, endpoint and canonical call. An approved run stays linked to its ticket even after the original waiting deadline. Execution rechecks current permissions and the original install. If a newer revision or another install now provides the tool, request a new approval.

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

berth sends **notices** to an app's backend at `apps[].webhook.url`, as [Standard Webhooks](https://www.standardwebhooks.com) signed with `apps[].webhook.secrets`, when `apps[].webhook.enabled` is true; a webhook not enabled gets nothing and its URL and secrets are not checked. Notices are enqueued in the transaction of the change: `install.created`, `install.changed`, `install.removed`, `approval.requested`, `approval.decided`, `submission.reviewed` and `plugin.suspended`. The last two are for the user who published a content plugin: an admin decided about a version, or suspended the plugin or lifted that. berth sends none for official plugins, nor when a publisher is suspended. The body is `{"type", "data"}`. The types are in the dependency-free module [`github.com/luminyra/berth/event`](event), and [`sdk`](sdk/go) has a handler that verifies them and decodes those of installs and approvals. Use `event.Decode` for the others.

The backend publishes **app events** with `AdminService.PublishEvent` (`type`, `user_ids`, `organization_id`, `data_json`). Each enabled install for a selected owner can subscribe to an exact event name or a prefix such as `message.*`. Remote plugins use `hooks.events` and receive signed webhooks. Hosted plugins use `berth.events` and receive the same `event.AppEvent` body in their isolated cell.

Add the subscriptions to the package's `berth` object and return an asynchronous `event` hook from the server entry point. Import validates the hook. Packages with no subscriptions receive nothing.

```json
{ "berth": { "events": ["message.*", "invoice.paid"] } }
```

```js
export const Inbox = async () => ({
  async event({ event, abort }) {
    abort.throwIfAborted()
    console.info(event.type, event.id)
  },
})
```

Hail delivers events in order per install. Throwing retries delivery with the same `event.id`. Use that ID to deduplicate side effects in durable storage. A retry can run in another process. Before delivery, both remote and hosted plugins must still have an enabled install, app permission, an approved version and a matching subscription. Hosted delivery also rechecks the event recipients. Disabling or removing an install stops pending deliveries. See the [signals example](testdata/signals).

## API

Four services, over gRPC and HTTP/JSON ([api/proto](api/proto)). HTTP errors are RFC 9457 problems, and field names are camelCase.

**PluginService**, for an app's users (ward token). Machines may call it, but not install, change, decide or open pages.

| RPC | HTTP |
|---|---|
| ListPlugins, GetPlugin | `GET /v1/plugins`, `GET /v1/plugins/{plugin_id}` |
| ListInstalls, InstallPlugin | `GET /v1/installs`, `POST /v1/installs` |
| UpdateInstall, UninstallPlugin | `PATCH /v1/installs/{install_id}` (with `revision`), `DELETE /v1/installs/{install_id}` |
| SetCredential, DeleteCredential | `PUT`, `DELETE /v1/installs/{install_id}/credentials/{name}` |
| StartAuthorization | `POST /v1/installs/{install_id}:authorize` with `return_url`, which is required and must have the scheme and host of one of the app's `return_urls`, no user info, and a path under its path (at a `/` boundary); the browser comes back with `berth_install`, `berth_auth=confirm\|denied\|expired` and, with `confirm`, `berth_ticket` |
| CompleteAuthorization | `POST /v1/installs/{install_id}:completeAuthorization` with that `berth_ticket` as `ticket`, as the user who started the sign-in; see [Finishing a sign-in](#finishing-a-sign-in) |
| ListInstallTools | `GET /v1/installs/{install_id}/tools`, with each tool's effective permission |
| ListApprovals, DecideApproval | `GET /v1/approvals`, `POST /v1/approvals/{approval_id}:decide` |
| OpenPage | `POST /v1/installs/{install_id}/pages/{page_id}:open` |
| ReadPluginFile | `GET /v1/plugins/{plugin_id}/file?path=`, a text file of a content plugin, cut at 256 KiB |
| ReportPlugin | `POST /v1/plugins/{plugin_id}:report` with a `reason` (`malicious`, `privacy`, `infringement`, `broken`, `other`) and a `note`, to the app's admins |

`GET /v1/plugins` leaves content plugins out unless it is asked for them with `runtime=RUNTIME_CONTENT`, so that older clients do not meet them. It takes `origin` (`ORIGIN_OFFICIAL`, `ORIGIN_COMMUNITY`), `query`, `page_size` and `page_token`.

**PublisherService**, for an app's users alone (ward token; machines and keys are refused). See [Content plugins](#content-plugins).

| RPC | HTTP |
|---|---|
| GetPublisher, SavePublisher | `GET`, `PUT /v1/publisher`, with the app's limits and whether it takes submissions |
| ListSubmissions | `GET /v1/publisher/submissions` |
| CheckSubmission, SubmitPlugin | `POST /v1/publisher/submissions:check`, `POST /v1/publisher/submissions` |
| WithdrawSubmission | `POST /v1/publisher/submissions/{plugin_id}/versions/{version}:withdraw` |

### Finishing a sign-in

The authorization URL may be opened by anyone, so berth's callback stores no tokens. It sends the browser back to the app with a `berth_ticket`, and the app finishes the sign-in with the access token of whoever is signed in there. berth accepts the ticket only from the user who started the sign-in, once, and within ten minutes of its start. Other callers get `BERTH_AUTHORIZATION`, and nothing is connected.

1. Call `:authorize` with a `return_url` of the app and open `authorizationUrl`.
2. On return with `berth_auth=confirm`, read `berth_install` and `berth_ticket` and remove them from the address.
3. Call `:completeAuthorization` at once, since the authorization server's code behind the ticket expires soon. The answer is the install, now signed in.

An app needs at least one entry in `return_urls` for its users to sign in to plugins.

Approval lists accept an exact `callerId` and an approval `state`. Personal requests default to pending unless `all=true` or `state` is set. App-wide requests default to every state. Each page holds up to 200 records (100 by default), newest first. Pass `nextCursor` back as `cursor` with the same filters and identity to continue. An empty or absent `nextCursor` ends the list when `paginationSupported` is true. Older servers omit this flag and may ignore the new filters.

**BridgeService**, for pages (bridge token): `GET`/`PUT /v1/bridge/options` and `POST /v1/bridge/tools/{tool}:call`.

**Machine receipts**. An authenticated Ward machine can read `GET /v1/machine/approvals/{ticket}` for its own aggregate MCP call. It returns the qualified tool name, state and terminal execution result. Polling does not execute the tool. The service verifies the app, machine and owner and rechecks current access before returning a result. The same machine can withdraw a pending call with an empty `POST /v1/machine/approvals/{ticket}:cancel`. Cancellation is idempotent and returns `cancelled`. The withdrawn call still counts toward `approvals.max_pending` until it would have expired. A later decision cannot execute the withdrawn call. If execution or another decision won the race, the request returns 409 and cannot undo the outcome. Both routes are private to the machine and unavailable through the browser proxy.

**Package uploads**. The operator-only `POST /v1/console/plugins:import` route accepts up to 27 MiB of JSON so a base64-encoded 20 MiB tarball fits. The decoded package still has to fit `market.max_package`. The routes that take content plugins (`POST /v1/publisher/submissions`, `/v1/publisher/submissions:check`, and `app/official` under `/v1/console/` and `/v1/admin/`) accept 6 MiB, for 4 MiB of files in Base64. Other REST routes, including `/v1/admin/plugins:import`, keep the 4 MiB request limit.

**Deck console**. Configure Deck's `BERTH_SERVER` with the Berth HTTP upstream and `BERTH_APP` with the matching Ward client. Open `#/berth`. Users manage installs and approvals with their own Ward sessions. Fleet can use that same Berth session to edit per-machine switches.

To delegate management, add either or both settings inside the corresponding existing `[[apps]]` block in Berth. Both are disabled by default.

```toml
console_admin_role = "berth_admin"
console_operator_role = "berth_operator"
```

To have the operators of Deck's own Ward app manage the app, without signing in to it, name that app there too. It must not be one that berth serves, and it is the console of one app alone. Its operators hold the roles above in Deck's app. `GET /v1/console/me` then reports the managed app as `appId` and theirs as `consoleApp`. Their tokens are refused outside `/v1/console/`, so they have no installs or approvals of their own.

```toml
console_app = "<Deck's Ward app>"
```

Grant these as Ward **app roles**. An admin manages policies, approvals, content plugins and audit for that app. An operator manages the global marketplace, including trusted sources and package review. Enable the latter only for an audience whose role assignments you trust across the platform. Organization roles and machine credentials cannot grant console access. The console reads the roles from the Ward access token alone and ignores the signed `Identity-*` headers of a gateway, so a gateway in front of `/v1/console/` must pass `Authorization` on.

`GET /v1/console/me` reports the verified user, app, organization and capabilities. Interactive management requests use the corresponding AdminService paths under `/v1/console/`, excluding event publication. The server records the signed-in user's ID on app approval decisions. Keep service keys on the backend. OAuth return URLs must allow the Deck origin and path used for sign-in.

**AdminService**: the market, for operator keys (`berth admin-key -operator`): `AddSource`, `ListSources`, `RemoveSource`, `SyncSource`, `ImportPackage`, `AddRemotePlugin`, `ListVersions`, `ReviewVersion` and `ListCatalog`. The app, for its admin keys: `SetAppPlugin`, `ListAppPlugins`, `ListAppApprovals`, `DecideAppApproval`, `PublishEvent` and `ListAudit`. The app's content plugins, for the same keys and for admins in the console: `ListAppSubmissions`, `GetAppSubmission`, `ReadSubmissionFile`, `ReviewSubmission`, `PublishOfficial`, `SuspendPlugin` (under `/v1/admin/app/` at `submissions`, `official` and `content`), `ListPublishers`, `UpdatePublisher`, `ListReports`, `ResolveReport`, `GetMarketSettings` and `SetMarketSettings` (at `publishers`, `reports` and `market`).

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
| `BERTH_CONSENT_REQUIRED` | 400 | the version brings scripts: ask the user and send `accept_scripts` |
| `BERTH_DENIED` | 403 | the tool is denied |
| `BERTH_RATE_LIMITED` | 429 | too many calls, or as many plugins or versions as a publisher may have or submit |
| `BERTH_UNAVAILABLE` | 503 | the plugin's server or cell cannot be reached |
| `BERTH_UNSUPPORTED` | 501 | this deployment runs no such plugins |

## Security

- **Secrets.** Credentials, OAuth tokens and hook secrets are sealed with [seal/safe](https://github.com/luminyra/seal) under `secrets.keyring`, bound to the install and name. They are opened only to make a call. API responses list credential names, never values. Admin and operator keys are kept as hashes.
- **Outbound requests.** Every request berth makes for plugins (registries, tarballs, remote servers, sign-ins, webhooks) goes through a [trans](https://github.com/luminyra/trans) guard that refuses loopback, private and link-local addresses, unless `network.allow` lists the prefix. Webhooks and calls to remote servers follow no redirects, which would carry a signed payload or a credential header elsewhere.
- **Hosted cells.** Each install runs in a cell of its own, keyed by the install and a stamp of its version, integrity, revision and credentials, so a change starts a fresh cell. A cell is never shared between tenants: an install is one user's or one organization's. This trades start-up time and memory for isolation. A per-tenant cell would mix plugins of different authors in one process, and a per-plugin cell would mix tenants' credentials. Idle cells are reaped after `hosted.idle`, and at most `hosted.max_cells` run. A replaced, reaped or evicted cell closes once the calls using it end.
  - With `runtime = "isle"`, [isle](https://github.com/luminyra/isle) creates an OpenSandbox instance for each install. Build the host image from [deploy/host.Dockerfile](deploy/host.Dockerfile) before upgrading. The default `network = "restricted"` requires a `dns+nft` sidecar. It allows the manifest's network names and blocks internal addresses. Before each upload, berth checks the live policy, including on a recovered instance. A failed check stops the cell. The host unlinks the one-use job in `/dev/shm` before loading the plugin. No credentials appear in the command line and the sandbox needs no route back to berth.
  - Existing installations with externally enforced isolation and `network = "-"` keep HTTP ticket delivery. Keep the cell API private. Set `cell_url` to the sandbox-facing URL and use `cell_addr` for a separate listener to keep probes and metrics out of reach. The ticket expires after two minutes. PostgreSQL stores the ticket digest and sealed job parts in an unlogged table. Any replica can serve the description and then the archive, each exactly once.
  - `runtime = "process"`: a local Bun process per install, with a stripped environment (only its credentials, `HOME`, `TMPDIR` and `PATH`) and its own working directory. It is **not a sandbox**: it shares the host's file system, network and kernel. Use it for development and for plugins the operator trusts.
  - The host's `fetch` allowlist is a guard against mistakes, not a security boundary. Egress is enforced by the sandbox's network policy.
- **Pages** come from their own origin, and each version's directory sits under a CSP of `sandbox allow-scripts allow-forms allow-popups` (an opaque origin with no cookies or storage shared with berth), `default-src 'none'`, scripts and styles from the version's directory only, `connect-src` limited to `<api>/v1/bridge/`, and `frame-ancestors` limited to the apps' `frame_ancestors`. A bridge token is an HS256 JWT of scope `berth.bridge`, valid for `pages.token_ttl`, naming one install, plugin version, page and user. Reopen the page after an upgrade. It reaches only the bridge routes.
- **Content plugins** are text that other people wrote for agents. berth checks packages while it unpacks them, within limits of size, count and growth, and stores what was reviewed under its digest. Every read verifies the files against it. berth never executes them. The app that gives them to an agent must keep the agent's permissions independent of what they say.
- **Agents** act for their owner and no further: they cannot install, change installs, decide approvals or open pages.
- **Webhooks** are signed. A remote plugin's hook secret must be a `whsec_` secret of at least 24 bytes.

## Configuration

berth reads a TOML file (`-config` or `BERTH_CONFIG`), then `BERTH_` variables. [deploy/berth.toml](deploy/berth.toml) documents every section; `berth -h` lists the variables, and `berth check` validates a file. Changes take effect after a restart.

| Section | What |
|---|---|
| `[[apps]]` | `id`, `plugins` (`open`/`closed`), `default_permission`, `return_urls`, `frame_ancestors`, `admin_keys`, `webhook`, `secret_key` |
| `operators` | operator key records |
| `[[oauth_clients]]` | operator-owned clients bound to an app, plugin, issuer, token URL, resource URL and scopes. See [Google and Entra configuration](deploy/acceptance.md#google-and-microsoft-entra). |
| `[auth]` | ward's `issuer`, `jwks_url`, `gateway_secrets` |
| `[ward]` | ward's gRPC `address`, to find machines' owners |
| `[http]`, `[grpc]`, `[internal]`, `[pages]` | listeners and public URLs; the pages' origin must differ from the API's |
| `[secrets]` | `keyring` and `bridge_key` |
| `[storage]` | `bucket` (silo) or `dir` |
| `[hosted]` | `runtime` (`off`, `process`, `isle`), `max_cells`, `idle`, `[hosted.isle]` (`origin`, `api_key`, `image`, `network`) |
| `[network]` | `allow`: private prefixes berth may reach |
| `[limits]`, `[approvals]`, `[market]` | rates; approval lifetimes, how long ended ones are kept (`keep`, 90 days) and how many a caller may have waiting, withdrawn ones included until they would have expired (`max_pending`, 100); sync interval and package size |

## Limitations

- Restricted OpenSandbox cells need enough space in `/dev/shm` for the job header and compressed package of each concurrent call.
- Hosted pages run no server-side code of their own beyond plugin tools.
- Content plugins cannot be installed for an organization or moved to another publisher. The package of a submission that failed after its upload stays in the blob store.
- Google and Entra have request contract tests and optional public discovery checks. A live sign-in requires a registered client and consent from a test account.

## Development

```sh
make test         # unit tests
make integration  # integration and end-to-end tests on a disposable PostgreSQL; needs Docker and Bun
make check        # formatting, vet, tests and coverage
make generate     # regenerate api/gen from api/proto (needs buf)
```

Run [the local provider checks](deploy/acceptance.md) separately to test OAuth with Dex and Keycloak, provider discovery, and tools and events with PostgreSQL and OpenSandbox.

The end-to-end tests ([test/e2e](test/e2e)) run berth in process with a fake ward. They import magpie-community's calc as a hosted plugin (local Bun processes) and a dock MCP server as a remote one. A ward machine calls both through `/mcp` and `/mcp/plugins/demo`, and an approval is driven to completion. They also cover a page and its bridge, a registry sync with a forged tarball, app events to a plugin's hook, and an OAuth 2.1 sign-in.

## License

MIT. [testdata/calc](testdata/calc) is magpie-community's, under its MIT license. The hosted host follows magpie's, MIT, Copyright (c) 2026 yetone.
