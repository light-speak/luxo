// swift-tools-version: 6.3
import PackageDescription

let package = Package(
    name: "LuxoGRPCBenchmark",
    platforms: [.macOS(.v15)],
    dependencies: [
        .package(url: "https://github.com/grpc/grpc-swift-2.git", exact: "2.4.4"),
        .package(url: "https://github.com/grpc/grpc-swift-nio-transport.git", exact: "2.11.0"),
        .package(url: "https://github.com/grpc/grpc-swift-protobuf.git", exact: "2.5.0"),
        .package(url: "https://github.com/apple/swift-protobuf.git", exact: "1.39.0", traits: []),
    ],
    targets: [
        .executableTarget(name: "GrpcEcho", dependencies: ["BenchmarkCore"]),
        .target(name: "BenchmarkCore", dependencies: [
            .product(name: "GRPCCore", package: "grpc-swift-2"),
            .product(name: "GRPCNIOTransportHTTP2", package: "grpc-swift-nio-transport"),
            .product(name: "GRPCProtobuf", package: "grpc-swift-protobuf"),
            .product(name: "SwiftProtobuf", package: "swift-protobuf"),
        ], swiftSettings: [.unsafeFlags(["-warnings-as-errors"])], plugins: [.plugin(name: "GRPCProtobufGenerator", package: "grpc-swift-protobuf")]),
        .testTarget(name: "GrpcEchoTests", dependencies: ["BenchmarkCore"]),
    ]
)
