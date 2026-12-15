package com.luxo.client

import java.util.concurrent.atomic.AtomicInteger
import java.util.concurrent.atomic.AtomicLong
import kotlinx.coroutines.*
import kotlinx.coroutines.channels.Channel
import kotlinx.serialization.json.*
import kotlin.test.*

class WebSocketResumeTest {
    @Test
    fun manualDrainHandoffDoesNotBackOffWhenOneWaiterRemains() = runBlocking {
        withTransport(TransportMode.JSON, timeout = 250, maxDelay = 30_000) { transport, client ->
            val old = client.socket
            old.receive(byteArrayOf(0x20))
            val call = async(start = CoroutineStart.UNDISPATCHED) { runCatching { transport.call("watch") } }
            val stream = async(start = CoroutineStart.UNDISPATCHED) { transport.subscribe("watch", ::value) {} }
            stream.cancelAndJoin()
            old.closing(1012)
            while (client.socket === old && !call.isCompleted) delay(1)
            val fresh = client.socket
            assertNotSame(old, fresh)
            fresh.onText = { reply(fresh, TransportMode.JSON, 1, 9) }
            fresh.open()
            assertEquals(9, value(call.await().getOrThrow()))
            assertEquals(1, fresh.sent)
            assertEquals(1, old.sent)
        }
    }

    @Test
    fun lastCancelledDrainWaiterDoesNotCauseAnUnsolicitedConnection() = runBlocking {
        withTransport(TransportMode.JSON, maxDelay = 0) { transport, client ->
            val old = client.socket
            old.receive(byteArrayOf(0x20))
            val call = async(start = CoroutineStart.UNDISPATCHED) { transport.call("watch") }
            val stream = async(start = CoroutineStart.UNDISPATCHED) { transport.subscribe("watch", ::value) {} }
            stream.cancelAndJoin()
            call.cancelAndJoin()
            old.closing(1012)
            delay(100)
            assertSame(old, client.socket)
            assertEquals(1, old.sent)
        }
    }

    @Test
    fun cancellingAfterDialDoesNotRetireTheSharedConnection() = runBlocking {
        for (mode in TransportMode.entries) withTransport(mode) { transport, client ->
            val old = client.socket
            old.receive(byteArrayOf(0x20))
            val queued = async(start = CoroutineStart.UNDISPATCHED) { transport.call("watch") }
            old.closing(1012)
            while (client.socket === old) yield()
            val fresh = client.socket
            queued.cancelAndJoin()
            openForQueuedWork(fresh, mode)
            assertEquals(0, fresh.sent)
            assertEquals(9, value(transport.call("watch")))
            assertSame(fresh, client.socket)
            assertEquals(1, fresh.sent)
        }
    }

    @Test
    fun queuedWorkSurvivesSuccessorsDrainingBeforeTheirWaitersResume() = runBlocking {
        for (mode in TransportMode.entries) for (reconnect in listOf(false, true)) {
            withTransport(mode, reconnect = reconnect, maxDelay = 1) { transport, client ->
                var old = client.socket
                val sent = async(start = CoroutineStart.UNDISPATCHED) {
                    assertFailsWith<LuxoError> { transport.call("watch") }
                }
                old.receive(byteArrayOf(0x20))
                val call = async(start = CoroutineStart.UNDISPATCHED) { runCatching { transport.call("watch") } }
                val stream = async(start = CoroutineStart.UNDISPATCHED) {
                    runCatching { transport.subscribe("watch", ::value) {} }
                }
                repeat(3) { attempt ->
                    old.closing(1012)
                    while (client.socket === old && !call.isCompleted && !stream.isCompleted) yield()
                    assertFalse(call.isCompleted, "unsent call lost during handoff $attempt")
                    assertFalse(stream.isCompleted, "unsent subscription lost during handoff $attempt")
                    assertEquals(if (attempt == 0) 2 else 1, old.sent)
                    old = client.socket
                    if (attempt < 2) {
                        // Complete connectionReady, then retire its socket before
                        // the runBlocking dispatcher can resume either waiter.
                        old.open()
                        old.receive(byteArrayOf(0x20))
                    }
                }
                openForQueuedWork(old, mode)
                assertEquals("ConnectionError", sent.await().error)
                assertEquals(9, value(call.await().getOrThrow()))
                stream.await().getOrThrow().invoke()
                assertEquals(3, old.sent)
            }
        }
    }

