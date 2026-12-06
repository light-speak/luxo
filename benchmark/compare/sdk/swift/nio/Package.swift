// swift-tools-version: 6.3
import PackageDescription

let package = Package(
    name: "SwiftEchoBenchmark",
    platforms: [.macOS(.v15)],
    dependencies: [.package(path: "luxo-swift")],
    targets: [
        .executableTarget(
            name: "NIOEcho",
            dependencies: [
                .product(name: "LuxoClient", package: "luxo-swift"),
                .product(name: "LuxoNIO", package: "luxo-swift"),
            ],
            swiftSettings: [.define("LUXO_NIO_BENCHMARK")]
        )
    ]
)
