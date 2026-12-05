import Foundation
import XCTest
@testable import BenchmarkCore

final class ValidationTests: XCTestCase {
    func testExplicitDeadlineAndEndpointValidation() throws {
        XCTAssertEqual(callOptions().timeout, .seconds(30))
        let valid = ["https://localhost:8080", "server.crt", "32", "8", "10", "2"]
        XCTAssertEqual(try Configuration(valid).workers, 8)
        for address in ["http://localhost", "https://user:password@localhost", "https://localhost/path"] {
            var invalid = valid
            invalid[0] = address
            XCTAssertThrowsError(try Configuration(invalid))
        }
        var invalid = valid
        invalid[3] = "17"
        XCTAssertThrowsError(try Configuration(invalid))
    }

    func testRejectsMissingAndCorruptBytes() throws {
        let expected = Data([7, 38, 69])
        XCTAssertNoThrow(try verifyPayload(expected, expected))
        XCTAssertThrowsError(try verifyPayload(Data([7, 38]), expected))
        XCTAssertThrowsError(try verifyPayload(Data([7, 38, 70]), expected))
    }
}
