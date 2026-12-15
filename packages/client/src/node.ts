import { Buffer } from 'node:buffer'
import { connect } from 'node:http2'
import type { ClientHttp2Session } from 'node:http2'
import { isIP, type Socket } from 'node:net'
import { FetchTransport } from './transport'
import type { HTTPResponse, TransportOptions } from './transport'
import { HTTP2Exchange } from './node-http2-exchange'

export interface NodeHTTP2TLSOptions {
  ca?: string | Uint8Array
  cert?: string | Uint8Array
  key?: string | Uint8Array
  passphrase?: string
}

export interface NodeHTTP2Options extends TransportOptions {
  tls?: NodeHTTP2TLSOptions
  /** Per transport, with no unbounded waiting queue. Default: 16. */
  maxConcurrentRequests?: number
  /** Encoded body limits. Defaults: 2 MiB in each direction. */
  maxRequestBytes?: number
  maxResponseBytes?: number
}

interface Connection {
  readonly session: ClientHttp2Session
  readonly pending: Set<HTTP2Exchange>
  readonly release: (exchange: HTTP2Exchange) => void
  readonly retire: () => void
  ready: boolean
  peerMaximum: number
}

/** Native Node HTTP/2 I/O; protocol, auth, cancellation and refresh remain shared. */
export class NodeHTTP2Transport extends FetchTransport {
  private readonly origin: string
  private readonly path: string
  private readonly servername: string
  private readonly maximum: number
  private readonly requestLimit: number
  private readonly responseLimit: number
  private readonly tls: { ca?: string | Buffer, cert?: string | Buffer, key?: string | Buffer, passphrase?: string }
  private current?: Connection
  private draining?: Set<Connection>
  private pendingCount = 0
  private closed = false
  private readonly refreshAbort?: AbortController

  constructor(private readonly address: string, options: NodeHTTP2Options = {}) {
    super(address, options)
    if (options.onTokenExpired) {
      this.refreshAbort = new AbortController()
      this.refreshAbortSignal = this.refreshAbort.signal
    }
    const url = new URL(address)
    if (url.protocol !== 'https:' || url.username || url.password) throw new Error('Node HTTP/2 requires an HTTPS endpoint without URL credentials')
    this.origin = url.origin
    this.path = url.pathname + url.search
    const hostname = url.hostname.replace(/^\[|\]$/g, '')
    this.servername = isIP(hostname) ? '' : hostname
    this.maximum = positiveLimit(options.maxConcurrentRequests ?? 16)
    this.requestLimit = positiveLimit(options.maxRequestBytes ?? 2 * 1024 * 1024)
    this.responseLimit = positiveLimit(options.maxResponseBytes ?? 2 * 1024 * 1024)
    this.tls = { ca: material(options.tls?.ca), cert: material(options.tls?.cert),
      key: material(options.tls?.key), passphrase: options.tls?.passphrase }
  }

  close(): void {
    if (this.closed) return
    this.closed = true
    this.refreshAbort?.abort()
    if (this.current) this.terminate(this.current)
    this.current = undefined
    if (this.draining) {
      for (const connection of this.draining) this.terminate(connection)
      this.draining = undefined
    }
  }

  private terminate(connection: Connection): void {
    for (const exchange of connection.pending) exchange.fail(new DOMException('Node HTTP/2 transport closed', 'AbortError'))
    connection.session.destroy()
  }

  protected override executeRequest(endpoint: string, init: RequestInit): Promise<HTTPResponse> {
    try {
      if (this.closed) throw new Error('Node HTTP/2 transport closed')
      if (endpoint !== this.address) throw new Error('Node HTTP/2 endpoint mismatch')
      if (this.pendingCount >= this.maximum) throw new Error('Node HTTP/2 request capacity exceeded')
      const body = this.requestBody(init)
      if (!init.headers || init.headers instanceof Headers || Array.isArray(init.headers)) throw new Error('normalized request headers required')
      const connection = this.connection()
      if (connection.pending.size >= connection.peerMaximum) throw new Error('HTTP/2 peer request capacity exceeded')
      const stream = connection.session.request({ ...init.headers, ':method': 'POST', ':path': this.path })
      const exchange = new HTTP2Exchange(stream, init.signal, this.responseLimit, connection.release, connection.retire)
      connection.pending.add(exchange)
      this.pendingCount++
      exchange.start(body)
      return exchange.response
    } catch (error) {
      if (this.current) this.retire(this.current)
      return Promise.reject(error)
    }
  }

  private requestBody(init: RequestInit): string | Uint8Array | ArrayBuffer {
    const body = init.body
    if (init.method !== 'POST' || !(typeof body === 'string' || body instanceof Uint8Array || body instanceof ArrayBuffer)) {
      throw new Error('unsupported Node HTTP/2 request')
    }
    const bytes = typeof body === 'string' ? Buffer.byteLength(body) : body.byteLength
    if (bytes > this.requestLimit) throw new Error('Node HTTP/2 request body exceeds limit')
    return body
  }

  private connection(): Connection {
    if (this.current) {
      const { session, pending } = this.current
      if (!session.closed && !session.destroyed) return this.current
      if (pending.size) throw new Error('previous HTTP/2 connection is terminating')
    }
    const session = connect(this.origin, { ...this.tls, rejectUnauthorized: true,
      servername: this.servername, minVersion: 'TLSv1.2',
      maxSessionMemory: 10, settings: { enablePush: false } })
    const connection: Connection = {
      session, pending: new Set(), ready: false, peerMaximum: this.maximum,
      release: exchange => this.release(connection, exchange),
      retire: () => this.retire(connection),
    }
    this.current = connection
    let socket: Socket | undefined
    session.on('connect', (_, stream) => {
      socket = stream
      if (session.alpnProtocol !== 'h2') session.destroy(new Error('TLS peer did not negotiate HTTP/2'))
    })
    session.on('remoteSettings', settings => {
      connection.ready = true
      connection.peerMaximum = Math.min(this.maximum, settings.maxConcurrentStreams ?? this.maximum)
    })
    session.on('error', () => {}) // Outstanding streams receive their own terminal error.
    session.on('goaway', () => {
      // Keep admitted streams on their original session. Only new calls may dial again.
      if (this.current !== connection) return
      this.current = undefined
      // After GOAWAY, Node can wait indefinitely for the peer's FIN. Only retire
      // the socket once HTTP/2 has finished its streams and TLS has flushed.
      socket?.once('finish', () => {
        if (session.closed && session.destroyed) socket?.destroy()
      })
      if (connection.pending.size) {
        this.draining ??= new Set()
        this.draining.add(connection)
      } else session.close()
    })
    return connection
  }

  private retire({ session, pending, ready }: Connection): void {
    if (ready && !session.connecting) return
    // Pending streams cannot emit close until an unfinished TLS session is destroyed.
    for (const exchange of pending) if (!exchange.closing) return
    session.destroy()
  }

  private release(connection: Connection, exchange: HTTP2Exchange): void {
    connection.pending.delete(exchange)
    this.pendingCount--
    if (connection.pending.size) return
    const { session, ready } = connection
    if (this.current !== connection) {
      this.draining?.delete(connection)
      session.close()
    } else if (session.connecting || !ready) {
      session.destroy()
      this.current = undefined
    }
  }
}

function positiveLimit(value: number): number {
  if (!Number.isSafeInteger(value) || value <= 0 || value > 0x7fffffff) throw new Error('invalid Node HTTP/2 limit')
  return value
}

function material(value: string | Uint8Array | undefined): string | Buffer | undefined {
  return value instanceof Uint8Array ? Buffer.from(value) : value
}
