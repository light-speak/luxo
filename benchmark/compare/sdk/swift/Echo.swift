import Foundation
#if LUXO_NIO_BENCHMARK
    import LuxoClient
#else
    @testable import LuxoClient
#endif

struct BatchResult: Encodable {
    let measurement_started_unix_ms: Int64
    let measurement_finished_unix_ms: Int64
    let elapsed_ns: UInt64
    let latencies_ns: [UInt64]
    let verified_calls: Int
    let failed_calls = 0
}
struct RunResult: Encodable {
    let implementation = "luxo"
    #if LUXO_NIO_BENCHMARK
        let transport_backend = "luxonio"
    #else
        let transport_backend = "urlsession"
    #endif
    let platform = "swift-macos"
    let workload = "echo-bytes"
    let connection_mode = "warm"
    let payload_bytes: Int
    let concurrency: Int
    let warmup_calls: Int
    let client_resources: ProcessResourceMeasurement
    let measurement_started_unix_ms: Int64
    let measurement_finished_unix_ms: Int64
    let elapsed_ns: UInt64
    let latencies_ns: [UInt64]
    let verified_calls: Int
    let failed_calls = 0
}

@main enum Echo {
    static func main() async throws {
        let args = CommandLine.arguments
        guard args.count == 7, URL(string: args[1])?.scheme == "https",
            let size = Int(args[3]), (1...1048576).contains(size),
            let workers = Int(args[4]), (1...16).contains(workers),
            let calls = Int(args[5]), (1...1000000).contains(calls),
            let warmup = Int(args[6]), (1...1000000).contains(warmup)
        else {
            throw NSError(domain: "invalid benchmark configuration", code: 1)
        }
        #if LUXO_NIO_BENCHMARK
            try await NIOBenchmarkTransport.withConnection(endpoint: args[1], certificate: args[2]) { transport in
                try await measure(transport, size: size, workers: workers, calls: calls, warmup: warmup)
            }
        #else
            let pem = try String(contentsOfFile: args[2], encoding: .utf8)
            let base64 = pem.split(separator: "\n").filter { !$0.hasPrefix("---") }.joined()
            guard let certificate = Data(base64Encoded: base64) else {
                throw NSError(domain: "invalid certificate", code: 1)
            }
            let session = URLSession(
                configuration: benchmarkSessionConfiguration(), delegate: PinnedTrust(certificate), delegateQueue: nil)
            defer { session.invalidateAndCancel() }
            let transport = try URLSessionTransport(endpoint: args[1], session: session)
            transport.setMode(.binary)
            try await measure(transport, size: size, workers: workers, calls: calls, warmup: warmup)
        #endif
    }

    static func measure(_ transport: any Transport, size: Int, workers: Int, calls: Int, warmup: Int) async throws {
        let client = try LuxoGeneratedClient(transport: transport)
        let payload = Data((0..<size).map { UInt8(($0 * 31 + 7) & 255) })
        _ = try await batch(client, payload, workers, warmup, false)
        let control = try MeasurementControl.configured()
        try control?.begin()
        let before = try ProcessResourceSnapshot.capture()
        let measured = try await batch(client, payload, workers, calls, true)
        let resources = try ProcessResourceMeasurement(before: before, after: ProcessResourceSnapshot.capture())
        try control?.finish()
        let result = RunResult(
            payload_bytes: size, concurrency: workers,
            warmup_calls: workers * warmup, client_resources: resources,
            measurement_started_unix_ms: measured.measurement_started_unix_ms,
            measurement_finished_unix_ms: measured.measurement_finished_unix_ms,
            elapsed_ns: measured.elapsed_ns,
            latencies_ns: measured.latencies_ns, verified_calls: measured.verified_calls)
        let output = try JSONEncoder().encode(result)
        FileHandle.standardOutput.write(output)
        FileHandle.standardOutput.write(Data([10]))
    }
}

func batch(
    _ client: LuxoGeneratedClient, _ payload: Data, _ workers: Int,
    _ calls: Int, _ measured: Bool
) async throws -> BatchResult {
    let startedUnixMs = Int64((Date().timeIntervalSince1970 * 1000).rounded(.down))
    let started = DispatchTime.now().uptimeNanoseconds
    let latencies = try await withThrowingTaskGroup(of: [UInt64].self) { group in
        for _ in 0..<workers {
            group.addTask {
                var times: [UInt64] = []
                if measured { times.reserveCapacity(calls) }
                for _ in 0..<calls {
                    let begin = DispatchTime.now().uptimeNanoseconds
                    let actual = try await client.echo(data: payload)
                    let elapsed = DispatchTime.now().uptimeNanoseconds - begin
                    guard actual == payload else { throw NSError(domain: "response mismatch", code: 1) }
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
    return BatchResult(
        measurement_started_unix_ms: startedUnixMs, measurement_finished_unix_ms: finishedUnixMs,
        elapsed_ns: elapsed,
        latencies_ns: latencies, verified_calls: workers * calls)
}