    @Test
    fun completedSuccessorCannotReviveFailedOrCancelledWork() = runBlocking {
        for (outcome in listOf("switch", "close", "parse", "network", "cancel")) {
            withTransport(TransportMode.JSON) { transport, client ->
                val old = client.socket
                old.receive(byteArrayOf(0x20))
                val call = async(start = CoroutineStart.UNDISPATCHED) { runCatching { transport.call("watch") } }
                val stream = async(start = CoroutineStart.UNDISPATCHED) {
                    runCatching { transport.subscribe("watch", ::value) {} }
                }
                old.closing(1012)
                while (client.socket === old) yield()
                val next = client.socket
                next.open()
                if (outcome != "network") next.receive(byteArrayOf(0x20))
                when (outcome) {
                    "network" -> next.failed()
                    "parse" -> next.receive(byteArrayOf(0x20, 1))
                    "close" -> transport.close()
                    else -> {
                        next.closing(1012)
                        if (outcome == "switch") transport.setToken("different")
                        else { call.cancel(); stream.cancel() }
                    }
                }
                if (outcome != "close") {
                    transport.connect()
                    openForQueuedWork(client.socket, TransportMode.JSON)
                }
                if (outcome == "cancel") {
                    joinAll(call, stream)
                    assertTrue(call.isCancelled && stream.isCancelled)
                } else {
                    val expected = when (outcome) {
                        "switch" -> "CancelledError"
                        "parse" -> "ParseError"
                        else -> "ConnectionError"
                    }
                    assertEquals(expected, assertIs<LuxoError>(call.await().exceptionOrNull()).error)
                    assertEquals(expected, assertIs<LuxoError>(stream.await().exceptionOrNull()).error)
                }
                assertEquals(if (outcome == "network") 0 else 1, next.sent)
                if (outcome != "close") assertEquals(0, client.socket.sent)
            }
        }
    }

    private suspend fun successor(client: TestSocketClient): TestSocket {
        val old = client.socket
        old.closing(1012)
        while (client.socket === old) yield()
        assertEquals(1, old.sent)
        return client.socket
    }

    @Test
    fun readySuccessorDoesNotTransferQueuedWorkToAnotherAccount() = runBlocking {
        for (mode in TransportMode.entries) for (action in listOf("switch", "back", "same")) {
            withTransport(mode) { transport, client ->
                transport.setToken("original")
                transport.connect()
                client.socket.open()
                client.socket.receive(byteArrayOf(0x20))
                val call = async(start = CoroutineStart.UNDISPATCHED) { runCatching { transport.call("watch") } }
                val stream = async(start = CoroutineStart.UNDISPATCHED) {
                    runCatching { transport.subscribe("watch", ::value) {} }
                }
                val next = successor(client)
                openForQueuedWork(next, mode)
                // The next socket is ready but neither queued caller has resumed.
                if (action != "same") transport.setToken("other")
                if (action != "switch") transport.setToken("original")
                if (action == "same") {
                    assertEquals(9, value(call.await().getOrThrow()))
                    stream.await().getOrThrow().invoke()
                    assertEquals(3, next.sent)
                } else {
                    transport.connect()
                    openForQueuedWork(client.socket, mode)
                    assertEquals("CancelledError", assertIs<LuxoError>(call.await().exceptionOrNull()).error)
                    assertEquals("CancelledError", assertIs<LuxoError>(stream.await().exceptionOrNull()).error)
                    assertEquals(0, next.sent)
                    assertEquals(0, client.socket.sent)
                }
            }
        }
    }

    @Test
    fun repeatedDrainsCannotExtendTheOriginalConnectionWait() = runBlocking {
        for (mode in TransportMode.entries) for (subscription in listOf(false, true)) {
            for (outcome in listOf("expired", "encoding", "cancel", "switch", "sent")) {
                verifyConnectionBudget(mode, subscription, outcome)
            }
        }
    }

