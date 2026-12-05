import benchmark.EchoGrpcKt
import com.google.protobuf.BytesValue
import com.google.protobuf.ByteString
import io.grpc.Context
import io.grpc.netty.shaded.io.grpc.netty.NettyServerBuilder
import kotlinx.coroutines.runBlocking
import org.junit.jupiter.api.Assertions.*
import org.junit.jupiter.api.Test
import java.io.File
import java.util.concurrent.TimeUnit

class EchoTest {
    @Test
    fun verifiedTLSDeadlineAndCorruptResponse() = runBlocking<Unit> {
        val directory = System.getenv("TEST_TLS_DIR")
        require(!directory.isNullOrEmpty()) { "TEST_TLS_DIR required" }
        val certificate = File(directory, "server.crt")
        var corrupt: ByteString? = null
        val deadlines = java.util.concurrent.ConcurrentLinkedQueue<Long>()
        val service = object : EchoGrpcKt.EchoCoroutineImplBase() {
            override suspend fun call(request: BytesValue): BytesValue {
                deadlines.add(requireNotNull(Context.current().deadline).timeRemaining(TimeUnit.SECONDS))
                return corrupt?.let { BytesValue.newBuilder().setValue(it).build() } ?: request
            }
        }
        val server = NettyServerBuilder.forPort(0)
            .useTransportSecurity(certificate, File(directory, "server.key"))
            .addService(service).build().start()
        val channel = trustedChannel("https://localhost:${server.port}", certificate)
        try {
            val client = EchoGrpcKt.EchoCoroutineStub(channel)
            val payload = byteArrayOf(7, 38, 69)
            val result = batch(client, payload, 2, 3, true)
            assertEquals("6", result["verified_calls"].toString())
            assertEquals(6, deadlines.size)
            assertTrue(deadlines.all { it in 27..30 })
            for (bytes in listOf(byteArrayOf(0), byteArrayOf(0, 38, 69), byteArrayOf(7, 0, 69), byteArrayOf(7, 38, 0))) {
                corrupt = ByteString.copyFrom(bytes)
                assertThrows(IllegalStateException::class.java) {
                    runBlocking { batch(client, payload, 1, 1, true) }
                }
            }
        } finally {
            channel.shutdownNow().awaitTermination(5, TimeUnit.SECONDS)
            server.shutdownNow().awaitTermination(5, TimeUnit.SECONDS)
        }
    }
}
