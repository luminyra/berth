// swift-tools-version: 6.2
import PackageDescription

// SwiftPM 支持从仓库根目录或 sdk/swift 引用同一份清单。
let swift = Context.packageDirectory.hasSuffix("/sdk/swift") ? "" : "sdk/swift/"

let package = Package(
    name: "LuminyraBerth",
    platforms: [.iOS(.v16), .macCatalyst(.v16), .macOS(.v13)],
    products: [.library(name: "LuminyraBerth", targets: ["LuminyraBerth"])],
    targets: [
        .target(name: "LuminyraBerth", path: swift + "Sources/LuminyraBerth"),
        .testTarget(name: "LuminyraBerthTests", dependencies: ["LuminyraBerth"],
                    path: swift + "Tests/LuminyraBerthTests"),
    ],
    swiftLanguageModes: [.v6]
)
