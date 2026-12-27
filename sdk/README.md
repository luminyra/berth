# berth/sdk

A Go client of [berth](https://github.com/luminyra/berth) for an app's backend.

```go
import berth "github.com/luminyra/berth/sdk"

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
