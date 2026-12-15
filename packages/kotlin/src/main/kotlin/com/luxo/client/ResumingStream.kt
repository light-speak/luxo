package com.luxo.client

import java.util.concurrent.atomic.AtomicBoolean
import java.util.concurrent.atomic.AtomicReference
import kotlin.math.min
import kotlin.random.Random
import kotlinx.coroutines.*

internal fun reconnectJitter(attempt: Int, maximumMillis: Long): Long {
    val ceiling = min(1000L * (1L shl min(attempt, 14)), maximumMillis).coerceAtLeast(0)
    return Random.nextLong((ceiling + 1) / 2, ceiling + 1)
}

// Only opt-in subscriptions own a recovery job. A terminal can reach the
// observer before subscribe resumes from its ACK, so publish it independently.
internal class ResumingStream<C, T>(
    private val cursor: suspend () -> C,
    private val subscribe: suspend (C, StreamObserver, (T) -> Unit) -> (() -> Unit),
    private val observer: StreamObserver,
    private val onData: (T) -> Unit,
    private val maximumDelay: Long,
) {
    private val established = CompletableDeferred<Unit>()
    private val stop = AtomicReference<(() -> Unit)?>(null)

    suspend fun start(scope: CoroutineScope): () -> Unit {
        val job = scope.launch(start = CoroutineStart.UNDISPATCHED) { run() }
        job.invokeOnCompletion { failure ->
            if (failure != null) established.completeExceptionally(failure)
            unsubscribe()
        }
        try {
            established.await()
        } catch (failure: Throwable) {
            job.cancel()
            unsubscribe()
            throw failure
        }
        return {
            job.cancel()
            unsubscribe()
        }
    }

    private fun unsubscribe() {
        // Local retirement remains authoritative when the socket has gone away.
        try { stop.getAndSet(null)?.invoke() } catch (_: Exception) { }
    }

    private suspend fun run() {
        val failure = try {
            receive()
        } catch (error: Exception) {
            currentCoroutineContext().ensureActive()
            if (established.completeExceptionally(error)) return
            error as? LuxoError ?: LuxoError("ResumeError", 0, "subscription recovery failed")
        }
        currentCoroutineContext().ensureActive()
        if (failure == null) observer.onComplete?.invoke()
        else observer.onError?.invoke(failure)
    }

    private suspend fun receive(): LuxoError? {
        val context = currentCoroutineContext()
        var restarts = 0
        while (true) {
            context.ensureActive()
            val checkpoint = cursor()
            context.ensureActive()
            val ended = CompletableDeferred<LuxoError?>()
            val delivered = AtomicBoolean()
            val events = StreamObserver({ ended.complete(null) }, { ended.complete(it) }).also {
                it.registration = stop
            }
            val cancel = subscribe(checkpoint, events) { value ->
                if (context.isActive && !ended.isCompleted) {
                    onData(value)
                    delivered.set(true)
                }
            }
            stop.set(cancel)
            context.ensureActive()
            established.complete(Unit)
            val error = ended.await()
            stop.set(null)
            if (delivered.get()) restarts = 0
            if (error?.error != "ServiceRestart" || error.code != 503 || restarts >= 5) return error
            delay(reconnectJitter(restarts++, maximumDelay))
        }
    }
}