    private suspend fun CoroutineScope.verifyConnectionBudget(mode: TransportMode, subscription: Boolean, outcome: String) {
        // Virtual elapsed time drives expiry. The test watchdog is shorter than
        // the normal connection timeout so a real timeout cannot pass the test.
        val clock = AtomicLong(1)
        val budget = 30_000L
        val nanos = budget * 1_000_000
        withTransport(mode, timeout = budget, clock = clock) { transport, client ->
            client.socket.receive(byteArrayOf(0x20))
            var encodes = 0
            val pending = async(start = CoroutineStart.UNDISPATCHED) {
                val caller = currentCoroutineContext().job
                val request = object : GeneratedRequest {
                    override val apiID = 77
                    private fun encode() {
                        encodes++
                        if (outcome == "encoding") clock.incrementAndGet()
                        if (outcome == "cancel") caller.cancel()
                        if (outcome == "switch") transport.setToken("other")
                    }
                    override fun toJSONParameters(): Map<String, Any?> { encode(); return emptyMap() }
                    override fun writeParameters(encoder: LuxoEncoder) = encode()
                }
                runCatching {
                    if (subscription) transport.subscribe("watch", ::value, request) { fail("unexpected event") }
                    else assertEquals(9, value(transport.call("watch", request)))
                }
            }
            repeat(2) {
                val next = successor(client)
                clock.addAndGet(nanos / 3)
                next.open()
                next.receive(byteArrayOf(0x20))
            }
            val last = successor(client)
            clock.set(if (outcome == "expired") nanos + 1 else nanos)
            if (outcome == "sent") verifySeparateResponseTimeout(last, mode, subscription, clock)
            else openForQueuedWork(last, mode)
            pending.join()
            when (outcome) {
                "cancel" -> assertTrue(pending.isCancelled)
                "sent" -> pending.await().getOrThrow()
                "switch" -> assertEquals("CancelledError", assertIs<LuxoError>(pending.await().exceptionOrNull()).error)
                else -> assertEquals("TimeoutError", assertIs<LuxoError>(pending.await().exceptionOrNull()).error)
            }
            if (subscription && outcome != "sent") {
                // Late ACK and data must not find an expired registration.
                acknowledgeFirst(last, mode)
                emit(last, mode, 1, 42)
            }
            if (outcome != "expired") assertEquals(1, encodes)
            assertEquals(if (outcome == "sent") 1 else 0, last.sent)
        }
    }

    private suspend fun verifySeparateResponseTimeout(socket: TestSocket, mode: TransportMode, subscribe: Boolean, clock: AtomicLong) {
        val sent = CompletableDeferred<Unit>()
        socket.onText = { sent.complete(Unit) }
        socket.onBinary = { sent.complete(Unit) }
        socket.open()
        sent.await()
        // Once handed to the socket, the original deadline no longer applies.
        clock.incrementAndGet()
        if (subscribe) acknowledgeFirst(socket, mode) else reply(socket, mode, 1, 9)
    }

    private fun acknowledgeFirst(socket: TestSocket, mode: TransportMode) {
        if (mode == TransportMode.JSON) socket.receive("{\"\$sub\":1,\"ok\":true}")
        else socket.receive(byteArrayOf(0x13, 1))
    }

    @Test
    fun unsentDrainWorkFollowsRenewalOnlyInTheSameSession() = runBlocking {
        for (action in listOf("renew", "automatic", "switch", "fail", "cancel")) {
            val token = CompletableDeferred<String?>()
            val refreshing = CompletableDeferred<Unit>()
            withTransport(TransportMode.JSON, reconnect = action == "automatic", renew = {
                refreshing.complete(Unit)
                token.await()
            }) { transport, client ->
                val old = client.socket
                val sent = async(start = CoroutineStart.UNDISPATCHED) {
                    assertFailsWith<LuxoError> { transport.call("watch") }
                }
                old.receive(byteArrayOf(0x20))
                val call = async(start = CoroutineStart.UNDISPATCHED) { runCatching { transport.call("watch") } }
                val stream = async(start = CoroutineStart.UNDISPATCHED) {
                    runCatching { transport.subscribe("watch", ::value) {} }
                }
                old.closing(4001)
                refreshing.await()
                assertEquals(401, sent.await().code)
                assertFalse(call.isCompleted)
                assertFalse(stream.isCompleted)
                if (action == "cancel") {
                    call.cancelAndJoin()
                    stream.cancelAndJoin()
                }
                if (action == "switch") transport.setToken("other")
                token.complete(if (action == "fail") null else "fresh")
                when (action) {
                    "renew", "automatic" -> {
                        while (client.socket === old) delay(1)
                        val fresh = client.socket
                        assertEquals("Bearer fresh", fresh.request().header("Authorization"))
                        openForQueuedWork(fresh, TransportMode.JSON)
                        assertEquals(9, value(call.await().getOrThrow()))
                        stream.await().getOrThrow().invoke()
                        assertEquals(3, fresh.sent)
                    }
                    "cancel" -> {
                        delay(100)
                        assertSame(old, client.socket)
                    }
                    else -> {
                        val expected = if (action == "switch") "CancelledError" else "Unauthorized"
                        assertEquals(expected, assertIs<LuxoError>(call.await().exceptionOrNull()).error)
                        assertEquals(expected, assertIs<LuxoError>(stream.await().exceptionOrNull()).error)
                        assertSame(old, client.socket)
                    }
                }
                assertEquals(2, old.sent)
            }
        }
    }

