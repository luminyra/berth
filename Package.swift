// swift-tools-version: 6.2
import PackageDescription

// SwiftPM 支持从仓库根目录或 clients/apple 引用同一份清单。
let apple = Context.packageDirectory.hasSuffix("/clients/apple") ? "" : "clients/apple/"

let package = Package(
    name: "LuminyraBerth",
    platforms: [.iOS(.v16), .macCatalyst(.v16), .macOS(.v13)],
    products: [.library(name: "LuminyraBerth", targets: ["LuminyraBerth"])],
    targets: [
        .target(name: "LuminyraBerth", path: apple + "Sources/LuminyraBerth"),
        .testTarget(name: "LuminyraBerthTests", dependencies: ["LuminyraBerth"],
                    path: apple + "Tests/LuminyraBerthTests"),
    ],
    swiftLanguageModes: [.v6]
)
