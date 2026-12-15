package com.luxo.client

import java.util.concurrent.atomic.AtomicInteger
import java.util.concurrent.atomic.AtomicLong
import kotlinx.coroutines.*
import kotlinx.coroutines.channels.Channel
import kotlinx.serialization.json.*
import kotlin.test.*

class WebSocketResumeTest {
    @Test
    fun drainQueuesNewWorkAndPreservesAcceptedResponses() = runBlocking {
        for (mode in TransportMode.entries) withTransport(mode, reconnect = true) { transport, client ->
            val old = client.socket
            val accepted = async(start = CoroutineStart.UNDISPATCHED) { transport.call("watch") }
            val output = mutableListOf<List<Byte>>()
            old.onBinary = { output += it.toByteArray().toList() }
            repeat(2) { old.receive(byteArrayOf(0x20)) }
            assertEquals(listOf(listOf(0x21.toByte())), output)
            val queued = async(start = CoroutineStart.UNDISPATCHED) { transport.call("watch") }
            val stream = async(start = CoroutineStart.UNDISPATCHED) { transport.subscribe("watch", ::value) {} }
            val cancelled = async(start = CoroutineStart.UNDISPATCHED) { transport.call("watch") }
            cancelled.cancelAndJoin()
            assertEquals(2, old.sent)
            reply(old, mode, 1, 8)
            assertEquals(8, value(accepted.await()))
            old.closing(1012)
            while (client.socket === old) delay(1)
            val next = client.socket
            next.onText = { text ->
                val message = Json.parseToJsonElement(text).jsonObject
                if ("\$api" in message) reply(next, mode, message.getValue("\$id").jsonPrimitive.int, 9)
                if ("\$sub" in message) next.receive("{\"\$sub\":${message.getValue("\$id")},\"ok\":true}")
            }
            next.onBinary = { data ->
                when (data[0].toInt()) {
                    1 -> reply(next, mode, data[1].toInt(), 9)
                    0x10 -> next.receive(byteArrayOf(0x13, data[1]))
                }
            }
            next.open()
            old.receive(byteArrayOf(0x20))
            assertEquals(9, value(queued.await()))
            stream.await().invoke()
            assertEquals(3, next.sent)
            assertEquals(2, old.sent)
        }
    }

    @Test
    fun drainDuringEncodingNeverSendsOrEncodesTwice() = runBlocking {
        for (mode in TransportMode.entries) withTransport(mode) { transport, client ->
            val old = client.socket
            val encodings = AtomicInteger()
            val request = object : GeneratedRequest {
                override val apiID = 77
                override fun toJSONParameters(): Map<String, Any?> {
                    encodings.incrementAndGet()
                    old.receive(byteArrayOf(0x20))
                    return emptyMap()
                }
                override fun writeParameters(encoder: LuxoEncoder) {
                    encodings.incrementAndGet()
                    old.receive(byteArrayOf(0x20))
                }
            }
            val pending = async(start = CoroutineStart.UNDISPATCHED) { transport.call("watch", request) }
            assertEquals(1, old.sent)
            old.closing(1012)
            while (client.socket === old) delay(1)
            val next = client.socket
            next.onText = { reply(next, mode, 1, 7) }
            next.onBinary = { reply(next, mode, 1, 7) }
            next.open()
            assertEquals(7, value(pending.await()))
            assertEquals(1, next.sent)
            assertEquals(1, encodings.get())
        }
    }

    private fun reply(socket: TestSocket, mode: TransportMode, id: Int, data: Int) {
        if (mode == TransportMode.JSON) socket.receive("{\"\$id\":$id,\"data\":$data}")
        else socket.receive(byteArrayOf(2, id.toByte(), data.toByte()))
    }

    @Test
    fun drainDoesNotCarryWorkAcrossCredentialsCloseOrTimeout() = runBlocking {
        for (cause in listOf("credentials", "close", "timeout", "malformed")) {
            withTransport(TransportMode.JSON, timeout = 150) { transport, client ->
                val socket = client.socket
                socket.receive(byteArrayOf(0x20))
                val waiting = async(start = CoroutineStart.UNDISPATCHED) {
                    assertFailsWith<LuxoError> { transport.call("watch") }
                }
                assertEquals(1, socket.sent)
                when (cause) {
                    "credentials" -> transport.setToken("someone-else")
                    "close" -> transport.close()
                    "malformed" -> socket.receive(byteArrayOf(0x20, 1))
                }
                assertEquals(when (cause) {
                    "credentials" -> "CancelledError"
                    "close" -> "ConnectionError"
                    "malformed" -> "ParseError"
                    else -> "TimeoutError"
                }, waiting.await().error)
                assertSame(socket, client.socket)
                assertEquals(1, socket.sent)
            }
        }
    }

