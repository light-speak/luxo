package com.luxo.gradle

import java.io.File
import java.nio.file.Files
import java.util.Properties
import java.util.concurrent.TimeUnit
import kotlin.test.Test
import kotlin.test.assertContains
import kotlin.test.assertEquals
import kotlin.test.assertFalse

class BuildEnvironmentTest {
    private enum class Outcome(val suffix: String) { SUCCESS(""), UP_TO_DATE(" UP-TO-DATE"), FROM_CACHE(" FROM-CACHE") }

    private val fixtureLauncher by lazy {
        val source = File(System.getProperty("luxo.testRootProjectDir"))
        val settings = Properties().apply {
            File(source, "gradle/wrapper/gradle-wrapper.properties").inputStream().use(::load)
        }
        val distribution = settings.getProperty("distributionUrl").substringAfterLast('/')
        val version = System.getProperty("luxo.testGradleVersion")
        check(distribution == "gradle-$version-bin.zip" || distribution == "gradle-$version-all.zip") {
            "Fixture requires the Gradle version in $distribution, but the owning build uses $version"
        }
        val windows = System.getProperty("os.name").startsWith("Windows")
        val home = File(System.getProperty("luxo.testGradleHome"))
        val executable = File(home, if (windows) "bin/gradle.bat" else "bin/gradle")
        check(executable.isFile) { "Missing Gradle launcher: $executable" }
        if (windows) listOf("cmd", "/c", executable.absolutePath) else listOf(executable.absolutePath)
    }

    @Test
    fun `owned network tests execute for every enabled fixture while ordinary tests stay incremental`() {
        withProject { project ->
            val environment = environment()
            assertInvocation(project, environment, Outcome.SUCCESS, 1)
            assertInvocation(project, environment, Outcome.UP_TO_DATE, 1)
            environment["LUXO_WS_RENEWAL_URL"] = "http://127.0.0.1:1"
            environment["LUXO_WS_RENEWAL_STREAM"] = "1"
            assertInvocation(project, environment, Outcome.SUCCESS, 2)
            assertInvocation(project, environment, Outcome.SUCCESS, 3)
            environment["LUXO_WS_RENEWAL_URL"] = "http://127.0.0.1:2"
            environment["LUXO_WS_RENEWAL_STREAM"] = "0"
            assertInvocation(project, environment, Outcome.SUCCESS, 4)
            environment.remove("LUXO_WS_RENEWAL_URL"); environment.remove("LUXO_WS_RENEWAL_STREAM")
            assertInvocation(project, environment, Outcome.FROM_CACHE, 4)
            assertInvocation(project, environment, Outcome.UP_TO_DATE, 4)
        }
    }

    @Test
    fun `shared protocol corpus changes invalidate test execution and cached results`() {
        withProject { project ->
            val environment = environment()
            val corpus = File(project, "../../pkg/lux/codec/testdata/protocol-v1.json")
            val original = corpus.readBytes()
            val changed = "{\"audit\":true}".toByteArray()
            assertFalse(original.contentEquals(changed))
            assertInvocation(project, environment, Outcome.SUCCESS, 1)
            assertInvocation(project, environment, Outcome.UP_TO_DATE, 1)
            corpus.writeBytes(changed)
            assertInvocation(project, environment, Outcome.SUCCESS, 2)
            assertInvocation(project, environment, Outcome.UP_TO_DATE, 2)
            corpus.writeBytes(original)
            assertInvocation(project, environment, Outcome.FROM_CACHE, 2)
            corpus.writeText("{")
            val failed = run(project, environment, expectedExit = 1)
            assertContains(failed.lineSequence().toList(), "> Task :test FAILED", failed)
            assertContains(File(project, "build/test-results/test/TEST-FixtureInvocationTest.xml").readText(),
                "JsonDecodingException")
            assertEquals(2, File(project, "invocations.txt").readLines().size)
        }
    }

    private fun environment() = System.getenv().toMutableMap().apply {
        remove("LUXO_WS_RENEWAL_URL"); remove("LUXO_WS_RENEWAL_STREAM")
    }

    private fun withProject(block: (File) -> Unit) {
        val source = File(System.getProperty("luxo.testRootProjectDir")).canonicalFile
        val temporary = File(source, ".tmp").apply { mkdirs() }.canonicalFile
        check(temporary.parentFile == source)
        val scratch = Files.createTempDirectory(temporary.toPath(), "test-environment-").toFile()
        val project = File(scratch, "packages/kotlin")
        AutoCloseable {
            check(scratch.canonicalFile.parentFile == temporary)
            stopFixtureDaemon(project)
            Files.walk(scratch.toPath()).use { paths ->
                paths.sorted(Comparator.reverseOrder()).forEach { Files.delete(it) }
            }
        }.use {
            prepare(source, scratch, project)
            block(project)
        }
    }

