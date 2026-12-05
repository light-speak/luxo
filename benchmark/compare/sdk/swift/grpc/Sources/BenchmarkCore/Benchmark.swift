import Foundation
import GRPCCore
import GRPCNIOTransportHTTP2
import GRPCProtobuf
import SwiftProtobuf

struct Configuration: Sendable {
    let host: String
    let port: Int
    let certificate: String
    let size: Int
    let workers: Int
    let calls: Int
    let warmup: Int

    init(_ args: [String]) throws {
        guard args.count == 6, let url = URL(string: args[0]), url.scheme == "https",
              let host = url.host, !host.isEmpty, url.user == nil, url.password == nil,
              url.query == nil, url.fragment == nil, url.path.isEmpty || url.path == "/",
              let size = Int(args[2]), (1...1048576).contains(size),
              let workers = Int(args[3]), (1...16).contains(workers),
              let calls = Int(args[4]), (1...1000000).contains(calls),
              let warmup = Int(args[5]), (1...1000000).contains(warmup),
              (1...65535).contains(url.port ?? 443)
        else { throw ProbeError.configuration }
        self.host = host; self.port = url.port ?? 443; self.certificate = args[1]
        self.size = size; self.workers = workers; self.calls = calls; self.warmup = warmup
    }
}

enum ProbeError: Error { case configuration, responseMismatch }

func verifyPayload(_ actual: Data, _ expected: Data) throws {
    guard actual == expected else { throw ProbeError.responseMismatch }
}

func callOptions() -> CallOptions {
    var options = CallOptions.defaults
    options.timeout = .seconds(30)
    return options
}

struct BatchResult: Sendable {
    let started: Int64
    let finished: Int64
    let elapsed: UInt64
    let latencies: [UInt64]
}

struct RunResult: Encodable {
    let implementation = "grpc"
    let platform = "swift-macos"
    let workload = "echo-bytes"
    let transport = "h2-tls"
    let connection_mode = "warm"
    let failed_calls = 0
    let payload_bytes: Int
    let concurrency: Int
    let warmup_calls: Int
    let verified_calls: Int
    let measurement_started_unix_ms: Int64
    let measurement_finished_unix_ms: Int64
    let elapsed_ns: UInt64
    let latencies_ns: [UInt64]
    let client_resources: ProcessResourceMeasurement

    init(_ config: Configuration, _ batch: BatchResult, _ resources: ProcessResourceMeasurement) {
        client_resources = resources
        payload_bytes = config.size; concurrency = config.workers
        warmup_calls = config.workers * config.warmup
        verified_calls = config.workers * config.calls
        measurement_started_unix_ms = batch.started
        measurement_finished_unix_ms = batch.finished
        elapsed_ns = batch.elapsed; latencies_ns = batch.latencies
    }
}

func executeBenchmark(_ args: [String]) async throws -> RunResult {
    let config = try Configuration(args)
    return try await withGRPCClient(transport: .http2NIOPosix(
        target: .dns(host: config.host, port: config.port),
        transportSecurity: .tls {
            $0.trustRoots = .certificates([.file(path: config.certificate, format: .pem)])
        }
    )) { connection in
        let client = Benchmark_Echo.Client(wrapping: connection)
        let payload = Data((0..<config.size).map { UInt8(($0 * 31 + 7) & 255) })
        _ = try await batch(client, payload, config.workers, config.warmup, false)
        let control = try MeasurementControl.configured()
        try control?.begin()
        let before = try ProcessResourceSnapshot.capture()
        let result = try await batch(client, payload, config.workers, config.calls, true)
        let resources = try ProcessResourceMeasurement(before: before, after: ProcessResourceSnapshot.capture())
        try control?.finish()
        return RunResult(config, result, resources)
    }
}

func batch(
    _ client: Benchmark_Echo.Client<HTTP2ClientTransport.Posix>, _ payload: Data,
    _ workers: Int, _ calls: Int, _ measured: Bool
) async throws -> BatchResult {
    let startedUnixMs = Int64((Date().timeIntervalSince1970 * 1000).rounded(.down))
    let started = DispatchTime.now().uptimeNanoseconds
    let options = callOptions()
    let latencies = try await withThrowingTaskGroup(of: [UInt64].self) { group in
        for _ in 0..<workers {
            group.addTask {
                var times: [UInt64] = []
                if measured { times.reserveCapacity(calls) }
                for _ in 0..<calls {
                    let begin = DispatchTime.now().uptimeNanoseconds
                    let response = try await client.call(.with { $0.value = payload }, options: options)
                    let elapsed = DispatchTime.now().uptimeNanoseconds - begin
                    try verifyPayload(response.value, payload)
                    if measured { times.append(elapsed) }
                }
                return times
            }
        }
        var values: [UInt64] = []
        if measured { values.reserveCapacity(workers * calls) }
        for try await times in group { values.append(contentsOf: times) }
        return values
    }
    let elapsed = DispatchTime.now().uptimeNanoseconds - started
    let finishedUnixMs = Int64((Date().timeIntervalSince1970 * 1000).rounded(.down))
    return BatchResult(started: startedUnixMs, finished: finishedUnixMs, elapsed: elapsed, latencies: latencies)
}

public func benchmarkOutput(_ arguments: [String]) async throws -> Data {
    let result = try await executeBenchmark(arguments)
    return try JSONEncoder().encode(result)
}
