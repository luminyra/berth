# Local provider checks

Run these from the berth checkout on a development machine with Go, Docker
28 or later, Python 3 and curl. The scripts create disposable fixtures.
They need no production configuration, accounts or keys. The tests skip in
the ordinary integration suite unless their scripts supply the fixtures.

## OAuth with Dex and Keycloak

```sh
sh deploy/test-dex.sh
sh deploy/test-keycloak.sh
```

Dex v2.43.1 listens on a random loopback port with in-memory storage and one
synthetic account. The real OAuth adapter discovers the issuer, starts a
public-client sign-in with PKCE S256, exchanges the code and refreshes the
token. Dex must accept the renewed access token at UserInfo and return the
fixture user's email. The test intercepts the redirect before it leaves Dex.
The callback handler, dynamic client registration and concurrent renewal are
covered separately by the end-to-end tests with a local test server.

Keycloak 26.4.7 imports an ephemeral development realm. Its confidential
client requires PKCE and authenticates at the token endpoint with
`client_secret_post`. This test also checks discovery below the realm path,
refresh and UserInfo. The operator registration binds the client to one
app, plugin, issuer, resource URL, token endpoint and ordered scope list.

## Google and Microsoft Entra

To verify the public discovery documents with Berth's OAuth adapter, run

```sh
BERTH_TEST_PUBLIC_DISCOVERY=1 go test -race -tags=integration -count=1 -run '^TestPublicDiscovery$' ./internal/adapter/oauth
```

This checks the issuer and the authorization and token URLs. It makes
only metadata requests and never asks for an account or a grant. The
Entra check reads the public organizations template.

Run the offline request contracts without credentials or network access.

```sh
go test -count=1 -run 'TestCommercialContracts|TestTokenRedirectRefused' ./internal/adapter/oauth
```

These tests use an in-memory HTTP transport. They check the authorization,
code exchange and refresh requests against provider-shaped responses.
They cover secret rotation, token redirects, issuer metadata and attempts to
use another app's, plugin's or resource's registration. This does not verify
a live tenant, its consent policy or the remote MCP server.

### Optional live acceptance with an operator-owned test account

1. Use a dedicated test app and an approved MCP endpoint under your control.
   The endpoint receives a bearer token. Only use a provider and resource
   that support the token's intended audience and scope. Do not send a
   Google API or Microsoft Graph token to an unrelated MCP service.
2. Register a confidential web application with the exact redirect URI
   `https://<berth-host>/oauth/callback`. Limit the app to test users.
   Configure the appropriate API scopes and consent in the provider.
3. Add one `[[oauth_clients]]` entry per app/plugin pair in a private
   configuration file. Supply its actual secret through your deployment's
   secret manager. Keep the secret out of plugin manifests, browser code,
   source control and logs. Restart berth after changing the configuration.

```toml
[[oauth_clients]]
app = "app-1"
plugin = "mail"
resource = "https://mcp.example.invalid/mcp"
issuer = "https://accounts.google.com"
token_url = "https://oauth2.googleapis.com/token"
client_id = "<registered-client-id>"
client_secret = "<injected-at-deployment>"
scopes = ["openid", "email"]
scope_only = true
access_type_offline = true
```

For [Google's web server flow](https://developers.google.com/identity/protocols/oauth2/web-server),
`access_type_offline` adds `access_type=offline`. A previously granted
application may need fresh consent to obtain a refresh token. The identity
scopes shown are illustrative. Choose the minimum scopes the resource needs.

For [Entra v2](https://learn.microsoft.com/en-us/entra/identity-platform/v2-oauth2-auth-code-flow),
use the following replacement fields, your own client credentials and the
delegated scope exposed by your API. Replace `TENANT` with the single
tenant's GUID. A tenant-independent issuer template does not pass the
[issuer check](https://learn.microsoft.com/en-us/entra/identity-platform/v2-protocols-oidc).

```toml
issuer = "https://login.microsoftonline.com/TENANT/v2.0"
token_url = "https://login.microsoftonline.com/TENANT/oauth2/v2.0/token"
scopes = ["openid", "offline_access", "api://API-APPLICATION-ID/access"]
scope_only = true
access_type_offline = false
```

`scope_only` explicitly omits the RFC 8707 `resource` parameter from the
authorization and token requests. Leave it off for standards-based MCP
servers that require a resource indicator. The operator's resource binding
is checked in either case.

4. In the remote manifest set `url` to the configured resource and
   `auth.type` to `oauth2`. Set `auth.oauth.issuer`, `auth.oauth.client_id`
   and `auth.oauth.scopes` to match the registration exactly, including
   scope order. Install the approved plugin in the test app.
5. As its owner, call `POST /v1/installs/{id}:authorize` with an allowed
   `returnUrl`. Open the returned `authorizationUrl` directly in a browser,
   verify the provider, client and scopes, then consent with the test
   account. Check `berth_auth=confirm` on return, then call
   `POST /v1/installs/{id}:completeAuthorization` with the `berth_ticket`
   as `ticket`. Do not copy URLs containing codes, state or that value into
   issue trackers or logs.
6. Call a read-only tool, then repeat within one minute of token expiry
   to exercise renewal. Check the result and record only the provider,
   date, operation and status. Remove the test sign-in and revoke test
   consent at the provider when finished.

## OpenSandbox

```sh
sh deploy/test-opensandbox.sh
```

This also needs OpenSSL, uv and the sibling
[isle checkout](https://github.com/luminyra/isle) at `../isle`. Its
`opensandbox/local.sh` starts a loopback OpenSandbox 1.3.0 server with a
temporary key, Docker and the `dns+nft` network sidecar. Use a development
Docker engine. The script builds a uniquely tagged copy of the host image
and removes the tag on exit. Docker keeps downloaded layers.

Two launchers use separate connections to a disposable PostgreSQL
database. Closing the first handle leaves the calculator running for
the second launcher. With capacity set to one, the signals plugin then
replaces the calculator in a different sandbox. The provider must confirm
the per-instance policy before each job upload. The calculator needs no
outbound connections, so the test requires a deny-by-default policy with
no allowed domains and an explicit block on internal networks.

The test supplies an unreachable cell API address. It checks that commands
contain neither that address nor the synthetic credential, that the actual
host returns `3/10` for `0.1+0.2`, and that no temporary job remains in
`/dev/shm`. The one-time HTTP ticket flow for other providers is covered by
`TestIsleCells` and `TestTicketsOnce`.

The test also runs a 16-second command through the same executor. It
must complete beyond the foreground API's 15-second limit. The regular
suite checks deadline cancellation and cross-replica HTTP ticket claims.

The signals fixture also receives app events in a restricted sandbox. Its
hook must reject a malformed event and acknowledge the next valid one.
`TestTicketEvents` checks the same behavior with one-time HTTP tickets.
In the ordinary integration suite, `TestHostedEvents` checks a process
cell, PostgreSQL and Hail together. The first event fails once, then
succeeds with the original ID before the second event is delivered.