    private fun prepare(source: File, scratch: File, project: File) {
        check(project.mkdirs())
        File(source, "build.gradle.kts").copyTo(File(project, "build.gradle.kts"))
        File(project, "settings.gradle.kts").writeText(File(source, "settings.gradle.kts").readText()
            .replace("include(\"gradle-plugin\")", "") + "\nbuildCache { local { directory = file(\".tmp/build-cache\") } }\n")
        val catalog = File(project, "gradle/libs.versions.toml").apply { parentFile.mkdirs() }
        File(source, "gradle/libs.versions.toml").copyTo(catalog)
        File(source, "../../VERSION").copyTo(File(scratch, "VERSION"))
        val corpus = File(scratch, "pkg/lux/codec/testdata/protocol-v1.json").apply { parentFile.mkdirs() }
        File(source, "../../pkg/lux/codec/testdata/protocol-v1.json").copyTo(corpus)
        File(project, "gradle.properties").writeText(
            "org.gradle.jvmargs=-Xmx512m -Djava.io.tmpdir=${scratch.absolutePath}\norg.gradle.daemon.idletimeout=30000\n")
        File(project, "src/test/kotlin/FixtureInvocationTest.kt").apply { parentFile.mkdirs() }.writeText("""
            import java.io.File
            import kotlin.test.Test
            import kotlinx.serialization.json.Json
            class FixtureInvocationTest {
                @Test fun recordsInvocation() {
                    Json.parseToJsonElement(File("../../pkg/lux/codec/testdata/protocol-v1.json").readText())
                    val renewal = listOf("LUXO_WS_RENEWAL_URL", "LUXO_WS_RENEWAL_STREAM")
                        .joinToString("\t") { System.getenv(it).orEmpty() }
                    File("invocations.txt").appendText(renewal + System.lineSeparator())
                }
            }
        """.trimIndent())
    }

    private fun assertInvocation(project: File, environment: Map<String, String>, outcome: Outcome, count: Int) {
        val result = run(project, environment)
        assertContains(result.lineSequence().toList(), "> Task :test" + outcome.suffix, result)
        val invocations = File(project, "invocations.txt").readLines()
        assertEquals(count, invocations.size, result)
        if (outcome == Outcome.SUCCESS) {
            val expected = listOf("LUXO_WS_RENEWAL_URL", "LUXO_WS_RENEWAL_STREAM")
                .joinToString("\t") { environment[it].orEmpty() }
            assertEquals(expected, invocations.last(), result)
        }
    }

    private fun run(project: File, environment: Map<String, String>, expectedExit: Int = 0): String =
        runGradle(project, environment, expectedExit, listOf("test", "--daemon", "--build-cache",
            "-Pkotlin.compiler.execution.strategy=in-process"))

    private fun fixtureDaemonRegistry(project: File) = File(project, ".tmp/fixture-daemons")

    private fun stopFixtureDaemon(project: File) {
        val registry = fixtureDaemonRegistry(project)
        if (!registry.isDirectory) return
        check(registry.canonicalFile == registry.absoluteFile)
        val daemonLog = Regex("""daemon-([1-9][0-9]*)\.out\.log""")
        val daemons = registry.walkTopDown().mapNotNull { file ->
            val pid = daemonLog.matchEntire(file.name)?.groupValues?.get(1)?.toLongOrNull()
                ?: return@mapNotNull null
            val daemon = ProcessHandle.of(pid).orElse(null) ?: return@mapNotNull null
            val started = daemon.info().startInstant().orElse(null)
            if (started == null) {
                check(!daemon.isAlive) { "Could not verify fixture daemon $pid" }
                return@mapNotNull null
            }
            // A process started after the last daemon log write owns a reused PID.
            daemon.takeUnless { started.isAfter(Files.getLastModifiedTime(file.toPath()).toInstant()) }
        }.toList()
        runGradle(project, environment(), 0, listOf("--stop"))
        // Gradle may acknowledge the stop while JVM shutdown hooks still use the fixture.
        for (daemon in daemons) {
            daemon.onExit().get(15, TimeUnit.SECONDS)
        }
    }

    private fun runGradle(project: File, environment: Map<String, String>, expectedExit: Int, arguments: List<String>): String {
        // The dependency cache is shared with the owning build. The daemon
        // registry belongs only to this fixture, including when stopping it.
        val options = listOf("--offline", "--console=plain", "--no-watch-fs",
            "--gradle-user-home", System.getProperty("luxo.testGradleUserHome"),
            "-Dorg.gradle.daemon.registry.base=${fixtureDaemonRegistry(project).absolutePath}")
        val logName = if ("--stop" in arguments) "stop" else "invocation"
        val log = File(project, ".tmp/$logName.log").apply { parentFile.mkdirs() }
        val builder = ProcessBuilder(fixtureLauncher + options + arguments).directory(project).redirectErrorStream(true).redirectOutput(log)
        builder.environment().apply { clear(); putAll(environment) }
        val process = builder.start()
        try {
            check(process.waitFor(120, TimeUnit.SECONDS)) { log.readText() }
            assertEquals(expectedExit, process.exitValue(), log.readText())
            return log.readText()
        } finally {
            if (process.isAlive) {
                process.descendants().forEach { it.destroyForcibly() }
                process.destroyForcibly().waitFor(5, TimeUnit.SECONDS)
            }
        }
    }
}