    @Test
    fun cancelledCallerCannotStartResumableSetup() = runBlocking {
        withTransport(TransportMode.JSON) { transport, client ->
            val reads = AtomicInteger()
            acknowledge(client.socket, Channel(Channel.UNLIMITED))
            val caller = launch(start = CoroutineStart.UNDISPATCHED) {
                currentCoroutineContext().cancel()
                subscribe(transport, { reads.incrementAndGet(); 0L }) { fail("cancelled observer") }
            }
            caller.join()
            assertEquals(0, reads.get())
            assertEquals(0, client.socket.sent)
        }
    }

    @Test
    fun cancellationInsideSynchronousCursorPreventsInitialSubscription() = runBlocking {
        for (mode in TransportMode.entries) withTransport(mode) { transport, client ->
            val socket = client.socket
            acknowledge(socket, Channel(Channel.UNLIMITED))
            val caller = launch(start = CoroutineStart.UNDISPATCHED) {
                val owner = currentCoroutineContext().job
                subscribe(transport, { owner.cancel(); 0L }) { fail("cancelled observer") }
            }
            caller.join()
            assertTrue(caller.isCancelled)
            assertEquals(0, socket.sent)
        }
    }

    @Test
    fun synchronousCancellationAfterAckRetiresInitialSubscription() = runBlocking {
        for (mode in TransportMode.entries) withTransport(mode) { transport, client ->
            val socket = client.socket
            val received = mutableListOf<Int>()
            acknowledge(socket, Channel(Channel.UNLIMITED))
            val caller = launch(start = CoroutineStart.UNDISPATCHED) {
                val owner = currentCoroutineContext().job
                transport.subscribeResumable<Long, Int>(
                    cursor = { 0L },
                    subscribe = { after, observer, data ->
                        val cancel = transport.subscribe("watch", ::value, mapOf("after" to after), observer, data)
                        emit(socket, mode, 1, 40)
                        owner.cancel()
                        emit(socket, mode, 1, 41)
                        cancel
                    },
                    observer = StreamObserver(onError = { fail("cancelled observer") }),
                ) { received += it }
            }
            caller.join()
            assertTrue(caller.isCancelled)
            assertEquals(2, socket.sent)
            emit(socket, mode, 1, 42)
            assertEquals(listOf(40), received)
        }
    }

    private class SetupPause {
        val blocked = CompletableDeferred<Job>()
        val release = CompletableDeferred<Unit>()

        suspend fun checkpoint(): Long {
            val worker = currentCoroutineContext().job
            withContext(NonCancellable) {
                blocked.complete(worker)
                release.await()
            }
            return 0L
        }
    }

    @Test
    fun retiringSessionReleasesSetupBeforeNonCancellableUserCodeReturns() = runBlocking {
        for (mode in TransportMode.entries) for (afterAck in listOf(false, true)) {
            for (close in listOf(false, true)) verifyBlockedInitialSetup(mode, afterAck, close)
        }
    }

    private suspend fun CoroutineScope.verifyBlockedInitialSetup(mode: TransportMode, afterAck: Boolean, close: Boolean) =
        withTransport(mode) { transport, client ->
            val socket = client.socket
            acknowledge(socket, Channel(Channel.UNLIMITED))
            val pause = SetupPause()
            val events = AtomicInteger()
            val setup = async(start = CoroutineStart.UNDISPATCHED) {
                runCatching {
                    transport.subscribeResumable<Long, Int>(
                        cursor = { if (afterAck) 0L else pause.checkpoint() },
                        subscribe = { after, observer, data ->
                            val stop = transport.subscribe("watch", ::value, mapOf("after" to after), observer, data)
                            if (afterAck) pause.checkpoint()
                            stop
                        },
                        observer = StreamObserver({ events.incrementAndGet() }, { events.incrementAndGet() }),
                    ) { events.incrementAndGet() }
                }.exceptionOrNull()
            }
            val worker = pause.blocked.await()
            try {
                if (close) transport.close() else transport.setToken("other")
                withTimeoutOrNull(1_000) { setup.join() }
                assertTrue(setup.isCompleted, "setup still waiting: $mode afterAck=$afterAck close=$close")
                assertIs<CancellationException>(setup.await())
                assertFalse(worker.isCompleted)
                emit(socket, mode, 1, 42)
            } finally {
                pause.release.complete(Unit)
                worker.join()
            }
            assertEquals(0, events.get())
            assertEquals(if (afterAck) 1 else 0, socket.sent)
            assertSame(socket, client.socket)
        }

