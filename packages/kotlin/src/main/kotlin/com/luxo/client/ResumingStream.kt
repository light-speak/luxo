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
    private val stop = AtomicReference<(() -> Unit)?>(null)
    @Volatile private var setupCaller: Job? = null

    suspend fun start(scope: CoroutineScope): () -> Unit {
        // Retirement must release the setup caller even if user code suspends
        // in NonCancellable. The gate and worker are siblings in the session.
        val established = CompletableDeferred<Unit>(scope.coroutineContext.job)
        // The undispatched launch can read the cursor, send and receive an
        // ACK before the caller ever suspends in await().
        setupCaller = currentCoroutineContext()[Job]
        val job = scope.launch(start = CoroutineStart.UNDISPATCHED) { run(established) }
        job.invokeOnCompletion { failure ->
            if (failure != null) established.completeExceptionally(failure)
            unsubscribe()
        }
        try {
            established.await()
            currentCoroutineContext().ensureActive()
        } catch (failure: Throwable) {
            job.cancel()
            established.cancel()
            unsubscribe()
            throw failure
        } finally {
            setupCaller = null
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

    private suspend fun run(established: CompletableDeferred<Unit>) {
        val failure = try {
            receive(established)
        } catch (error: Exception) {
            currentCoroutineContext().ensureActive()
            if (established.completeExceptionally(error)) return
            error as? LuxoError ?: LuxoError("ResumeError", 0, "subscription recovery failed")
        }
        currentCoroutineContext().ensureActive()
        if (failure == null) observer.onComplete?.invoke()
        else observer.onError?.invoke(failure)
    }

    private fun ensureReceiving(job: Job) {
        job.ensureActive()
        setupCaller?.ensureActive()
    }

    private suspend fun receive(established: CompletableDeferred<Unit>): LuxoError? {
        val job = currentCoroutineContext().job
        var restarts = 0
        while (true) {
            ensureReceiving(job)
            val checkpoint = cursor()
            ensureReceiving(job)
            val ended = CompletableDeferred<LuxoError?>()
            val delivered = AtomicBoolean()
            val events = StreamObserver({ ended.complete(null) }, { ended.complete(it) }).also {
                it.registration = stop
            }
            val cancel = subscribe(checkpoint, events) { value ->
                if (setupCaller?.isActive != false && job.isActive && !ended.isCompleted) {
                    onData(value)
                    delivered.set(true)
                }
            }
            stop.set(cancel)
            ensureReceiving(job)
            // A terminal may already be waiting. Recovery belongs to the
            // transport even if it runs before the setup caller resumes.
            setupCaller = null
            established.complete(Unit)
            val error = ended.await()
            stop.set(null)
            if (delivered.get()) restarts = 0
            if (error?.error != "ServiceRestart" || error.code != 503 || restarts >= 5) return error
            delay(reconnectJitter(restarts++, maximumDelay))
        }
    }
}
