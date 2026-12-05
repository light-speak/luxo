import Foundation
import BenchmarkCore

@main enum Echo {
    static func main() async throws {
        let output = try await benchmarkOutput(Array(CommandLine.arguments.dropFirst()))
        FileHandle.standardOutput.write(output)
        FileHandle.standardOutput.write(Data([10]))
    }
}
