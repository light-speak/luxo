// swift-tools-version: 6.3
import PackageDescription

let package = Package(
    name: "LuxoProjectionBenchmark",
    platforms: [.macOS(.v15)],
    dependencies: [.package(path: "luxo-swift")],
    targets: [
        .executableTarget(
            name: "NIOProjection",
            dependencies: [
                .product(name: "LuxoClient", package: "luxo-swift"),
                .product(name: "LuxoNIO", package: "luxo-swift"),
            ],
            swiftSettings: [.define("LUXO_NIO_PROJECTION")]
        ),
    ]
)
