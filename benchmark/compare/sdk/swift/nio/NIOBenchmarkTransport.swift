import LuxoClient
import LuxoNIO

/// Owns the benchmark connection lifetime. Requests use the SDK transport.
enum NIOBenchmarkTransport {
    static func withConnection(
        endpoint: String, certificate: String,
        operation: @Sendable (NIOHTTPTransport) async throws -> Void
    ) async throws {
        let transport = try await NIOHTTPTransport.connect(endpoint: endpoint, trustRootsFile: certificate)
        transport.setMode(.binary)
        do {
            try await operation(transport)
            try await transport.close()
        } catch {
            try? await transport.close()
            throw error
        }
    }
}
