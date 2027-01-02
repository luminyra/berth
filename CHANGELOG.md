# Changelog

All notable changes to this project are documented in this file. The format
is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and this
project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

### Added

- api: The contract of content plugins, which bring instructions, reference files and scripts instead of tools: `RUNTIME_CONTENT`, their files, publishers and review. `PublisherService` is for users who submit them. `PluginService` gains `ReadPluginFile`, `ReportPlugin`, filters and pages for `ListPlugins`, and `accept_scripts`. `AdminService` gains the submissions, publishers, reports and market settings of an app.
- clients: The TypeScript, Kotlin and Swift clients have `readPluginFile`, `reportPlugin` and the methods of `PublisherService`. Prepares `sdk/typescript` 0.3.0.
- [Content plugins](README.md#content-plugins): users of an app submit them, the app's admins review, suspend and publish them in the console or with an admin key, and the machines of the users who installed them read their files at `GET /v1/machine/contents` and `GET /v1/machine/contents/{plugin}`. Submissions are closed until an app's admins open them with `SetMarketSettings`. Migration `0012` adds the tables and columns. Upgrade every replica before opening submissions: older ones do not know content plugins and would list them to every app.
- `console_app` in an `[[apps]]` block lets the operators of Deck's own Ward app manage that app with `console_admin_role` and `console_operator_role`, without an account in it.
- New plugins of the platform cannot have an ID that starts with `o-`, which apps' official content plugins have. Those there are keep theirs. Give an entry of a registry whose ID would be one another `id`.
- Withdrawing a version deletes its package, so the keys of the blob bucket need the right to delete objects. Without it berth logs a warning and the package stays.
- event: `submission.reviewed` (`Submission`) and `plugin.suspended` (`Suspension`), for the user who published a content plugin. Prepares `event` 0.2.0.
- The routes that take a content plugin's package accept 6 MiB. All others keep their limits.
- The error `BERTH_CONSENT_REQUIRED`, when a version brings scripts and the request does not say that the user accepted them.

## [sdk/kotlin 0.3.0, sdk/swift 0.2.0] - 2027-01-01

Released as `sdk/kotlin/v0.3.0` and `sdk/swift/v0.2.0`.

### Added

- clients: `completeAuthorization` in Kotlin and Swift finishes a plugin's sign-in with the ticket from the return address. berth v0.8.0 needs it.

## [sdk/typescript 0.2.0] - 2026-12-31

Released as `sdk/typescript/v0.2.0`.

### Added

- clients: The TypeScript client is on npm: `npm install @luminyra/berth`.

## [0.8.0, api 0.4.0] - 2026-12-31

Released as `v0.8.0` and `api/v0.4.0`.

### Added

- clients: `completeAuthorization` finishes a plugin's sign-in with the ticket from the return address.

### Security

- A call whose arguments contain bidirectional embeddings, overrides or isolates, tag characters or line separators cannot wait for approval, because it may read differently to whoever approves it. The agent is told which character to leave out. Calls that need no approval are unchanged.
- Every `tools/call` counts against its caller's rate, not only those that run a tool: calls that wait for approval, are denied, or name a tool that does not exist count as well. Calls past the rate leave no audit record. An approved call runs without counting twice.
- A caller has at most `approvals.max_pending` (100) approvals waiting. Those it withdrew count until they would have expired (`approvals.ttl`). A call whose arguments are larger than 256 KiB cannot wait for approval. Approvals are deleted `approvals.keep` (90 days) after they ended; the audit trail keeps its record of them.
- **Breaking:** An OAuth sign-in to a plugin is finished by the user who started it. `GET /oauth/callback` stores no tokens any more: it returns to the app with `berth_auth=confirm` and a `berth_ticket`, which the app passes to the new `CompleteAuthorization` (`POST /v1/installs/{install_id}:completeAuthorization`) with its user's access token. `StartAuthorization` requires `return_url`. `berth_auth` is no longer `ok` or `failed`. See [Finishing a sign-in](README.md#finishing-a-sign-in).
- The console API under `/v1/console/` takes a Ward access token alone. It no longer accepts the signed `Identity-*` headers of a gateway, which every service that holds the gateway secret can make. A gateway in front must pass `Authorization` on. The API for users and `/mcp` accept both as before.

### Dependencies

- Requires `berth/api v0.4.0`, `ward/api v0.12.0` and `tick v0.4.2`.

## [sdk/kotlin 0.2.0] - 2026-12-31

Released as `sdk/kotlin/v0.2.0`.

### Added

- clients: The Kotlin client is a Kotlin Multiplatform library for the JVM, Android and iOS.

### Changed

- clients: **Breaking** in Kotlin: `httpClient` is a Ktor `HttpClient` instead of an `OkHttpClient`, network failures are `kotlinx.io.IOException` (still `java.io.IOException` on the JVM and Android), and Android needs API 26.

## [0.7.0] - 2026-12-31

Released as `v0.7.0`.

### Dependencies

- Require `ward/api v0.11.1`, `ward/sdk v0.15.0`.

### Changed

- clients: A request takes at most 30 seconds, in Swift 30 seconds without data, plus the wait of a long poll. TypeScript waited without a limit; set `timeoutMs` for another one.

### Fixed

- clients: A response with an enum value newer than the client no longer fails in Swift or loses the value in Kotlin. Swift has `.unknown(String)`, so a `switch` needs a `default`. Kotlin enums are value classes with the same constants, whose `name` is what the server sent: `entries` and `valueOf` are gone, and a `when` needs an `else`.
- clients: Kotlin refuses an enrollment key with a service prefix, such as `berth_enroll_`, as TypeScript and Swift do.

## [sdk 0.4.0, event 0.1.1] - 2026-12-31

Released as `sdk/v0.4.0`, `event/v0.1.1`.

### Added

- sdk: `sdk/console` calls the console API as a signed-in Ward user: plugins and approvals of an app, plugin sources and versions, enrollment, hosted servers and the audit log.

### Changed

- event: The comment of `State` names `cancelled`, which `approval.decided` already carried.

## [0.6.0] - 2026-12-30

Released as `v0.6.0`.

### Added

- Inspect hosted runner state and manage runners from the operator console.

### Fixed

- Bound OAuth responses, discard partially decoded issuer metadata and redact provider error text.

## [0.5.0] - 2026-12-29

Released as `v0.5.0`.

### Dependencies

- [`berth`](https://github.com/luminyra/berth/compare/v0.4.0...v0.5.0) updates its Go module dependencies, including `isle v0.8.0`, `isle/opensandbox v0.5.0`, `memo v0.9.4`, `ward/api v0.10.0`.

### Removed

- **Breaking:** `scripts/upgrade-v0.1.0.sql`, which converted a v0.1.0 database once. v0.4.0 is the last version with it: upgrade a v0.1.0 installation to v0.4.0 first, by [its instructions](https://github.com/luminyra/berth/blob/v0.4.0/README.md#status), then to this version. The migrations are unchanged, and databases of v0.2.0 and later upgrade at startup as before.

## [0.4.0] - 2026-12-29

Released as `v0.4.0`.

- Add configurable app enrollment and scoped, cursor-paginated approval queries.

## [0.3.0, api 0.2.0, sdk 0.3.0] - 2026-12-28

Released as `v0.3.0`, `api/v0.2.0` and `sdk/v0.3.0`.

### Fixed

- The console import endpoint accepts a 20 MiB package with its Base64 and JSON overhead. Other REST requests keep the 4 MiB limit.
- Approvals follow the original installation and revision, recheck tool permissions and stay deduplicated while running.
- Updates respect app version pins. Page grants, remote event destinations and tool discovery recheck current policy and version review.
- Concurrent imports preserve the published package and its pages. Registry sync respects source removal and trust changes, and accepts event-only packages.
- Remote MCP responses preserve resource data. A late OAuth callback cannot overwrite a newer sign-in.
- Sandbox retirement respects outstanding jobs. Commands use the caller's time budget, local writes honor cancellation and the host cleans up job directories.
- Legacy sandbox tickets can be redeemed once per part across replicas.
- A late decision now commits the approval's expiry and queues one notice before returning an error. Repeating the decision leaves the record unchanged.

### Added

- The API and SDK expose `checks_expected_version` and `expected_version`. Install requests can bind the user's review to a specific offer with `expectedVersion`. A changed offer returns HTTP 409 without installing. Older clients can keep requesting the current offer.
- Machines can read approval receipts and withdraw pending calls. The API now includes the cancelled state. The webhook's existing string field carries `cancelled`.
- Deck operators can delegate console actions through app-specific Ward roles. Both delegations are off by default.
- Hosted plugins can subscribe to app events in `berth.events`. Deliveries use the existing queue and retry with a stable event ID.
- Operator-managed OAuth clients support scoped registrations, path-based discovery and offline access. See the [provider checks](deploy/acceptance.md) for Google, Microsoft Entra, Keycloak and Dex.
- A [one-time database upgrade](https://github.com/luminyra/berth/blob/v0.4.0/scripts/upgrade-v0.1.0.sql) adds the running approvals index to an existing v0.1.0 database. See the [upgrade instructions](https://github.com/luminyra/berth/blob/v0.4.0/README.md#status) before starting berth.

### Changed

- Replicas share call budgets and installed OpenSandbox instances through PostgreSQL. Startup applies migrations 0002 through 0008. Follow the [upgrade notes](README.md#status) before restarting. Use the same settings on all replicas and update all workers before enabling hosted subscriptions.
- Restricted OpenSandbox cells verify the instance's network policy before each job and receive it through shared memory. Rebuild the [host image](deploy/host.Dockerfile) and enable `dns+nft` before upgrading. Existing externally isolated ticket deployments keep their current transport.
- OAuth callbacks check the app's current return URLs. Local plugin storage confines file operations to the configured directory.
- Requires the latest Luminyra releases, among them srv v0.10.0: berth tells systemd when it is ready, after its migrations, if its unit has `Type=notify`, so `tug deploy` takes it.
- An argument that is not a flag, such as `berth chekc -config berth.toml`, is refused instead of dropped together with every flag after it (conf v0.6.0). Write `-flag=false` rather than `-flag false`.
- Once ward's key set has expired and ward does not answer, a token whose key is known waits at most a second for the refresh, not ten (seal v0.10.0).
- api, sdk: require the latest Luminyra releases.

## [0.2.0, sdk 0.2.0] - 2026-12-27

Released as `v0.2.0`, `sdk/v0.2.0`.

### Added

- `hosted.isle.cell_addr` serves the cell API on a listener of its own, apart from the internal listener's `/metrics` and probes, which sandboxes then cannot reach.
- A periodic sweep fails approved runs left `running` for ten minutes, such as by a replica that stopped midway, and sends `approval.decided`.

### Changed

- **Breaking:** an app's webhook has an explicit switch, `apps[].webhook.enabled`, false by default. Add `enabled = true` to keep sending notices to the app's backend. One not enabled gets nothing and its URL and secrets are not checked, so a half-filled or stale endpoint no longer blocks startup. Enabled, it needs an http(s) URL with a host and at least one `whsec_` secret.
- The schema gained the index `approvals_running` in `0001_init.sql`, edited in place: recreate the database.
- `return_url` must have the scheme and host of one of the app's `return_urls`, no user info, and a path under the prefix's path at a `/` boundary; `return_urls` entries must have a host and no user info or fragment. A plain string prefix let `https://app.example.com` admit `https://app.example.com.evil.net/` and `https://app.example.com@evil.net/`, an open redirect from `/oauth/callback`.
- OAuth token and registration endpoints must be https, as the authorization endpoint must (http only on loopback), and authorization server metadata must name the issuer it was fetched for (RFC 8414 §3.3). The authorization endpoint's own query no longer replaces `state`, `redirect_uri` or the PKCE challenge.
- Calls to remote MCP servers follow no redirects: a custom credential header, and a 307 or 308 request body, would go along.
- The cell API no longer compares the ticket in the path with the `Authorization` header, both the caller's; the ticket alone is the credential, as before in effect.
- The pages listener sets write and idle timeouts.
- Isle cells carry the neutral labels `isle-owner=berth`, `isle-request` and `isle-template` instead of `atoll-request` and `atoll-template`, and berth finds only sandboxes with its own owner. **Upgrading:** berth no longer finds the sandboxes of an earlier version and starts new ones. Stop the old version cleanly, which deletes its cells; what a crash leaves behind is deleted by OpenSandbox when its lifetime of one hour ends. To delete it sooner, list the sandboxes whose `atoll-request` label starts with `berth-`, with the command in the isle changelog; the others are atoll's. Requires the next isle and isle/opensandbox releases.
- Requires trans v0.7.1, trans/rpc v0.7.1 and trans/rest v0.6.1: a request with several authorization values is refused before berth's authenticator sees it.
- Requires the latest Luminyra releases, among them isle v0.4.0 and isle/opensandbox v0.2.1 (a failing sandbox command returns an `*isle.CommandError` with its exit code and output, and errors wrap their cause) and hail v0.9.2 (webhook secrets shorter than 16 bytes are rejected; berth already requires `whsec_` secrets of at least 24 bytes).
- Requires seal v0.9.2, resil v0.7.2, hail v0.9.3 and obs/telemetry v0.9.0: a webhook failure whose text holds NUL or invalid UTF-8 is retried with backoff, and the `http.server.*` metrics no longer carry `server.address` and `server.port`.

- sdk: the webhook handler is hail's `Receiver`. A signed body that does not decode is logged and answered 204 instead of 400, and so is a handler's error marked with `resil.Stop`: berth sends anything but a 2xx again, and holds back the later notices of the install or approval meanwhile. A body over the limit is answered 413 instead of 401. Needs the next hail and trans/rpc releases.
- An MCP request and a published app event read the versions and the app's decisions of all their installs in one query each instead of three and two per plugin, and the tools are added to the server at once. Building the server for 40 plugins of 10 tools takes 1.5 to 3.0 ms instead of 12 to 16 ms on a local database, and 1.7 MB instead of 8.0 MB. A tool that the server refuses is still left out alone, with a warning.

### Fixed

- An error without a public message, such as two updates of an install at once, answered with its internal text, which may name tables and addresses. It now answers with the standard text of its status; the code and the reason are unchanged. Needs the next trans release (`Domain.MapCodes`).
- Concurrent tool calls with an expiring OAuth access token renewed it each on their own, so later ones spent a rotated refresh token, which authorization servers may answer by revoking the sign-in, and an older token could overwrite a newer one. Renewals of an install now run one at a time: one per replica through a singleflight, and across replicas under the sign-in's row lock, renewing from the tokens read under it.
- `Pool.Close` could deadlock with a cell that was starting, as the two took the pool's and the slot's locks in opposite orders.
- A hosted cell replaced (its stamp changed), reaped or evicted while a call used it closed under the call; it now closes when its last call ends.
- A host line longer than 16 MiB stopped the cell's reader while the process ran on, so every later call waited for its deadline and the cell was never reaped; the host is now stopped and the cell replaced. A host answering one ID twice no longer stalls the reader.
- An approval whose decider went away, or whose deadline passed, while the approved call ran stayed `running` forever, its result unsaved; the result is now kept regardless.
- Two identical calls at once opened two approvals; the call is now locked while its approval is looked up and opened.
- `session.close` sent its `DELETE` without a context, holding a call's result for up to the client's two-minute timeout when a server hung; it now has five seconds, past the caller's cancellation.
- Package files are unpacked in sorted order, as intended.
- sdk: `AsUser` replaces an authorization the context already carries. It added a second one, which berth refuses.
- sdk: requires hail v0.10.0 and trans/rpc v0.8.1, which have what it uses. With the versions that it named before, it built only next to the other repositories, in a workspace.

## [0.1.0] - 2026-12-18

Released as `v0.1.0`.

### Added

- The plugin platform: remote plugins (MCP servers with a manifest, bearer, header or OAuth 2.1 sign-in) and hosted plugins (npm packages in magpie's community format, run by a Bun host in isle sandboxes or local processes).
- The market: registry sources with npm and dist-index resolution, sha512 integrity checks, reviews, imports of tarballs, and each app's allowlist, pins and tool permission overrides (`AdminService`, for operator and app admin keys from `berth admin-key`).
- Installs per user or organization, with options, sealed credentials, tool permissions (allow, ask, deny) and per-agent switches (`PluginService`).
- The agents' MCP endpoints: `/mcp`, with `<plugin>__<tool>` names, and `/mcp/plugins/{plugin}`, for ward machines acting for their owner, with rate limits and an audit trail.
- Approvals of `ask` calls, decided by the owner or the app's backend and run once.
- Plugin pages on an origin of their own, with `bridge.js` (also as `_magpie/bridge.js`) and `BridgeService`.
- Webhooks to the app's backend (`install.*`, `approval.*`) and app events to remote plugins' hooks (`PublishEvent`).
- The modules `event`, the webhook types, and `sdk`, a Go client and webhook handler.

## [sdk 0.1.0] - 2026-12-18

Released as `sdk/v0.1.0`.

### Added

- sdk: a Go client of berth for an app's backend, dialed with `Dial` and an admin key, and a handler of its webhooks; requires api v0.1.0, event v0.1.0, hail v0.8.1 and trans/rpc v0.7.0.

## [event 0.1.0, api 0.1.0] - 2026-12-18

Released as `event/v0.1.0`, `api/v0.1.0`.

### Added

- api: `berth.plugin.v1`, with `PluginService`, `AdminService` and `BridgeService` over gRPC and HTTP; requires trans/rest v0.6.0 and trans/proto v0.3.4.
- event: the webhooks berth sends, `install.created`, `install.changed`, `install.removed`, `approval.requested` and `approval.decided`, and the app events it forwards to remote plugins' hooks, with `Decode`.
