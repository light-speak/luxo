package com.luxo.client

import kotlinx.coroutines.*
import kotlinx.serialization.json.*
import okhttp3.*
import okio.ByteString
import okio.ByteString.Companion.toByteString
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.atomic.AtomicLong
import kotlin.time.Duration.Companion.milliseconds
import kotlin.time.Duration.Companion.nanoseconds

// MARK: - WebSocket Transport

private const val DRAIN: Byte = 0x20
private val DRAIN_ACK = byteArrayOf(0x21).toByteString()

/**
 * OkHttp WebSocket transport that implements Transport interface for RPC calls,
 * plus independently identified subscriptions for streaming.
 *
 * Features:
 * - Implements Transport.call() via request/response over WebSocket
 * - Auto-reconnect with jittered backoff up to 30s, never replay subscriptions
 * - Subscription API for streaming data
 *
 * Usage:
 *   val ws = LuxoWebSocket("ws://localhost:4000/luvia/ws")
 *   ws.connect()
 *   val result = ws.call("getUser", mapOf("id" to 1))  // RPC over WS
 *   ws.subscribe("liveTraces", { it }, mapOf("projectId" to 1)) { data -> ... }
 *   ws.close()
 */
class LuxoWebSocket(
    private val url: String,
    private val client: OkHttpClient = OkHttpClient(),
    token: String? = null,
    private val autoReconnect: Boolean = true,
    private val maxReconnectDelayMs: Long = 30_000L,
    private val timeoutMillis: Long = 30_000L,
    private val onTokenExpired: (suspend () -> String?)? = null,
) : Transport {
    @Volatile private var ws: WebSocket? = null
    private class Subscription<T>(
        val mode: TransportMode,
        val decoder: (Any) -> T,
        @Volatile private var handler: ((T) -> Unit)?,
        val observer: StreamObserver?,
        @Volatile var acknowledgement: CompletableDeferred<() -> Unit>?,
        val responseSchema: APISchemaEntry?,
    ) {
        // A decoder can race with cancellation. Clearing the callback also
        // releases its captures without another map lookup on every event.
        fun retire() { handler = null }

        fun deliver(transport: LuxoWebSocket, id: Long, data: Any) {
            val value = try { decoder(data) } catch (error: Exception) {
                transport.failDecoding(id, this, error)
                return
            }
            // Application exceptions propagate unchanged, outside the decoding catch.
            handler?.invoke(value)
        }
    }

    // Long carries the unsigned ID bits, never a signed business Int/Duration conversion.
    private val subscriptions = ConcurrentHashMap<Long, Subscription<*>>()
    private val pendingCalls = ConcurrentHashMap<Long, CompletableDeferred<Any>>()
    @Volatile private var pendingSealedSchemas: ConcurrentHashMap<Long, APISchemaEntry>? = null
    @Volatile private var hasSealedResponses = false
    private val requestIdCounter = AtomicLong(0)
    @Volatile private var currentToken: String? = token
    @Volatile private var currentMode = TransportMode.JSON
    @Volatile private var currentSchema: Map<String, APISchemaEntry> = emptyMap()
    private var connected: OpenSocket? = null
    @Volatile private var closed = false
    private var reconnectAttempt = 0
    private var reconnectJob: Job? = null
    private var drainJob: Job? = null
    private val scope = CoroutineScope(Dispatchers.IO + SupervisorJob())
    private var recoveryScope: CoroutineScope? = null
    // Enqueue and the drain ACK share the lifecycle lock. Data delivery does not.
    private val connectionLock = Any()
    private var connecting = false
    private var connectionReady = CompletableDeferred<OpenSocket>()
    private var credentialRevision = 0L
    // Only manual account changes retire queued work. Renewal preserves the session.
    private var sessionRevision = 0L
    private var renewalReady: CompletableDeferred<Unit>? = null
    private var renewalJob: Job? = null
    private var authError: LuxoError? = null

    // Internal boundary-test seam; the public transport always starts at zero.
    internal constructor(url: String, client: OkHttpClient, initialSequence: ULong, timeoutMillis: Long) :
        this(url, client, autoReconnect = false, timeoutMillis = timeoutMillis) {
        requestIdCounter.set(initialSequence.toLong())
    }

    // Internal clock for boundary tests. Only queued work reads monotonic time.
    private var waitClock: AtomicLong? = null
    internal constructor(url: String, client: OkHttpClient, initialSequence: ULong, timeoutMillis: Long, waitClock: AtomicLong) :
        this(url, client, initialSequence, timeoutMillis) {
        this.waitClock = waitClock
    }

    override fun setSchema(schema: Map<String, APISchemaEntry>) {
        val snapshot = snapshotAPISchema(schema)
        if (snapshot.values.any { it.responseType != null }) hasSealedResponses = true
        currentSchema = snapshot
    }
    override fun setMode(mode: TransportMode) { currentMode = mode }
    override fun setToken(token: String) {
        val retired = synchronized(connectionLock) {
            if (closed) return
            val changed = currentToken != token
            val retiredRecovery = recoveryScope.takeIf { changed }
            if (changed) {
                sessionRevision++
                recoveryScope = null
            }
            val oldSocket = ws.takeIf { changed }
            credentialRevision++
            currentToken = token
            authError = null
            renewalJob?.cancel()
            renewalJob = null
            val renewal = renewalReady
            renewalReady = null
            val waiting = if (changed && oldSocket == null && reconnectJob != null) {
                connectionReady.also { connectionReady = CompletableDeferred() }
            } else null
            val state = oldSocket?.let { socket ->
                ws = null
                reconnectAttempt = 0
                val error = LuxoError("CancelledError", 0, "WebSocket credentials changed")
                val observers = disconnectObservers()
                failPending(error, reconnect = true, retiredRecovery = retiredRecovery)
                Triple(socket, observers, error)
            }
            if (connected == null && autoReconnect) scheduleReconnect()
            if (oldSocket == null) retiredRecovery?.cancel()
            waiting?.completeExceptionally(LuxoError("CancelledError", 0, "WebSocket credentials changed"))
            renewal?.complete(Unit)
            state
        } ?: return
        val (socket, observers, error) = retired
        socket.cancel()
        notifyDisconnected(observers, error)
    }

    override suspend fun call(api: String, params: Map<String, Any?>): Any = callRequest(api, params, null)

    override suspend fun call(api: String, request: GeneratedRequest): Any = callRequest(api, emptyMap(), request)

    private suspend fun callRequest(api: String, params: Map<String, Any?>, generated: GeneratedRequest?): Any {
        val socket = awaitConnection()
        val id = nextWebSocketRequestID(requestIdCounter)
        val schema = currentSchema[api]?.takeIf { it.responseType != null }
        val message = callMessage(id, api, params, generated)
        val deferred = CompletableDeferred<Any>()
        return try {
            withWritableSocket(socket) { target ->
                pendingCalls[id] = deferred
                if (schema != null) {
                    val directory = pendingSealedSchemas ?: ConcurrentHashMap<Long, APISchemaEntry>().also { pendingSealedSchemas = it }
                    directory[id] = schema
                }
                if (!send(message, target.open.socket)) throw LuxoError("ConnectionError", 0, "failed to send WebSocket message")
            }
            try {
                withTimeout(timeoutMillis) { deferred.await() }
            } catch (_: TimeoutCancellationException) {
                throw LuxoError("TimeoutError", 0, "request timed out after ${timeoutMillis}ms")
            }
        } finally {
            pendingCalls.remove(id)
            pendingSealedSchemas?.remove(id)
        }
    }

    private fun callMessage(id: Long, api: String, params: Map<String, Any?>, generated: GeneratedRequest?): Any {
        return if (currentMode == TransportMode.BINARY) {
            val meta = requireSchema(api)
            val body = if (generated == null) LuxoBinaryProtocol.encodeRequest(meta, params)
                else LuxoBinaryProtocol.encodeRequest(meta, generated)
            LuxoBinaryProtocol.callFrame(id, body).toByteString()
        } else {
            val meta = currentSchema[api]
            encodeLuxoJSON(buildJsonObject {
                putLuxoParams(generated?.toJSONParameters() ?: params, meta)
                put("\$id", webSocketJSONID(id))
                put("\$api", api)
            })
        }
    }

    // A drain can start during encoding. Queue only a frame that has never been
    // handed to OkHttp, and never hold the lifecycle lock across suspension.
    private suspend inline fun <T> withWritableSocket(initial: WriteTarget, enqueue: (WriteTarget) -> T): T {
        var target = initial
        while (true) {
            val current = target
            val next = synchronized(connectionLock) {
                kotlin.coroutines.coroutineContext.ensureActive()
                val drain = current.open.drain
                if (drain == null) {
                    validateWritable(current)
                    return enqueue(current)
                }
                drain
            }
            target = awaitReady(current.open.session, next, current.started, null)
        }
    }

    private fun validateWritable(target: WriteTarget) {
        // The established socket reuses one immediate target without a deadline.
        if (connected?.immediate === target) return
        validateEncodingSocket(target.open)
        remainingWait(target.started)
    }

    fun connect() = synchronized(connectionLock) {
        if (connected != null || connecting || closed || reconnectJob != null || renewalReady != null || authError != null) return@synchronized
        if (connectionReady.isCompleted) connectionReady = CompletableDeferred()
        connecting = true
        openSocket()
    }

    private fun openSocket() {
        try {
            val credential = currentToken
            val request = negotiatedRequest(credential != null)
            if (!credential.isNullOrEmpty()) request.header("Authorization", "Bearer $credential")
            // OkHttp's asynchronous callbacks cannot observe a half-installed socket.
            ws = client.newWebSocket(request.build(), listener)
        } catch (error: Exception) {
            failPending(LuxoError("ConnectionError", 0, "WebSocket connection failed: ${error.message}"))
        }
    }

    private fun negotiatedRequest(replaceToken: Boolean): Request.Builder {
        val request = Request.Builder()
        // Let OkHttp normalize trailing whitespace before it becomes part of the URL.
        val endpoint = if (url.lastOrNull()?.isWhitespace() == true) request.url(url).build().url.toString() else url
        val fragment = endpoint.indexOf('#')
        val end = if (fragment < 0) endpoint.length else fragment
        val query = endpoint.indexOf('?')
        val hasQuery = query in 0 until end
        val suffix = when {
            !hasQuery -> "?luxo_drain=1"
            query + 1 == end -> "luxo_drain=1"
            else -> "&luxo_drain=1"
        }
        val marked = if (fragment < 0) endpoint + suffix
            else endpoint.substring(0, fragment) + suffix + endpoint.substring(fragment)
        request.url(marked)
        if (!hasQuery || query + 1 == end) return request

        // OkHttp decodes names. Rebuild only when removing a transport-owned key.
        val parsed = request.build().url
        fun owned(index: Int): Boolean {
            val name = parsed.queryParameterName(index)
            return name == "luxo_drain" || (replaceToken && name == "token")
        }
        val last = parsed.querySize - 1
        if ((0 until last).none(::owned)) return request
        val retained = parsed.encodedQuery.orEmpty().split('&').filterIndexed { index, _ ->
            index == last || !owned(index)
        }
        return request.url(parsed.newBuilder().encodedQuery(retained.joinToString("&")).build())
    }

    // A completed connectionReady and an encoder can both outlive this socket.
    // Keep its drain outcome with it, without retaining a chain of old sockets.
    private class OpenSocket(val socket: WebSocket, val session: Long) {
        val immediate = WriteTarget(this, 0L)
        var drain: CompletableDeferred<Unit>? = null
    }

    private class WriteTarget(val open: OpenSocket, val started: Long)

    private fun beginDrain(socket: WebSocket) {
        synchronized(connectionLock) {
            val open = connected ?: return
            if (closed || open.socket !== socket || open.drain != null) return
            open.drain = CompletableDeferred()
            drainJob = scope.launch {
                delay(timeoutMillis)
                val error = LuxoError("TimeoutError", 0, "WebSocket drain timed out")
                try { disconnected(socket, error, error) } finally { socket.cancel() }
            }
            // A failed acknowledgement cannot invalidate already accepted responses.
            try { socket.send(DRAIN_ACK) } catch (_: Exception) { }
        }
    }

    private suspend fun awaitConnection(): WriteTarget {
        kotlin.coroutines.coroutineContext.ensureActive()
        val session: Long
        val renewal: CompletableDeferred<Unit>?
        val waiting = synchronized(connectionLock) {
            if (closed) throw LuxoError("ConnectionError", 0, "WebSocket closed by client")
            // A writable established socket needs no connection deadline or waiter.
            val open = connected
            if (open != null && open.drain == null && timeoutMillis > 0) return open.immediate
            session = sessionRevision
            renewal = renewalReady
            open?.drain
        }
        return awaitReady(session, waiting, 0L, renewal)
    }

    private fun waitNanos() = waitClock?.get() ?: System.nanoTime()

    private fun remainingWait(started: Long) =
        (timeoutMillis.milliseconds - (waitNanos() - started).nanoseconds).also {
            if (!it.isPositive()) throw connectionTimeout()
        }

    private fun connectionTimeout() = LuxoError("TimeoutError", 0, "connection timed out after ${timeoutMillis}ms")

    private suspend fun awaitReady(
        session: Long, waiting: CompletableDeferred<Unit>?, started: Long, renewal: CompletableDeferred<Unit>?,
    ): WriteTarget {
        // Existing renewal has its own timeout and authentication failure.
        renewal?.await()
        val since = if (started == 0L) waitNanos() else started
        val open = withTimeoutOrNull(remainingWait(since)) { awaitOpenSocket(session, waiting) }
            ?: throw connectionTimeout()
        return WriteTarget(open, since)
    }

    // A drain only signals a transition. Each still-active caller checks its
    // own session after drain or renewal, then joins one shared connection.
    private suspend fun awaitOpenSocket(session: Long, waiting: CompletableDeferred<Unit>?): OpenSocket {
        var gate = waiting
        while (true) {
            gate?.await()
            val ready = synchronized(connectionLock) {
                kotlin.coroutines.coroutineContext.ensureActive()
                if (closed) throw LuxoError("ConnectionError", 0, "WebSocket closed by client")
                if (sessionRevision != session) throw LuxoError("CancelledError", 0, "WebSocket credentials changed")
                gate = renewalReady ?: connected?.drain
                if (gate != null) return@synchronized null
                authError?.let { throw it }
                connect()
                connectionReady
            } ?: continue
            val next = ready.await()
            synchronized(connectionLock) {
                gate = next.drain
                if (gate == null) {
                    validateEncodingSocket(next)
                    return next
                }
            }
        }
    }

    private val listener = object : WebSocketListener() {
        override fun onOpen(webSocket: WebSocket, response: Response) = opened(webSocket)
        override fun onMessage(webSocket: WebSocket, text: String) {
            if (ws === webSocket && !closed) handleJsonMessage(text, webSocket)
        }
        override fun onMessage(webSocket: WebSocket, bytes: ByteString) {
            if (ws === webSocket && !closed) handleBinaryMessage(bytes.toByteArray(), webSocket)
        }
        override fun onFailure(webSocket: WebSocket, t: Throwable, response: Response?) {
            disconnected(webSocket, LuxoError("ConnectionError", 0, "WebSocket connection lost: ${t.message}"))
        }
        override fun onClosing(webSocket: WebSocket, code: Int, reason: String) {
            try {
                peerClosed(webSocket, code, reason)
            } finally {
                // An empty peer close uses 1005 internally; that code cannot be sent on the wire.
                webSocket.close(if (code == 1005) 1000 else code, reason)
            }
        }
        override fun onClosed(webSocket: WebSocket, code: Int, reason: String) {
            peerClosed(webSocket, code, reason)
        }
    }

    private fun peerClosed(socket: WebSocket, code: Int, reason: String) {
        if (code == 4001) {
            val error = LuxoError("Unauthorized", 401, "access token expired")
            disconnected(socket, error, error, expired = true)
        } else {
            // An outstanding write may have committed before the close frame.
            val restart = if (code == 1012) LuxoError("ServiceRestart", 503, "service restarting") else null
            disconnected(socket, LuxoError("ConnectionError", 0, "WebSocket closed: $reason"), restart)
        }
    }

    private fun opened(socket: WebSocket) = synchronized(connectionLock) {
        if (ws !== socket || closed) {
            socket.close(1000, "stale connection")
            return@synchronized
        }
        val open = OpenSocket(socket, sessionRevision)
        connected = open
        connecting = false
        reconnectAttempt = 0
        connectionReady.complete(open)
    }

    private fun disconnected(socket: WebSocket, error: LuxoError, subscriptionError: LuxoError? = null, expired: Boolean = false) {
        val failure: LuxoError
        val observers = synchronized(connectionLock) {
            if (ws !== socket) return
            ws = null
            failure = subscriptionError ?: LuxoError("NetworkError", 0, error.message)
            val observers = disconnectObservers()
            if (expired) {
                authError = error
                beginRenewal()
            }
            failPending(error, failure, reconnect = true)
            observers
        }
        notifyDisconnected(observers, failure)
    }

    // Capture only established observers while holding the lifecycle lock.
    private fun disconnectObservers(): List<(LuxoError) -> Unit> = subscriptions.values.mapNotNull {
        if (it.acknowledgement == null) it.observer?.onError else null
    }

    private fun notifyDisconnected(observers: List<(LuxoError) -> Unit>, error: LuxoError) {
        // Retire all subscriptions first; one application's exception must not hide other failures.
        var failure: Throwable? = null
        for (observer in observers) {
            try { observer(error) }
            catch (thrown: Throwable) {
                if (failure == null) failure = thrown
                else if (failure !== thrown) failure.addSuppressed(thrown)
            }
        }
        failure?.let { throw it }
    }

    // Only lifecycle changes take this lock; data delivery does not wait for refresh.
    private fun beginRenewal() {
        if (closed || onTokenExpired == null || renewalReady != null) return
        reconnectJob?.cancel()
        reconnectJob = null
        val revision = credentialRevision
        val ready = CompletableDeferred<Unit>()
        renewalReady = ready
        renewalJob = scope.launch { renewToken(revision, ready) }
    }

    private suspend fun renewToken(revision: Long, ready: CompletableDeferred<Unit>) {
        val worker = scope.async(start = CoroutineStart.LAZY) {
            val eligible = synchronized(connectionLock) { !closed && credentialRevision == revision }
            if (eligible) onTokenExpired?.invoke() else null
        }
        try {
            val token = withTimeout(timeoutMillis) { worker.await() }
            if (token.isNullOrEmpty()) throw LuxoError("Unauthorized", 401, "token renewal failed")
            synchronized(connectionLock) {
                if (closed || credentialRevision != revision || renewalReady !== ready) return
                currentToken = token
                credentialRevision++
                authError = null
                finishRenewal(ready, null)
            }
        } catch (_: Exception) {
            synchronized(connectionLock) {
                if (closed || credentialRevision != revision || renewalReady !== ready) return
                val error = LuxoError("Unauthorized", 401, "token renewal failed")
                authError = error
                finishRenewal(ready, error)
            }
        } finally { worker.cancel() }
    }

    private fun finishRenewal(ready: CompletableDeferred<Unit>, error: LuxoError?) {
        renewalReady = null
        renewalJob = null
        if (autoReconnect) scheduleReconnect()
        if (error == null) ready.complete(Unit) else ready.completeExceptionally(error)
    }

    private fun scheduleReconnect() {
        if (closed || authError != null || renewalReady != null || connected != null || connecting || reconnectJob != null) return
        connectionReady = CompletableDeferred()
        val delayMs = reconnectJitter(reconnectAttempt++, maxReconnectDelayMs)
        reconnectJob = scope.launch {
            delay(delayMs)
            synchronized(connectionLock) {
                if (!isActive) return@synchronized
                reconnectJob = null
                connect()
            }
        }
    }

    private fun failPending(
        error: LuxoError, subscriptionError: LuxoError = error, reconnect: Boolean = false,
        retiredRecovery: CoroutineScope? = null,
    ) {
        val waiting = connected?.drain
        connected = null
        connecting = false
        val ready = connectionReady
        drainJob?.cancel()
        drainJob = null
        // Publish the wait before an unconfined caller can retry on failure completion.
        val forward = reconnect && (error.error == "ConnectionError" || renewalReady != null)
        if (reconnect && autoReconnect) scheduleReconnect()
        // Cancellation may immediately resume an unconfined setup caller.
        // Publish the new connection state first and retire old workers before
        // pending operations can run their own callbacks.
        if (retiredRecovery != null) {
            if (connectionReady === ready && !ready.isCompleted) connectionReady = CompletableDeferred()
            retiredRecovery.cancel()
        }
        ready.completeExceptionally(error)
        for (deferred in pendingCalls.values) deferred.completeExceptionally(error)
        pendingCalls.clear()
        pendingSealedSchemas?.clear()
        for (subscription in subscriptions.values) {
            subscription.retire()
            subscription.acknowledgement?.completeExceptionally(subscriptionError)
        }
        subscriptions.clear()
        if (forward) waiting?.complete(Unit) else waiting?.completeExceptionally(error)
    }

    private fun handleJsonMessage(text: String, socket: WebSocket) {
        val json = try {
            if (hasSealedResponses) decodeSealedWebSocketJSON(text) { id, stream ->
                if (stream) subscriptions[id]?.responseSchema else pendingSealedSchemas?.get(id)
            } else decodeLuxoJSON(text).jsonObject
        } catch (_: IllegalArgumentException) {
            // Parsing only: application callback failures must not be swallowed.
            val error = LuxoError("ParseError", 0, "invalid WebSocket JSON message")
            try { disconnected(socket, error, error) }
            finally { socket.close(1007, "invalid JSON") }
            return
        }
        val end = json["\$end"]
        if (end != null) {
            if (json.containsKey("\$sub") || json.containsKey("\$stream") || json.containsKey("\$id")) return
            val id = webSocketJSONRequestID(end) ?: return
            finishSubscription(id, TransportMode.JSON, webSocketJSONTerminalError(json))
            return
        }
        val subscription = json["\$sub"]
        if (subscription != null) {
            val id = webSocketJSONRequestID(subscription) ?: return
            val error = decodeLuxoJsonError(json, 0)
            val ok = json["ok"] as? JsonPrimitive
            if (error == null && (ok == null || ok.isString || ok.booleanOrNull != true)) return
            acknowledgeSubscription(id, TransportMode.JSON, error)
            return
        }
        val stream = json["\$stream"]
        if (stream != null) {
            val id = webSocketJSONRequestID(stream) ?: return
            val data = json["data"]
            if (data != null) deliver(id, TransportMode.JSON, data)
            else {
                val subscription = subscriptions[id]
                if (subscription?.mode == TransportMode.JSON && subscription.acknowledgement == null) {
                    failSubscriptionPayload(id, subscription, LuxoError("ParseError", 0, "missing JSON response data"))
                }
            }
            return
        }
        handleJsonCall(json)
    }

    private fun handleJsonCall(json: JsonObject) {
        val id = webSocketJSONRequestID(json["\$id"]) ?: return
        val deferred = pendingCalls.remove(id) ?: return
        val error = decodeLuxoJsonError(json, 0)
        if (error != null) deferred.completeExceptionally(error)
        else {
            val data = json["data"]
            if (data != null) deferred.complete(data)
            else deferred.completeExceptionally(LuxoError("ParseError", 0, "missing JSON response data"))
        }
    }

    private fun handleBinaryMessage(bytes: ByteArray, socket: WebSocket) {
        if (bytes.size == 1 && bytes[0] == DRAIN) {
            beginDrain(socket)
            return
        }
        if (bytes.size < 2) {
            invalidBinaryMessage(socket)
            return
        }
        val type = (bytes[0].toInt() and 0xff).toLong()
        if (type !in LuxoBinaryProtocol.CALL_SUCCESS.toLong()..LuxoBinaryProtocol.CALL_ERROR.toLong() &&
            type !in LuxoBinaryProtocol.STREAM.toLong()..LuxoBinaryProtocol.STREAM_ERROR.toLong()) {
            invalidBinaryMessage(socket)
            return
        }
        val dec = LuxoDecoder(bytes)
        val id = try {
            dec.readVarint() // The validated frame tag occupies exactly one byte.
            dec.readVarint()
        } catch (_: Exception) {
            invalidBinaryMessage(socket)
            return
        }
        if (type == LuxoBinaryProtocol.SUBSCRIBE_SUCCESS.toLong()) {
            val error = if (dec.remaining() == 0) null else
                LuxoError("ParseError", 0, "trailing subscription acknowledgement bytes")
            acknowledgeSubscription(id, TransportMode.BINARY, error)
            return
        }
        handleBinaryPayload(type, id, dec.readRemainingBytes())
    }

    private fun invalidBinaryMessage(socket: WebSocket) {
        val error = LuxoError("ParseError", 0, "invalid WebSocket Binary message")
        try { disconnected(socket, error, error) }
        finally { socket.close(1007, "invalid Binary") }
    }

    private fun handleBinaryPayload(type: Long, id: Long, payload: ByteArray) {
        when (type) {
            LuxoBinaryProtocol.CALL_SUCCESS.toLong() -> {
                val pending = pendingCalls.remove(id) ?: return
                if (payload.isEmpty()) pending.completeExceptionally(LuxoBinaryProtocol.missingResponse())
                else pending.complete(payload)
            }
            LuxoBinaryProtocol.CALL_ERROR.toLong() -> pendingCalls.remove(id)?.completeExceptionally(
                LuxoBinaryProtocol.decodeError(payload, 0),
            )
            LuxoBinaryProtocol.STREAM.toLong() -> {
                if (payload.isEmpty()) {
                    val subscription = subscriptions[id]
                    if (subscription?.mode == TransportMode.BINARY && subscription.acknowledgement == null) {
                        failSubscriptionPayload(id, subscription, LuxoBinaryProtocol.missingResponse())
                    }
                } else deliver(id, TransportMode.BINARY, payload)
            }
            else -> handleBinarySubscriptionResult(type, id, payload)
        }
    }

    private fun handleBinarySubscriptionResult(type: Long, id: Long, payload: ByteArray) {
        // The header whitelist leaves only setup errors and terminal tags on this cold path.
        val error = if (type == LuxoBinaryProtocol.STREAM_COMPLETE.toLong()) {
            if (payload.isEmpty()) null else LuxoError("ParseError", 0, "completion frame has trailing payload")
        } else LuxoBinaryProtocol.decodeError(payload, 0)
        finishSubscription(id, TransportMode.BINARY, error, terminal = type != LuxoBinaryProtocol.SUBSCRIBE_ERROR.toLong())
    }

    private fun deliver(id: Long, mode: TransportMode, data: Any) {
        val subscription = subscriptions[id] ?: return
        if (subscription.mode == mode && subscription.acknowledgement == null) subscription.deliver(this, id, data)
    }

    private fun failDecoding(id: Long, subscription: Subscription<*>, cause: Exception) {
        // A custom message accessor must not prevent authoritative local retirement.
        val message = try { cause.message } catch (_: Exception) { null }
        failSubscriptionPayload(id, subscription, LuxoError("DecodeError", 0, message ?: "invalid subscription payload"))
    }

    private fun retireSubscription(id: Long, subscription: Subscription<*>): Boolean {
        if (!subscriptions.remove(id, subscription)) return false
        subscription.retire()
        return true
    }

    private fun failSubscriptionPayload(id: Long, subscription: Subscription<*>, error: LuxoError) {
        synchronized(connectionLock) {
            if (!retireSubscription(id, subscription)) return
            // Remote cancellation is advisory; a failed write must not restore local state.
            try { sendCancellation(id, subscription.mode) } catch (_: Exception) { }
        }
        subscription.observer?.onError?.invoke(error)
    }

    /**
     * Explicitly opt in to recovery of an acknowledged stream after ServiceRestart.
     * Read a durable cursor on every attempt. Forward the supplied observer and
     * data callback to exactly one generated subscription on this transport.
     * The transport owns cancellation from ACK, including any suspension
     * before the subscribe callback returns its handle.
     */
    suspend fun <C, T> subscribeResumable(
        cursor: suspend () -> C,
        subscribe: suspend (C, StreamObserver, (T) -> Unit) -> (() -> Unit),
        observer: StreamObserver,
        onData: (T) -> Unit,
    ): () -> Unit {
        kotlin.coroutines.coroutineContext.ensureActive()
        requireNotNull(observer.onError) { "resumable subscriptions require an error observer" }
        val session = synchronized(connectionLock) {
            if (closed) throw LuxoError("ConnectionError", 0, "WebSocket closed by client")
            recoveryScope ?: (scope + SupervisorJob(scope.coroutineContext.job)).also { recoveryScope = it }
        }
        return ResumingStream(cursor, subscribe, observer, onData, maxReconnectDelayMs).start(session)
    }

    override suspend fun <T> subscribe(
        api: String,
        decoder: (Any) -> T,
        params: Map<String, Any?>,
        observer: StreamObserver?,
        handler: (T) -> Unit,
    ): () -> Unit = subscribeRequest(api, decoder, params, observer, handler, null)

    override suspend fun <T> subscribe(
        api: String, decoder: (Any) -> T, request: GeneratedRequest,
        observer: StreamObserver?, handler: (T) -> Unit,
    ): () -> Unit = subscribeRequest(api, decoder, emptyMap(), observer, handler, request)

    private suspend fun <T> subscribeRequest(
        api: String, decoder: (Any) -> T, params: Map<String, Any?>,
        observer: StreamObserver?, handler: (T) -> Unit, generated: GeneratedRequest?,
    ): () -> Unit {
        val socket = awaitConnection()
        val acknowledgement = CompletableDeferred<() -> Unit>()
        val id = withWritableSocket(socket) { target ->
            // Allocate and enqueue in the same critical section to preserve ID order.
            val id = nextWebSocketRequestID(requestIdCounter)
            val mode = currentMode
            val responseSchema = currentSchema[api]?.takeIf { it.responseType != null }
            val message = subscriptionMessage(id, api, params, mode, generated)
            kotlin.coroutines.coroutineContext.ensureActive()
            // Encoding can consume the last part of the original connection wait.
            validateWritable(target)
            val subscription = Subscription(mode, decoder, handler, observer, acknowledgement, responseSchema)
            subscriptions[id] = subscription
            try {
                if (!send(message, target.open.socket)) throw LuxoError("ConnectionError", 0, "failed to send subscription")
            } catch (error: Exception) {
                retireSubscription(id, subscription)
                throw error
            }
            id
        }
        return try {
            withTimeout(timeoutMillis) { acknowledgement.await() }
        } catch (_: TimeoutCancellationException) {
            retireWaitingSubscription(id)
            throw LuxoError("TimeoutError", 0, "subscription timed out after ${timeoutMillis}ms")
        } catch (error: CancellationException) {
            retireWaitingSubscription(id)
            throw error
        }
    }

    private fun retireWaitingSubscription(id: Long) {
        // Local timeout/cancellation remains authoritative if the advisory write fails.
        try { unsubscribe(id) } catch (_: Exception) { }
    }

    private fun acknowledgeSubscription(id: Long, mode: TransportMode, error: LuxoError?) {
        if (error != null) {
            finishSubscription(id, mode, error, terminal = false)
            return
        }
        synchronized(connectionLock) {
            val subscription = subscriptions[id] ?: return
            if (subscription.mode != mode) return
            val acknowledgement = subscription.acknowledgement ?: return
            subscription.acknowledgement = null
            val cancel = { unsubscribe(id) }
            subscription.observer?.registration?.set(cancel)
            acknowledgement.complete(cancel)
        }
    }

    private fun finishSubscription(id: Long, mode: TransportMode, error: LuxoError?, terminal: Boolean = true) {
        val subscription = synchronized(connectionLock) {
            val current = subscriptions[id] ?: return
            if (current.mode != mode) return
            retireSubscription(id, current)
            val acknowledgement = current.acknowledgement
            if (acknowledgement != null) {
                acknowledgement.completeExceptionally(if (terminal)
                    LuxoError("ParseError", 0, "stream ended before subscription acknowledgement") else requireNotNull(error))
                return
            }
            current
        }
        // Remove first and notify outside the lifecycle lock: callbacks may cancel or close.
        if (error != null) subscription.observer?.onError?.invoke(error)
        else subscription.observer?.onComplete?.invoke()
    }

    private fun subscriptionMessage(id: Long, api: String, params: Map<String, Any?>, mode: TransportMode, generated: GeneratedRequest?): Any {
        if (mode == TransportMode.BINARY) {
            val meta = requireSchema(api)
            val body = if (generated == null) LuxoBinaryProtocol.encodeRequest(meta, params)
                else LuxoBinaryProtocol.encodeRequest(meta, generated)
            return LuxoBinaryProtocol.subscribeFrame(id, body).toByteString()
        }
        val meta = currentSchema[api]
        return encodeLuxoJSON(buildJsonObject {
            putLuxoParams(generated?.toJSONParameters() ?: params, meta)
            put("\$id", webSocketJSONID(id))
            put("\$sub", api)
        })
    }

    private fun requireSchema(api: String): APISchemaEntry = currentSchema[api]
        ?: throw LuxoError("ConfigError", 0, "no schema for API \"$api\" — binary mode requires schema")

    private fun validateEncodingSocket(open: OpenSocket) {
        if (connected === open) return
        if (sessionRevision != open.session) throw LuxoError("CancelledError", 0, "WebSocket credentials changed")
        throw LuxoError("ConnectionError", 0, "WebSocket connection changed while encoding")
    }

    private fun send(message: Any, socket: WebSocket? = ws): Boolean = when (message) {
        is ByteString -> socket?.send(message) == true
        is String -> socket?.send(message) == true
        else -> false
    }

    private fun unsubscribe(id: Long) = synchronized(connectionLock) {
        val subscription = subscriptions.remove(id) ?: return@synchronized
        subscription.retire()
        sendCancellation(id, subscription.mode)
    }

    private fun sendCancellation(id: Long, mode: TransportMode) {
        if (connected == null) return
        if (mode == TransportMode.BINARY) {
            send(LuxoBinaryProtocol.unsubscribeFrame(id).toByteString())
        } else {
            send(buildJsonObject { put("\$unsub", webSocketJSONID(id)) }.toString())
        }
    }

    fun close() {
        val socket = synchronized(connectionLock) {
            closed = true
            recoveryScope?.cancel()
            recoveryScope = null
            credentialRevision++
            renewalJob?.cancel()
            renewalJob = null
            renewalReady?.completeExceptionally(LuxoError("ConnectionError", 0, "WebSocket closed by client"))
            renewalReady = null
            reconnectJob?.cancel()
            reconnectJob = null
            val socket = ws
            ws = null
            failPending(LuxoError("ConnectionError", 0, "WebSocket closed by client"))
            socket
        }
        socket?.close(1000, "client close")
        scope.cancel()
    }
}
