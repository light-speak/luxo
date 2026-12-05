import Foundation
import XCTest
@testable import BenchmarkCore

final class MeasurementPhaseTests: XCTestCase {
    func testPhaseOrderAndReplies() throws {
        let input = Pipe(), output = Pipe()
        input.fileHandleForWriting.write(Data("go\nack\n".utf8))
        let control = MeasurementControl(input: input.fileHandleForReading, output: output.fileHandleForWriting)
        try control.begin()
        try control.finish()
        try output.fileHandleForWriting.close()
        XCTAssertEqual(String(data: output.fileHandleForReading.readDataToEndOfFile(), encoding: .utf8),
                       "{\"benchmark_phase\":\"ready\"}\n{\"benchmark_phase\":\"done\"}\n")
    }

    func testRejectsWrongReplyEOFAndTimeout() throws {
        for reply in ["wrong\n", ""] {
            let input = Pipe(), output = Pipe()
            input.fileHandleForWriting.write(Data(reply.utf8))
            try input.fileHandleForWriting.close()
            let control = MeasurementControl(input: input.fileHandleForReading, output: output.fileHandleForWriting)
            XCTAssertThrowsError(try control.begin())
        }
        let input = Pipe(), output = Pipe()
        let control = MeasurementControl(input: input.fileHandleForReading,
                                         output: output.fileHandleForWriting, timeoutMilliseconds: 1)
        XCTAssertThrowsError(try control.begin())
    }
    func testProcessResourcesAndCounterValidation() throws {
        let snapshot = try ProcessResourceSnapshot.capture()
        XCTAssertGreaterThan(snapshot.residentBytes, 0)
        let before = ProcessResourceSnapshot(cpuNanoseconds: 10, residentBytes: 20)
        let after = ProcessResourceSnapshot(cpuNanoseconds: 15, residentBytes: 12)
        let delta = try ProcessResourceMeasurement(before: before, after: after)
        XCTAssertEqual(delta.cpu_nanoseconds, 5)
        XCTAssertEqual(delta.resident_endpoints_bytes, [20, 12])
        XCTAssertThrowsError(try ProcessResourceMeasurement(before: after, after: before))
    }

    func testSessionUsesWholeResourceDeadline() {
        let config = benchmarkSessionConfiguration()
        XCTAssertEqual(config.timeoutIntervalForRequest, 30)
        XCTAssertEqual(config.timeoutIntervalForResource, 30)
    }
}
