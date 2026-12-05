import benchmark.EchoGrpcKt
import com.google.protobuf.ByteString
import com.google.protobuf.BytesValue
import io.grpc.ManagedChannel
import io.grpc.netty.shaded.io.grpc.netty.GrpcSslContexts
import io.grpc.netty.shaded.io.grpc.netty.NettyChannelBuilder
import kotlinx.coroutines.async
import kotlinx.coroutines.awaitAll
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.runBlocking
import kotlinx.serialization.json.*
import java.io.File
import java.net.URI
import java.util.concurrent.TimeUnit

fun main(args: Array<String>) = runBlocking {
    require(args.size == 6) { "endpoint certificate size concurrency calls-per-worker warmup-per-worker" }
    val size = args[2].toInt()
    val concurrency = args[3].toInt()
    val calls = args[4].toInt()
    val warmup = args[5].toInt()
    require(size in 1..1048576 && concurrency in 1..16 && calls > 0 && warmup > 0)
    val channel = trustedChannel(args[0], File(args[1]))
    val client = EchoGrpcKt.EchoCoroutineStub(channel)
    val payload = ByteArray(size) { (it * 31 + 7).toByte() }
    try {
        batch(client, payload, concurrency, warmup, false)
        val result = measurePhase { batch(client, payload, concurrency, calls, true) }
        println(buildJsonObject {
            put("implementation", "grpc"); put("platform", "kotlin-jvm")
            put("runtime", System.getProperty("java.version")); put("workload", "echo-bytes")
            put("payload_bytes", size); put("transport", "h2-tls"); put("connection_mode", "warm")
            put("concurrency", concurrency); put("warmup_calls", concurrency.toLong() * warmup)
            result.forEach { (key, value) -> put(key, value) }
        })
    } finally {
        channel.shutdownNow().awaitTermination(5, TimeUnit.SECONDS)
    }
}

internal fun trustedChannel(address: String, certificate: File): ManagedChannel {
    val endpoint = URI(address)
    require(endpoint.scheme == "https" && !endpoint.host.isNullOrEmpty() && endpoint.userInfo == null)
    val tls = GrpcSslContexts.forClient().trustManager(certificate).build()
    return NettyChannelBuilder.forAddress(endpoint.host, if (endpoint.port < 0) 443 else endpoint.port)
        .sslContext(tls).disableRetry().build()
}

internal suspend fun batch(client: EchoGrpcKt.EchoCoroutineStub, payload: ByteArray,
                           concurrency: Int, calls: Int, measured: Boolean): JsonObject = coroutineScope {
    val total = Math.multiplyExact(concurrency, calls)
    val latencies = LongArray(if (measured) total else 0)
    // Validate in the response's native representation without a per-byte API loop.
    val expected = ByteString.copyFrom(payload)
    val startedUnixMs = System.currentTimeMillis()
    val started = System.nanoTime()
    (0 until concurrency).map { worker -> async {
        repeat(calls) { index ->
            val begin = System.nanoTime()
            val request = BytesValue.newBuilder().setValue(ByteString.copyFrom(payload)).build()
            val actual = client.withDeadlineAfter(30, TimeUnit.SECONDS).call(request).value
            val elapsed = System.nanoTime() - begin
            check(actual == expected) { "response mismatch" }
            if (measured) latencies[worker * calls + index] = elapsed
        }
    } }.awaitAll()
    val elapsed = System.nanoTime() - started
    val finishedUnixMs = System.currentTimeMillis()
    buildJsonObject {
        put("measurement_started_unix_ms", startedUnixMs)
        put("measurement_finished_unix_ms", finishedUnixMs)
        put("elapsed_ns", elapsed); put("verified_calls", total); put("failed_calls", 0)
        putJsonArray("latencies_ns") { latencies.forEach { add(it) } }
    }
}