    @Test
    fun closingRetiresCursorBeforeResumingPendingCallers() = runBlocking {
        withTransport(TransportMode.JSON) { transport, client ->
            val socket = client.socket
            val paused = CompletableDeferred<CancellableContinuation<Long>>()
            acknowledge(socket, Channel(Channel.UNLIMITED))
            val cancel = subscribe(transport, {
                if (socket.sent == 0) 0L else suspendCancellableCoroutine { paused.complete(it) }
            }) { fail("failure after close") }
            restart(socket, TransportMode.JSON, 1)
            val cursor = paused.await()
            val caller = async(Dispatchers.Unconfined) {
                assertFailsWith<LuxoError> { transport.call("watch") }
                cursor.isCancelled
            }
            transport.close()
            assertTrue(caller.await())
            cancel()
        }
    }

    @Test
    fun drainNegotiationPreservesNativeUrlParsing() {
        val client = TestSocketClient()
        try {
            for (suffix in listOf(
                "", "?", "?#fragment", "#opaque?token=fake", "/a%2Fb   ",
                "?flag&flag=&room=a%20b&room=a+b&%74oken=one&token=two#luxo_drain=0",
                "?bad%Q=1&legacy%FF=x&payload=x%26luxo_drain%3D0&x=%2f%3D  ",
            )) {
                val endpoint = "ws://localhost/luvia$suffix"
                val original = okhttp3.Request.Builder().url(endpoint).build().url
                val transport = LuxoWebSocket(endpoint, client, autoReconnect = false)
                try {
                    transport.connect()
                    val actual = client.socket.request().url
                    assertEquals(original.encodedPath, actual.encodedPath, suffix)
                    assertEquals(original.encodedFragment, actual.encodedFragment, suffix)
                    val query = original.encodedQuery?.takeIf { it.isNotEmpty() }?.plus("&").orEmpty()
                    assertEquals(query + "luxo_drain=1", actual.encodedQuery, suffix)
                } finally { transport.close() }
            }
        } finally {
            client.dispatcher.executorService.shutdownNow()
            client.connectionPool.evictAll()
        }
    }

    @Test
    fun drainNegotiationPreservesUnrelatedQueryBytesAndTokenRules() = runBlocking {
        val client = TestSocketClient()
        val url = "ws://localhost/luvia?x=a%20b&%6Cuxo_drain=0&x=a+b&luxo_drain&%74oken=one&token=two"
        val transport = LuxoWebSocket(url, client, token = "new")
        try {
            transport.connect()
            val request = client.socket.request()
            assertEquals("x=a%20b&x=a+b&luxo_drain=1", request.url.encodedQuery)
            assertEquals("Bearer new", request.header("Authorization"))
        } finally {
            transport.close()
            client.dispatcher.executorService.shutdownNow()
            client.connectionPool.evictAll()
        }
    }

    @Test
    fun resumesFromDurableCheckpointWithoutInterruptingPeer() = runBlocking {
        for (mode in TransportMode.entries) withTransport(mode) { transport, client ->
            val socket = client.socket
            val openings = Channel<Pair<Int, Long>>(Channel.UNLIMITED)
            acknowledge(socket, openings)
            val checkpoint = AtomicLong(10)
            val completed = CompletableDeferred<Unit>()
            val seen = mutableListOf<Int>()
            val cancel = transport.subscribeResumable<Long, Int>(
                cursor = { checkpoint.get() },
                subscribe = { after, observer, onData ->
                    transport.subscribe("watch", ::value, mapOf("after" to after), observer, onData)
                },
                observer = StreamObserver({ completed.complete(Unit) }, { completed.completeExceptionally(it) }),
            ) { seen += it }
            assertEquals(1 to 10L, openings.receive())
            var delivered = 0
            val cancelPeer = transport.subscribe("watch", ::value, mapOf("after" to 0L)) { delivered += it }
            assertEquals(2 to 0L, openings.receive())
            emit(socket, mode, 1, 11)
            checkpoint.set(9007199254740993)
            restart(socket, mode, 1)
            restart(socket, mode, 1)
            emit(socket, mode, 2, 9)
            assertEquals(3 to checkpoint.get(), openings.receive())
            assertSame(socket, client.socket)
            emit(socket, mode, 1, 111)
            emit(socket, mode, 3, 12)
            if (mode == TransportMode.JSON) socket.receive("{\"\$end\":3,\"ok\":true}")
            else socket.receive(byteArrayOf(0x15, 3))
            completed.await()
            assertEquals(listOf(11, 12), seen)
            assertEquals(9, delivered)
            assertEquals(0, socket.closes)
            cancel()
            cancelPeer()
        }
    }

