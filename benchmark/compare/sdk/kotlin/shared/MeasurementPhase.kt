import java.lang.management.ManagementFactory
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.add
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.put
import kotlinx.serialization.json.putJsonArray
import java.io.BufferedReader
import java.io.PrintStream
import java.util.concurrent.CompletableFuture
import java.util.concurrent.TimeUnit

// Used only by benchmark fixtures, outside the measured batch.
internal class MeasurementControl(
    private val input: BufferedReader = System.`in`.bufferedReader(),
    private val output: PrintStream = System.out,
) {
    fun begin() = exchange("ready", "go")
    fun finish() = exchange("done", "ack")

    private fun exchange(phase: String, expected: String) {
        output.println("{\"benchmark_phase\":\"$phase\"}")
        output.flush()
        val reply = CompletableFuture.supplyAsync { input.readLine() }
        try {
            check(reply.get(30, TimeUnit.SECONDS) == expected) { "invalid benchmark phase response" }
        } finally {
            reply.cancel(true)
        }
    }
}

internal suspend fun measurePhase(measure: suspend () -> JsonObject): JsonObject {
    val mode = System.getenv("LUXO_BENCH_PHASE_CONTROL") ?: return measureResources(measure)
    require(mode == "1") { "invalid benchmark phase mode" }
    val control = MeasurementControl()
    control.begin()
    val result = measureResources(measure)
    control.finish()
    return result
}

internal data class ProcessResources(val cpuNanos: Long, val heapBytes: Long)
internal data class ResourceDelta(val cpuNanos: Long, val heapEndpoints: List<Long>)

internal fun processResources(): ProcessResources {
    val cpu = ProcessHandle.current().info().totalCpuDuration().orElseThrow {
        IllegalStateException("process CPU accounting unavailable")
    }.toNanos()
    return ProcessResources(cpu, ManagementFactory.getMemoryMXBean().heapMemoryUsage.used)
}

internal fun resourceDelta(before: ProcessResources, after: ProcessResources): ResourceDelta {
    check(before.cpuNanos >= 0 && after.cpuNanos >= before.cpuNanos) { "invalid process CPU counters" }
    check(before.heapBytes >= 0 && after.heapBytes >= 0) { "invalid JVM heap counters" }
    return ResourceDelta(after.cpuNanos - before.cpuNanos, listOf(before.heapBytes, after.heapBytes))
}

private suspend fun measureResources(measure: suspend () -> JsonObject): JsonObject {
    val before = processResources()
    val result = measure()
    val delta = resourceDelta(before, processResources())
    return buildJsonObject {
        result.forEach { (key, value) -> put(key, value) }
        put("client_process_cpu_ns", delta.cpuNanos)
        putJsonArray("client_heap_endpoints_bytes") { delta.heapEndpoints.forEach { add(it) } }
    }
}