    @Test
    fun cancelledSetupDetachesFromTheLiveSession() = runBlocking {
        val session = SupervisorJob()
        val scope = CoroutineScope(session + Dispatchers.Default)
        val pause = SetupPause()
        val setup = launch(start = CoroutineStart.UNDISPATCHED) {
            ResumingStream<Long, Int>(
                cursor = pause::checkpoint,
                subscribe = { _, _, _ -> fail("cancelled setup subscribed") },
                observer = StreamObserver(onError = { fail("cancelled setup notified") }),
                onData = { fail("cancelled setup delivered data") },
                maximumDelay = 0,
            ).start(scope)
        }
        try {
            val worker = pause.blocked.await()
            setup.cancelAndJoin()
            assertEquals(listOf(worker), session.children.toList(), "the setup gate must detach immediately")
            pause.release.complete(Unit)
            worker.join()
            assertTrue(session.isActive)
            assertTrue(session.children.none())
        } finally {
            pause.release.complete(Unit)
            session.cancelAndJoin()
        }
    }

    @Test
    fun reentrantCallAfterSetupRetiresUsesTheNewSession() = runBlocking {
        for (mode in TransportMode.entries) for (connecting in listOf(false, true)) withTransport(mode) { transport, client ->
            if (connecting) {
                client.socket.closing(1012)
                transport.connect()
            }
            val old = client.socket
            val pause = SetupPause()
            val next = async(Dispatchers.Unconfined, start = CoroutineStart.UNDISPATCHED) {
                assertFailsWith<CancellationException> {
                    subscribe(transport, pause::checkpoint) { fail("retired setup notified") }
                }
                runCatching { transport.call("watch") }
            }
            val worker = pause.blocked.await()
            try {
                transport.setToken("other")
                assertEquals(0, old.sent)
                val fresh = client.socket
                assertNotSame(old, fresh)
                assertEquals("Bearer other", fresh.request().header("Authorization"))
                openForQueuedWork(fresh, mode)
                assertEquals(9, value(next.await().getOrThrow()))
                assertEquals(1, fresh.sent)
            } finally {
                pause.release.complete(Unit)
                worker.join()
                next.cancelAndJoin()
            }
        }
    }

    @Test
    fun unchangedCredentialsPreservePendingRecovery() = runBlocking {
        for (mode in TransportMode.entries) withTransport(mode) { transport, client ->
            transport.setToken("same")
            transport.connect()
            val socket = client.socket
            val openings = Channel<Pair<Int, Long>>(Channel.UNLIMITED)
            acknowledge(socket, openings)
            socket.open()
            val pause = SetupPause()
            val cancel = subscribe(transport, {
                if (socket.sent == 0) 10L else pause.checkpoint()
            }) { fail("unexpected recovery failure") }
            try {
                assertEquals(1 to 10L, openings.receive())
                restart(socket, mode, 1)
                pause.blocked.await()
                transport.setToken("same")
                pause.release.complete(Unit)
                assertEquals(2 to 0L, openings.receive())
                assertSame(socket, client.socket)
            } finally {
                pause.release.complete(Unit)
                cancel()
            }
        }
    }

    @Test
    fun recoverySurvivesTheCompletedSetupCaller() = runBlocking {
        for (mode in TransportMode.entries) withTransport(mode) { transport, client ->
            val socket = client.socket
            val openings = Channel<Pair<Int, Long>>(Channel.UNLIMITED)
            acknowledge(socket, openings)
            val received = mutableListOf<Int>()
            val caller = async(start = CoroutineStart.UNDISPATCHED) {
                transport.subscribeResumable<Long, Int>(
                    cursor = { 7L },
                    subscribe = { after, observer, data ->
                        transport.subscribe("watch", ::value, mapOf("after" to after), observer, data)
                    },
                    observer = StreamObserver(onError = { fail("failed recovery") }),
                ) { received += it }
            }
            val cancel = caller.await()
            assertTrue(caller.isCompleted)
            assertEquals(1 to 7L, openings.receive())
            emit(socket, mode, 1, 8)
            restart(socket, mode, 1)
            assertEquals(2 to 7L, openings.receive())
            emit(socket, mode, 2, 9)
            assertEquals(listOf(8, 9), received)
            cancel()
            assertEquals(3, socket.sent)
        }
    }

