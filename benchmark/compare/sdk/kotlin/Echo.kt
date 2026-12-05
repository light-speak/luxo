import com.luxo.client.OkHttpTransport
import com.luxo.client.TransportMode
import com.luxo.client.defaultHTTPClient
import probe.LuxoClient
import kotlinx.coroutines.*
import kotlinx.serialization.json.*
import java.net.URI

fun main(args: Array<String>) = runBlocking {
    require(args.size == 6) { "endpoint certificate size concurrency calls-per-worker warmup-per-worker" }
    val size = args[2].toInt()
    val concurrency = args[3].toInt()
    val calls = args[4].toInt()
    val warmup = args[5].toInt()
    require(URI(args[0]).scheme == "https" && size in 1..1048576 && concurrency in 1..16 && calls > 0 && warmup > 0)
    val http = trustedClient(args[1], defaultHTTPClient(30, 16).newBuilder())
    val client = LuxoClient(OkHttpTransport(args[0], client = http, mode = TransportMode.BINARY))
    val payload = ByteArray(size) { (it * 31 + 7).toByte() }
    try {
        batch(client, payload, concurrency, warmup, false)
        val measured = measurePhase { batch(client, payload, concurrency, calls, true) }
        println(buildJsonObject {
            put("implementation", "luxo"); put("platform", "kotlin-jvm")
            put("runtime", System.getProperty("java.version")); put("workload", "echo-bytes")
            put("payload_bytes", size); put("connection_mode", "warm")
            put("http_configuration", "sdk-default-pinned-ca-no-retry")
            put("concurrency", concurrency); put("warmup_calls", concurrency.toLong() * warmup)
            measured.forEach { (key, value) -> put(key, value) }
        })
    } finally {
        http.dispatcher.executorService.shutdownNow()
        http.connectionPool.evictAll()
    }
}

private suspend fun batch(client: LuxoClient, payload: ByteArray, concurrency: Int,
                          calls: Int, measured: Boolean): JsonObject = coroutineScope {
    val total = Math.multiplyExact(concurrency, calls)
    val latencies = LongArray(if (measured) total else 0)
    val startedUnixMs = System.currentTimeMillis()
    val started = System.nanoTime()
    (0 until concurrency).map { worker -> async {
        repeat(calls) { index ->
            val begin = System.nanoTime()
            val actual = client.echo(data = payload)
            val elapsed = System.nanoTime() - begin
            check(actual.contentEquals(payload)) { "response mismatch" }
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
