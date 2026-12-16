import { LuxoError } from './error'
import type { StreamObserver } from './transport'

/** A resumable API must accept an application checkpoint and replay events after it. */
export interface ResumableSubscription<C, T> {
  /** Read the last durably processed cursor before every new subscription. */
  cursor: () => C | Promise<C>
  /** Open one new subscription on this transport, forwarding both callbacks. */
  subscribe: (cursor: C, onData: (value: T) => void, observer: StreamObserver) => Promise<() => void>
  /** Returned promises are ignored. Serialize async writes and await them in cursor. */
  onData: (value: T) => void
  onError: (error: LuxoError) => void
  onComplete?: () => void
}

export function reconnectJitter(ceiling: number): number {
  const floor = Math.ceil(ceiling / 2)
  return floor + Math.floor(Math.random() * (ceiling - floor + 1))
}

export function cancelledSubscription(): LuxoError {
  return new LuxoError('CancelledError', 0, 'subscription cancelled')
}

// Keep a handle even between enqueue and ACK. A retired attempt cannot send
// on another account's socket, report a terminal twice or replace its successor.
export class ResumeAttempt implements StreamObserver {
  stop?: () => void
  retired = false

  constructor(private readonly finish: (error?: LuxoError) => void) {}
  onComplete(): void { this.finish() }
  onError(error: LuxoError): void { this.finish(error) }

  cancel(stop = this.stop): void {
    this.retired = true
    try { stop?.() } catch { /* Local retirement survives a failed advisory cancellation. */ }
  }
}

export class ResumingStream<C, T> {
  private current?: ResumeAttempt
  private timer?: ReturnType<typeof setTimeout>
  private restarts = 0
  private stopped = false
  private setup?: { resolve: (cancel: () => void) => void; reject: (cause: unknown) => void }

  constructor(private readonly options: ResumableSubscription<C, T>, private readonly sessions: Set<() => void>) {}

  start(): Promise<() => void> {
    this.sessions.add(this.cancel)
    // Application cursor and factory promises may never settle. Keep the
    // caller's lifetime independent while still observing late outcomes.
    return new Promise((resolve, reject) => {
      this.setup = { resolve, reject }
      void this.resume()
    })
  }

  private acknowledge(): void {
    this.setup?.resolve(this.cancel)
    this.setup = undefined
  }

  private readonly cancel = (): void => {
    if (this.stopped) return
    this.stopped = true
    this.sessions.delete(this.cancel)
    this.setup?.reject(cancelledSubscription())
    this.setup = undefined
    if (this.timer !== undefined) clearTimeout(this.timer)
    const attempt = this.current
    this.current = undefined
    attempt?.cancel()
  }

  private finish(attempt: ResumeAttempt, error?: LuxoError): void {
    if (this.current !== attempt) return
    // Only acknowledged subscriptions emit a terminal. Its factory can
    // still be waiting to return a handle when recovery takes ownership.
    this.acknowledge()
    attempt.retired = true
    this.current = undefined
    if (error?.error === 'ServiceRestart' && error.code === 503 && this.restarts < 5) {
      const delay = reconnectJitter(1000 * 2 ** this.restarts++)
      this.timer = setTimeout(() => { void this.resume() }, delay)
      return
    }
    this.stopped = true
    this.sessions.delete(this.cancel)
    if (error) this.options.onError(error)
    else this.options.onComplete?.()
  }

  private async resume(): Promise<void> {
    this.timer = undefined
    if (this.stopped) return
    const attempt = new ResumeAttempt(error => this.finish(attempt, error))
    this.current = attempt
    try {
      const cursor = await this.options.cursor()
      if (attempt.retired) return
      const stop = await this.options.subscribe(cursor, value => {
        if (this.current !== attempt) return
        this.options.onData(value)
        this.restarts = 0
      }, attempt)
      // ACK and termination may both arrive before the Promise continuation.
      if (attempt.retired) attempt.cancel(stop)
      else {
        attempt.stop = stop
        this.acknowledge()
      }
    } catch (cause) {
      if (this.current !== attempt) return
      if (this.setup) {
        this.setup.reject(cause)
        this.setup = undefined
        this.cancel()
        return
      }
      // Give cancellation queued by a synchronously throwing factory the same
      // turn as a rejected factory promise. Dispatch outside the recovery task.
      await Promise.resolve()
      queueMicrotask(() => {
        if (this.current !== attempt) return
        this.cancel()
        this.options.onError(cause instanceof LuxoError ? cause : new LuxoError('ResumeError', 0, 'subscription recovery failed'))
      })
    }
  }
}
