# Changelog

All notable changes to this project are documented in this file. The format
is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and this
project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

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
