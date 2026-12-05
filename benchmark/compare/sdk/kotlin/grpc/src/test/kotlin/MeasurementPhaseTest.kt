import java.io.ByteArrayOutputStream
import java.io.PrintStream
import org.junit.jupiter.api.Assertions.*
import org.junit.jupiter.api.Test

class MeasurementPhaseTest {
    @Test fun phaseOrderAndResult() {
        val output = ByteArrayOutputStream()
        val control = MeasurementControl("go\nack\n".reader().buffered(), PrintStream(output))
        control.begin()
        control.finish()
        assertEquals(listOf("{\"benchmark_phase\":\"ready\"}", "{\"benchmark_phase\":\"done\"}"), output.toString().trim().lines())
    }
    @Test fun wrongReplyAndEOF() {
        for (input in listOf("wrong\n", "")) {
            val control = MeasurementControl(input.reader().buffered(), PrintStream(ByteArrayOutputStream()))
            assertThrows(IllegalStateException::class.java) { control.begin() }
        }
    }
    @Test fun resourceCountersAndValidation() {
        val current = processResources()
        assertTrue(current.cpuNanos >= 0)
        assertTrue(current.heapBytes >= 0)
        val result = resourceDelta(ProcessResources(100, 32), ProcessResources(150, 16))
        assertEquals(50, result.cpuNanos)
        assertEquals(listOf(32L, 16L), result.heapEndpoints)
        assertThrows(IllegalStateException::class.java) {
            resourceDelta(ProcessResources(100, 32), ProcessResources(99, 16))
        }
        assertThrows(IllegalStateException::class.java) {
            resourceDelta(ProcessResources(100, -1), ProcessResources(150, 16))
        }
    }
}
