# berth/event

The webhooks [berth](https://github.com/luminyra/berth) sends: notices to an app's backend (`install.created`, `install.changed`, `install.removed`, `approval.requested`, `approval.decided`) and the app events it forwards to remote plugins' hooks. It imports only the standard library.

```go
typ, data, err := event.Decode(body)   // event.Install or event.Approval, by type
```

Verify the Standard Webhooks signature first, with `github.com/luminyra/hail` or the handler in `github.com/luminyra/berth/sdk/go`.
