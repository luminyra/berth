# berth/api

The contract of [berth](https://github.com/luminyra/berth), shared by its server and the backends that call it:

- `proto`: `berth.plugin.v1.PluginService` for an app's users, `PublisherService` for those of them who write content plugins, `BridgeService` for plugin pages, and `AdminService` for operators and the apps' backends, with their HTTP bindings.
- `gen/go`: the generated Go, `pluginv1`.

```sh
go get github.com/luminyra/berth/api
```

A Go backend calls berth through [`sdk`](https://github.com/luminyra/berth/tree/main/sdk), and reads its webhooks with [`event`](https://github.com/luminyra/berth/tree/main/event). Regenerate the Go code with `make generate` in the repository root.
