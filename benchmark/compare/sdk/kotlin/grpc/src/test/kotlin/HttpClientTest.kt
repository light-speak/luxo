import org.junit.jupiter.api.Assertions.*
import org.junit.jupiter.api.Test
import java.io.File

class HttpClientTest {
    @Test
    fun luxoTrustConfigurationPreservesProvidedClientResources() {
        val directory = requireNotNull(System.getenv("TEST_TLS_DIR"))
        val pool = okhttp3.ConnectionPool()
        val builder = okhttp3.OkHttpClient.Builder().connectionPool(pool)
        val client = trustedClient(File(directory, "server.crt").path, builder)
        try {
            assertSame(pool, client.connectionPool)
        } finally {
            client.dispatcher.executorService.shutdownNow()
            client.connectionPool.evictAll()
        }
    }

    @Test
    fun luxoComparisonUsesThirtySecondCallBudget() {
        val directory = requireNotNull(System.getenv("TEST_TLS_DIR"))
        val client = trustedClient(File(directory, "server.crt").path)
        try {
            assertEquals(30000, client.callTimeoutMillis)
            assertEquals(30000, client.connectTimeoutMillis)
            assertEquals(30000, client.readTimeoutMillis)
            assertEquals(30000, client.writeTimeoutMillis)
            assertFalse(client.retryOnConnectionFailure)
            assertEquals(16, client.dispatcher.maxRequests)
            assertEquals(16, client.dispatcher.maxRequestsPerHost)
        } finally {
            client.dispatcher.executorService.shutdownNow()
            client.connectionPool.evictAll()
        }
    }
}
