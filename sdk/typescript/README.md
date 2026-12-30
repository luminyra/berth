# @luminyra/berth

Plugin catalog, installations, credentials, authorization, approvals, tools and pages.
Browser ES modules with TypeScript declarations and no runtime dependencies.

## Install from source

With Node 22 or later, run `npm ci`, `npm test` and `npm pack` in
`sdk/typescript`. In your application install the resulting archive.

```sh
npm install /path/to/luminyra-berth-0.1.0.tgz
```

## Usage

```ts
import { BerthClient } from '@luminyra/berth'

const berth = new BerthClient({ baseUrl: '/berth', accessToken })
const catalog = await berth.listPlugins()
const plugin = await berth.getPlugin({ pluginId })
```

Show proposed permissions and arguments before requesting approval.
Keep plugin credentials out of application storage and logs. Execution
and administration stay on the backend.

Use the service's HTTPS base URL including any gateway prefix. The sample
paths assume a same-origin gateway. HTTP is allowed only on localhost.
Supply the user's short-lived `accessToken` as a string or a callback
returning the latest token, optionally async. Never ship machine credentials.
You can inject `fetch` for testing.

HTTP failures throw `HttpError` with `status`, `code`, `message`, `details`
and `retryAfter`. Pass an optional `AbortSignal` last to cancel a request.
Fetch and abort errors propagate directly. Writes are never retried automatically.
A request takes at most 30 seconds, plus the wait of a long poll. Set `timeoutMs` for
another limit, or 0 for none but your signal.

## Contracts

The `Berth` type namespace follows ProtoJSON with lowerCamelCase,
decimal strings for 64-bit integers, Base64 bytes, enum names and timestamp
strings. Path fields are required. The server enforces business rules.

Review access and HTTP bindings before changing the shared user method
list in [sdk/contract/rpc.json](../../sdk/contract/rpc.json). Run `npm run generate` after
changing this list or the service's [protobuf contracts](../../api/proto).
The [generator](tool/generate.mjs) is the same file in every service.
Change it in [luminyra/.github](https://github.com/luminyra/.github/blob/main/sdk/generate.mjs)
and copy it over. Check in the generated source. `npm test` checks for drift, compiles the
package and its typed consumer, and runs mock transport tests.

## Hosted plugin pages

```ts
import { BerthHost } from '@luminyra/berth'
const frame = document.createElement('iframe')
container.append(frame)
const host = await BerthHost.open(berth, frame, {
  installId, pageId, pageOrigin: 'https://pages.example.com', bridgeOrigin: 'https://api.example.com',
  reads: { 'notes:list': (params, signal) => listVisibleNotes(validate(params), signal) },
  actions: { navigate: params => navigateAllowedRoute(validateRoute(params)) },
  onError: showPageError,
})
host.setVisible(true)
// On logout, account switch, or unmount:
host.close()
```

Use a dedicated empty iframe and trusted HTTPS origins. This adapter supports Berth-hosted versioned `/v/` pages only. Configure the pages host to disallow redirects and use a restrictive frame-src policy in the parent. The iframe is sandboxed without same-origin access, so its message origin is `null`. The host verifies its source window, answers the first hello after load and closes on subsequent navigation. Never reuse or navigate the frame during the session. Treat all plugin parameters and notices as untrusted. Reads require both a declared permission and an explicitly supplied handler. Actions also require an exact handler. Validate arguments and return only user-approved data. Do not put secrets in context, theme or responses.

Only the short page grant from `openPage` is sent to the iframe. Renewal starts before expiry and concurrent `renew()` calls share one request. Reopen after a failed renewal or a change of URL or permissions. Closing clears the frame, stops renewal and aborts pending handlers. Use `setTheme`, `setVisible` and `sendAction` for host events.