    @Test
    fun cancellationAfterAcknowledgementBeforeHandleReturnUnsubscribes() = runBlocking {
        for (recovery in listOf(false, true)) withTransport(TransportMode.JSON) { transport, client ->
            val socket = client.socket
            val registered = CompletableDeferred<Unit>()
            val unsubscribed = CompletableDeferred<Int>()
            val target = if (recovery) 2 else 1
            socket.onText = { text ->
                val json = Json.parseToJsonElement(text).jsonObject
                if ("\$sub" in json) socket.receive("{\"\$sub\":${json.getValue("\$id")},\"ok\":true}")
                json["\$unsub"]?.let { unsubscribed.complete(it.jsonPrimitive.int) }
            }
            val attempt = AtomicInteger()
            val setup = async(start = CoroutineStart.UNDISPATCHED) {
                transport.subscribeResumable<Long, Int>(
                    cursor = { 0L },
                    subscribe = { _, observer, data ->
                        val cancel = transport.subscribe("watch", ::value, observer = observer, handler = data)
                        if (attempt.incrementAndGet() == target) {
                            registered.complete(Unit)
                            awaitCancellation()
                        }
                        cancel
                    },
                    observer = StreamObserver(onError = { fail("cancelled observer") }),
                ) { fail("retired data") }
            }
            if (recovery) {
                val cancel = setup.await()
                restart(socket, TransportMode.JSON, 1)
                registered.await()
                cancel()
                cancel()
            } else {
                registered.await()
                setup.cancelAndJoin()
            }
            assertEquals(target, withTimeoutOrNull(1_000) { unsubscribed.await() })
            emit(socket, TransportMode.JSON, target, 42)
            assertEquals(target + 1, socket.sent)
        }
    }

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
            openForQueuedWork(next, mode)
            old.receive(byteArrayOf(0x20))
            assertEquals(9, value(queued.await()))
            stream.await().invoke()
            assertEquals(3, next.sent)
            assertEquals(2, old.sent)
        }
    }

    private fun openForQueuedWork(next: TestSocket, mode: TransportMode) {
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
    }

    @Test
    fun drainDuringEncodingNeverSendsOrEncodesTwice() = runBlocking {
        for (mode in TransportMode.entries) for (closeInside in listOf(false, true)) withTransport(mode) { transport, client ->
            val old = client.socket
            val encodings = AtomicInteger()
            val request = object : GeneratedRequest {
                override val apiID = 77
                private fun drain() {
                    encodings.incrementAndGet()
                    old.receive(byteArrayOf(0x20))
                    if (closeInside) old.closing(1012)
                }
                override fun toJSONParameters(): Map<String, Any?> { drain(); return emptyMap() }
                override fun writeParameters(encoder: LuxoEncoder) { drain() }
            }
            val pending = async(start = CoroutineStart.UNDISPATCHED) { transport.call("watch", request) }
            assertEquals(1, old.sent)
            if (!closeInside) old.closing(1012)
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
    fun sessionRetiresCursorBeforeResumingPendingCallers() = runBlocking {
        for (close in listOf(true, false)) withTransport(TransportMode.JSON) { transport, client ->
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
            if (close) transport.close() else transport.setToken("other")
            assertTrue(caller.await(), "recovery survived its session: close=$close")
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
        maxDelay: Long = 10, renew: (suspend () -> String?)? = null, clock: AtomicLong? = null,
        test: suspend (LuxoWebSocket, TestSocketClient) -> Unit,
    ) {
        val client = TestSocketClient()
        val url = "ws://localhost/luvia"
        val transport = if (clock == null) LuxoWebSocket(url, client, autoReconnect = reconnect,
            maxReconnectDelayMs = maxDelay, timeoutMillis = timeout, onTokenExpired = renew)
        else LuxoWebSocket(url, client, 0u, timeout, clock)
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