    @Test
    fun gatewayRestartUsesFreshSocketAndReleasesAwaitingAcknowledgement() = runBlocking {
        withTransport(TransportMode.JSON, reconnect = true) { transport, client ->
            val old = client.socket
            val openings = Channel<Pair<Int, Long>>(Channel.UNLIMITED)
            acknowledge(old, openings)
            val failures = AtomicInteger()
            val cancel = subscribe(transport, { 77L }) { failures.incrementAndGet() }
            assertEquals(1 to 77L, openings.receive())
            old.closing(1012)
            old.disconnected()
            while (client.socket === old) delay(1)
            val fresh = client.socket
            val outgoing = Channel<JsonObject>(Channel.UNLIMITED)
            fresh.onText = { outgoing.trySend(Json.parseToJsonElement(it).jsonObject) }
            fresh.open()
            assertEquals(JsonPrimitive(2), outgoing.receive()["\$id"])
            cancel()
            cancel()
            assertEquals(JsonPrimitive(2), outgoing.receive()["\$unsub"])
            fresh.receive("{\"\$sub\":2,\"ok\":true}")
            restart(fresh, TransportMode.JSON, 2)
            assertEquals(0, failures.get())
            assertEquals(2, fresh.sent)
            assertEquals(1, old.sent)
        }
    }

    @Test
    fun cancellationCloseAndCredentialsRetirePendingCursor() = runBlocking {
        for (operation in listOf("cancel", "token", "close")) withTransport(TransportMode.JSON) { transport, client ->
            val socket = client.socket
            val pending = CompletableDeferred<Unit>()
            val retired = CompletableDeferred<Unit>()
            val reads = AtomicInteger()
            val failures = AtomicInteger()
            acknowledge(socket, Channel(Channel.UNLIMITED))
            val cancel = subscribe(transport, {
                if (reads.incrementAndGet() == 1) 0L
                else try {
                    pending.complete(Unit)
                    awaitCancellation()
                } finally { retired.complete(Unit) }
            }) { failures.incrementAndGet() }
            restart(socket, TransportMode.JSON, 1)
            pending.await()
            when (operation) {
                "cancel" -> cancel()
                "token" -> transport.setToken("different-account")
                else -> transport.close()
            }
            retired.await()
            assertEquals(0, failures.get())
            assertEquals(1, socket.sent)
            assertSame(socket, client.socket)
        }
    }

    @Test
    fun earlyTerminalAndSetupFailuresAreBounded() = runBlocking {
        for (cause in listOf("restarting", "setup", "cursor", "other")) withTransport(TransportMode.JSON) { transport, client ->
            val socket = client.socket
            val result = CompletableDeferred<LuxoError>()
            socket.onText = { message ->
                val json = Json.parseToJsonElement(message).jsonObject
                val id = json.getValue("\$id").jsonPrimitive.int
                if (cause == "setup" && id == 2) socket.receive("{\"\$sub\":2,\"error\":\"ServiceRestart\",\"code\":503,\"message\":\"busy\"}")
                else {
                    socket.receive("{\"\$sub\":$id,\"ok\":true}")
                    if (cause == "other") socket.receive("{\"\$end\":$id,\"error\":\"Busy\",\"code\":503,\"message\":\"busy\"}")
                    else restart(socket, TransportMode.JSON, id)
                }
            }
            val cancel = subscribe(transport, {
                if (cause == "cursor" && socket.sent > 0) error("private details")
                0L
            }) { result.complete(it) }
            val expected = when (cause) {
                "cursor" -> "ResumeError" to 1
                "other" -> "Busy" to 1
                "setup" -> "ServiceRestart" to 2
                else -> "ServiceRestart" to 6
            }
            assertEquals(expected.first, result.await().error)
            assertEquals(expected.second, socket.sent)
            cancel()
        }
    }

