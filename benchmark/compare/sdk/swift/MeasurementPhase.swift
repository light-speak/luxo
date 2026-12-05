import Foundation
import Darwin

enum MeasurementPhaseError: Error { case invalidMode, invalidReply, timeout, io }

// Benchmark-only control; no calls are added inside the measured batch.
struct MeasurementControl {
    let input: FileHandle
    let output: FileHandle
    var timeoutMilliseconds: Int32 = 30_000

    static func configured() throws -> Self? {
        guard let mode = ProcessInfo.processInfo.environment["LUXO_BENCH_PHASE_CONTROL"] else { return nil }
        guard mode == "1" else { throw MeasurementPhaseError.invalidMode }
        return Self(input: .standardInput, output: .standardOutput)
    }

    func begin() throws { try exchange("ready", "go") }
    func finish() throws { try exchange("done", "ack") }

    private func exchange(_ phase: String, _ command: String) throws {
        try output.write(contentsOf: Data("{\"benchmark_phase\":\"\(phase)\"}\n".utf8))
        let deadline = DispatchTime.now().uptimeNanoseconds + UInt64(timeoutMilliseconds) * 1_000_000
        for expected in (command + "\n").utf8 {
            try waitReadable(deadline)
            var actual: UInt8 = 0
            guard Darwin.read(input.fileDescriptor, &actual, 1) == 1, actual == expected else {
                throw MeasurementPhaseError.invalidReply
            }
        }
    }

    private func waitReadable(_ deadline: UInt64) throws {
        while true {
            let now = DispatchTime.now().uptimeNanoseconds
            guard now < deadline else { throw MeasurementPhaseError.timeout }
            let remaining = Int32(min(UInt64(Int32.max), (deadline - now + 999_999) / 1_000_000))
            var descriptor = pollfd(fd: input.fileDescriptor, events: Int16(POLLIN), revents: 0)
            let ready = Darwin.poll(&descriptor, 1, remaining)
            if ready > 0 { return }
            if ready == 0 { throw MeasurementPhaseError.timeout }
            if errno != EINTR { throw MeasurementPhaseError.io }
        }
    }
}

struct ProcessResourceSnapshot {
    let cpuNanoseconds: UInt64
    let residentBytes: UInt64

    static func capture() throws -> Self {
        var usage = rusage()
        guard getrusage(RUSAGE_SELF, &usage) == 0 else { throw MeasurementPhaseError.io }
        var info = mach_task_basic_info()
        var count = mach_msg_type_number_t(MemoryLayout<mach_task_basic_info>.size / MemoryLayout<integer_t>.size)
        let result = withUnsafeMutablePointer(to: &info) { pointer in
            pointer.withMemoryRebound(to: integer_t.self, capacity: Int(count)) {
                task_info(mach_task_self_, task_flavor_t(MACH_TASK_BASIC_INFO), $0, &count)
            }
        }
        guard result == KERN_SUCCESS, usage.ru_utime.tv_sec >= 0, usage.ru_stime.tv_sec >= 0 else {
            throw MeasurementPhaseError.io
        }
        let cpu = UInt64(usage.ru_utime.tv_sec + usage.ru_stime.tv_sec) * 1_000_000_000
            + UInt64(usage.ru_utime.tv_usec + usage.ru_stime.tv_usec) * 1_000
        return Self(cpuNanoseconds: cpu, residentBytes: UInt64(info.resident_size))
    }
}

// Whole-process counters around the batch, not exact per-request CPU or allocation totals.
struct ProcessResourceMeasurement: Encodable {
    let cpu_nanoseconds: UInt64
    let resident_endpoints_bytes: [UInt64]

    init(before: ProcessResourceSnapshot, after: ProcessResourceSnapshot) throws {
        guard after.cpuNanoseconds >= before.cpuNanoseconds,
              before.residentBytes > 0, after.residentBytes > 0 else { throw MeasurementPhaseError.io }
        cpu_nanoseconds = after.cpuNanoseconds - before.cpuNanoseconds
        resident_endpoints_bytes = [before.residentBytes, after.residentBytes]
    }
}

func benchmarkSessionConfiguration() -> URLSessionConfiguration {
    let configuration = URLSessionConfiguration.default
    configuration.timeoutIntervalForRequest = 30
    configuration.timeoutIntervalForResource = 30
    return configuration
}
