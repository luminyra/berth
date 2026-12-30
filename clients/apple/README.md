# LuminyraBerth

Swift 6.2 用户端 SDK，支持 iOS 16、Mac Catalyst 16 和 macOS 13 起的系统。提供插件目录、安装、凭据、授权、审批、工具列表和打开页面能力，运行时仅依赖系统框架。

## Swift Package Manager

在应用的 `Package.swift` 中引用相邻仓库，再把产品加入应用目标的依赖列表。

```swift
// Package.dependencies
.package(path: "../berth")

// Target.dependencies
.product(name: "LuminyraBerth", package: "berth")
```

远程集成使用仓库根地址 `https://github.com/luminyra/berth.git`，选择已包含此客户端的提交或标签。

## 使用

```swift
import Foundation
import LuminyraBerth

func example(baseURL: URL, token: @escaping Berth.AccessToken) async throws {
    let client = try BerthClient(baseURL: baseURL, accessToken: token)
    let result = try await client.listPlugins()
    // 在应用中使用 result
    _ = result
}
```

此客户端面向 `PluginService`。`openPage` 返回页面访问结果，应用负责展示。插件内嵌页面继续使用服务提供的 JavaScript 桥接，客户端不向页面暴露用户令牌。

`baseURL` 使用可信 HTTPS 地址，允许路径前缀，只有回环地址允许 HTTP。`accessToken` 在需要认证时读取当前用户的原始访问令牌，不含 `Bearer ` 前缀。不要在应用中嵌入服务密钥。默认传输使用 `URLSession` 并拒绝重定向。测试可注入 `transport`，自定义传输也需拒绝重定向。

`Berth.ClientError` 表示客户端校验或响应格式错误。`Berth.HTTPError` 提供 `status`、`code`、`message`、原始 `details` 和 `retryAfter`。网络错误、取消和解码错误原样抛出。请避免记录完整响应内容。

所有方法见 [API.swift](Sources/LuminyraBerth/API.swift)。

## 维护接口

`clients/rpc.json` 是各端共用的用户接口清单。生成器依据 `api/proto` 的 HTTP 绑定和消息定义生成 Swift 方法、请求和响应类型。按 protobuf JSON 约定，64 位整数使用十进制字符串，时间戳使用 RFC 3339 字符串，字节使用 Base64 字符串。

使用 Node.js 在仓库根目录执行以下操作。只检查差异时保留 `--check`，更新 `API.swift` 时去掉该选项。应用构建无须 Node.js。

```sh
tmp=$(mktemp -d)
npm install --prefix "$tmp" --ignore-scripts protobufjs@8
NODE_PATH="$tmp/node_modules" node clients/apple/Tools/generate.cjs --check
```

在 Luminyra 工作区中，从本仓库根目录通过 `tug dev run -only berth -- swift test -j 2` 验证，远端需已配置 Swift 6.2。测试使用模拟传输，不访问真实用户数据。

## 宿主页面和授权

为每次主页面导航创建一个 `BerthPageHost`。由应用固定可信 HTTPS 页面源和完整的网关桥接地址，两者必须不同源。只加载 `open()` 返回的页面。

```swift
let host = try BerthPageHost(client: client, installID: installID, pageID: pageID,
    trustedPageOrigin: URL(string: "https://pages.example.com")!,
    bridgeURL: URL(string: "https://api.example.com/v1/bridge")!,
    reads: ["notes:list"])
let pageURL = try await host.open()
// 在 WebView 消息回调中从原生 frame 取得 sourceURL 和 isMainFrame
let reply = try await host.receive(data, from: sourceURL, isMainFrame: isMainFrame) { method, name, params in
    guard method == "read", name == "notes:list" else { throw Berth.ClientError.invalidInput }
    return .array([]) // 应用按当前登录用户和参数查询可见内容
}
```

应用为 `WKWebView` 注入 `window.BerthHost.postMessage`，将收到的 JSON 字符串转成 UTF-8 `Data`。仅接受当前文档主帧的消息，核对原生 `frameInfo.securityOrigin`、`frameInfo.request.url` 和当前页面地址。发送前再次核对文档和地址，使用 `JSONEncoder` 编码非空回复，通过 `callAsyncJavaScript` 参数将 JSON 字符串交给 `window.berthReceive`，避免拼接脚本。导航、退出登录或销毁页面时调用 `await host.close()`，丢弃旧文档尚未发出的回复。

`hello` 只交付绑定安装和页面、未过期的 `berth.bridge` 令牌。服务端负责验签。应用按 `await host.expiresAt` 提前调用 `renew(from:isMainFrame:)`，将返回的事件按相同方式交给页面。地址或权限变化时重新打开。不要保存或打印桥接消息和令牌。`read` 需要宿主名单和插件声明同时允许，`action` 需要宿主显式允许，两者默认关闭。宿主仍须校验业务参数并对敏感操作征求确认。

通过 `beginAuthorization(installID:returnURL:trustedAuthorizationOrigin:)` 启动授权。预先配置授权服务的 HTTPS 源和无查询串、无片段的 HTTPS 回跳地址，在系统浏览器中打开返回值的 `url`。收到回跳时调用 `result(from:)` 校验地址、安装 ID、唯一结果和期限。回跳仅用于界面提示，最终状态需重新查询安装信息。
