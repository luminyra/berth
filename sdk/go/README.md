# berth/sdk

A Go client of [berth](https://github.com/luminyra/berth) for an app's backend.

```go
import berth "github.com/luminyra/berth/sdk/go"

c, err := berth.Dial(berth.ClientConfig{Address: "berth:9090", AdminKey: key})
id, queued, err := c.Publish(ctx, berth.Event{Type: "message.created", UserIDs: []string{uid}, Data: msg})
ap, err := c.Decide(ctx, approvalID, true, "", uid)

h, err := berth.Webhooks{Secrets: secrets, Approval: notifyOwner}.Handler()
mux.Handle("POST /hooks/berth", h)
```

`c.Plugins` is the PluginService, called as a user with `berth.AsUser(ctx, token)`, which replaces an authorization `ctx` already carries.

When installing a version the user has reviewed, check
`GetPluginResponse.ChecksExpectedVersion` first. If true, set
`InstallPluginRequest.ExpectedVersion` to the reviewed version. A changed
offer then fails with a conflict. Leaving the field empty accepts the
current offer, including on older servers.

The webhook handler answers 204 once your function returns nil, and 500 when it fails, so that berth sends the webhook again. A body that does not decode, or an error marked with `resil.Stop`, is logged and answered 204, since sending it again would not help. It answers 401 without a valid signature and 413 to a body over 1 MiB.

## Interactive console

Use `github.com/luminyra/berth/sdk/go/console` from a Go tool or a backend
acting for a signed-in Ward user. Pass the raw access token on each call.
The client holds no session state. Berth verifies the user's delegated
roles on every request. The capabilities returned by `Me` are independent.

```go
import (
    "context"

    pluginv1 "github.com/luminyra/berth/api/gen/go/berth/plugin/v1"
    "github.com/luminyra/berth/sdk/go/console"
)

func pending(ctx context.Context, origin, token, cursor string) (*pluginv1.ListApprovalsResponse, error) {
    c, err := console.New(origin) // e.g. https://berth.example.com
    if err != nil {
        return nil, err
    }
    return c.ListAppApprovals(ctx, token, &pluginv1.ListAppApprovalsRequest{
        State: pluginv1.ApprovalState_APPROVAL_STATE_PENDING,
        Limit: 30, Cursor: cursor,
    })
}
```

| Ward capability | Console methods |
| --- | --- |
| Any signed-in console user | `Me` |
| `CanEnroll` | `GetEnrollment`, `Enroll` for a configured target app |
| `Admin` | `ListAppPlugins`, `SetAppPlugin`, `ListAppApprovals`, `DecideAppApproval`, `ListAudit` |
| `Operator` | `AddSource`, `ListSources`, `SyncSource`, `RemoveSource`, `ListCatalog`, `ListVersions`, `ImportPackage`, `AddRemotePlugin`, `ReviewVersion`, `Hosted`, `ReapHosted` |

Keep approval and audit filters unchanged when passing `NextCursor` to the
next request. Check `PaginationSupported` for approvals on older servers.
The server records the verified Ward user for each decision. Approval can
execute a tool immediately. Pass raw tarball bytes to `ImportPackage`.
The client handles base64 and protobuf enum names. `ReapHosted` retires
idle cells only. A deployment without a hosted runner can return 404.

Use an HTTPS origin without a path, or loopback HTTP for local development.
`New` sets a 30-second timeout. For slow package uploads or syncs, pass a
trusted HTTP client to `NewWithClient`. The SDK disables cookies and redirects,
limits successful responses to 16 MiB and makes no application-level retries.
Use `errors.As(err, &problem)` with `var problem *console.Error` to inspect
`Status`, `RequestID`, `Code`, `Detail` and `Details`. Duplicate enrollment is
a 409 conflict. After an ambiguous write failure, query the current state
before repeating the operation.

The console only calls `/v1/console/`. Continue to use `c.Plugins` on the
gRPC client for end-user operations and a trusted backend's `c.Publish`
for event publication. Never pass a service or admin key as a Ward token.
