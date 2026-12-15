import { LuxoError } from './error'
import type { StreamObserver } from './transport'

/** A resumable API must accept an application checkpoint and replay events after it. */
export interface ResumableSubscription<C, T> {
  /** Read the last durably processed cursor before every new subscription. */
  cursor: () => C | Promise<C>
  /** Open one new subscription on this transport, forwarding both callbacks. */
  subscribe: (cursor: C, onData: (value: T) => void, observer: StreamObserver) => Promise<() => void>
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
  private stopped?: 'cancelled' | 'terminal'

  constructor(private readonly options: ResumableSubscription<C, T>, private readonly sessions: Set<() => void>) {}

  async start(): Promise<() => void> {
    this.sessions.add(this.cancel)
    try {
      await this.open()
    } catch (error) {
      if (this.stopped === 'cancelled') throw cancelledSubscription()
      this.cancel()
      throw error
    }
    // An acknowledged stream can finish normally before its handle arrives.
    if (this.stopped === 'cancelled') throw cancelledSubscription()
    return this.cancel
  }

  private readonly cancel = (): void => {
    if (this.stopped) return
    this.stopped = 'cancelled'
    this.sessions.delete(this.cancel)
    if (this.timer !== undefined) clearTimeout(this.timer)
    const attempt = this.current
    this.current = undefined
    attempt?.cancel()
  }

  private async open(): Promise<void> {
    const cursor = await this.options.cursor()
    if (this.stopped) return
    const attempt = new ResumeAttempt(error => this.finish(attempt, error))
    this.current = attempt
    const stop = await this.options.subscribe(cursor, value => {
      if (this.current !== attempt) return
      this.options.onData(value)
      this.restarts = 0
    }, attempt)
    // ACK and termination may both arrive before the Promise continuation.
    if (attempt.retired) attempt.cancel(stop)
    else attempt.stop = stop
  }

  private finish(attempt: ResumeAttempt, error?: LuxoError): void {
    if (this.current !== attempt) return
    attempt.retired = true
    this.current = undefined
    if (error?.error === 'ServiceRestart' && error.code === 503 && this.restarts < 5) {
      const delay = reconnectJitter(1000 * 2 ** this.restarts++)
      this.timer = setTimeout(() => { void this.resume() }, delay)
      return
    }
    this.stopped = 'terminal'
    this.sessions.delete(this.cancel)
    if (error) this.options.onError(error)
    else this.options.onComplete?.()
  }

  private async resume(): Promise<void> {
    this.timer = undefined
    if (this.stopped) return
    try {
      await this.open()
    } catch (cause) {
      // Preserve cancellation until dispatch, outside the recovery Promise.
      queueMicrotask(() => {
        if (this.stopped) return
        this.cancel()
        this.options.onError(cause instanceof LuxoError ? cause : new LuxoError('ResumeError', 0, 'subscription recovery failed'))
      })
    }
  }
}
