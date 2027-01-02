# berth/event

The webhooks [berth](https://github.com/luminyra/berth) sends: notices to an app's backend (`install.created`, `install.changed`, `install.removed`, `approval.requested`, `approval.decided`, `submission.reviewed`, `plugin.suspended`) and the app events it forwards to remote plugins' hooks. It imports only the standard library.

```go
typ, data, err := event.Decode(body)   // event.Install, Approval, Submission or Suspension, by type
```

Verify the Standard Webhooks signature first, with `github.com/luminyra/hail` or the handler in `github.com/luminyra/berth/sdk/go`.