    @Test
    fun initialSetupAndCallersCancellationDoNotLeak() = runBlocking {
        withTransport(TransportMode.JSON) { transport, client ->
            val socket = client.socket
            val expected = IllegalStateException("no checkpoint")
            val failure = assertFailsWith<IllegalStateException> {
                subscribe(transport, { throw expected }) { fail("setup observer") }
            }
            assertEquals(expected.message, failure.message)
            val calling = async(start = CoroutineStart.UNDISPATCHED) {
                subscribe(transport, { 0L }) { fail("cancellation observer") }
            }
            val sent = CompletableDeferred<Unit>()
            socket.onText = { if (it.contains("\$unsub")) sent.complete(Unit) }
            calling.cancelAndJoin()
            sent.await()
            assertEquals(2, socket.sent)
            transport.close()
            assertFailsWith<LuxoError> { subscribe(transport, { 0L }) {} }
        }
    }

    private suspend fun subscribe(
        transport: LuxoWebSocket, cursor: suspend () -> Long, onError: (LuxoError) -> Unit,
    ): () -> Unit = transport.subscribeResumable<Long, Int>(
        cursor,
        { after, observer, handler -> transport.subscribe("watch", ::value, mapOf("after" to after), observer, handler) },
        StreamObserver(onError = onError),
    ) {}

    private suspend fun withTransport(
        mode: TransportMode, reconnect: Boolean = false, timeout: Long = 30_000,
        test: suspend (LuxoWebSocket, TestSocketClient) -> Unit,
    ) {
        val client = TestSocketClient()
        val transport = LuxoWebSocket("ws://localhost/luvia", client, autoReconnect = reconnect, maxReconnectDelayMs = 10, timeoutMillis = timeout)
        try {
            transport.setSchema(mapOf("watch" to APISchemaEntry(77, listOf(ParamSchema(1, "after", "Int")))))
            transport.setMode(mode)
            transport.connect()
            client.socket.open()
            withTimeout(5_000) { test(transport, client) }
        } finally {
            transport.close()
            client.dispatcher.executorService.shutdownNow()
            client.connectionPool.evictAll()
        }
    }

    private fun value(data: Any): Int =
        if (data is JsonPrimitive) data.int else (data as ByteArray).first().toInt()

    private fun emit(socket: TestSocket, mode: TransportMode, id: Int, data: Int) {
        if (mode == TransportMode.JSON) socket.receive("{\"\$stream\":$id,\"data\":$data}")
        else socket.receive(byteArrayOf(0x12, id.toByte(), data.toByte()))
    }

    private fun restart(socket: TestSocket, mode: TransportMode, id: Int) {
        if (mode == TransportMode.JSON) {
            socket.receive("{\"\$end\":$id,\"code\":503,\"error\":\"ServiceRestart\",\"message\":\"restarting\"}")
        } else {
            val encoder = LuxoEncoder()
            encoder.writeFieldInt(1, 503)
            encoder.writeFieldString(2, "ServiceRestart")
            encoder.writeFieldString(3, "restarting")
            encoder.writeEnd()
            socket.receive(byteArrayOf(0x16, id.toByte()) + encoder.bytes())
        }
    }

    private fun acknowledge(socket: TestSocket, openings: Channel<Pair<Int, Long>>) {
        socket.onText = { text ->
            val message = Json.parseToJsonElement(text).jsonObject
            if ("\$sub" in message) {
                val id = message.getValue("\$id").jsonPrimitive.int
                socket.receive("{\"\$sub\":$id,\"ok\":true}")
                openings.trySend(id to message.getValue("after").jsonPrimitive.long)
            }
        }
        socket.onBinary = { bytes ->
            val decoder = LuxoDecoder(bytes.toByteArray())
            if (decoder.readVarint() == 0x10L) {
                val id = decoder.readVarint().toInt()
                val header = List(3) { decoder.readVarint() }
                assertEquals(listOf(77L, 0L, 1L), header)
                val after = decoder.readInt()
                socket.receive(byteArrayOf(0x13, id.toByte()))
                openings.trySend(id to after)
            }
        }
    }
}
