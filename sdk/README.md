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
