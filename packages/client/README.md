<p align="center">
  <img src="https://raw.githubusercontent.com/light-speak/luxo/main/assets/logo.svg" alt="Luxo" width="200" />
</p>

<h3 align="center">@luxojs/client</h3>

<p align="center">
  TypeScript/JavaScript SDK for Luxo — build APIs at the speed of light.
</p>

<p align="center">
  <a href="https://www.npmjs.com/package/@luxojs/client/v/1.0.0-beta.3"><img src="https://img.shields.io/npm/v/@luxojs/client/beta.svg" alt="npm" /></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/License-Apache%202.0-blue.svg" alt="License" /></a>
</p>

<p align="center">
  <a href="#install">Install</a> ·
  <a href="#quick-start">Quick Start</a> ·
  <a href="#features">Features</a> ·
  <a href="https://github.com/light-speak/luxo/blob/main/README_CN.md">中文文档</a>
</p>

---

## Why Luxo?

**Luxo** /lɑːkèsuǒ/ — the path from database to client should be short. Instead, we turned it into a maze.

JSON repeats every field name on every response — like a memo that prints the letterhead on every line. GraphQL parses queries at runtime that were already hardcoded at compile time. ORMs reflect over structs again and again, doing work the compiler finished long ago. `SELECT *` fetches entire rows, only to throw most of them away by hand.

Every layer re-discovers what the layer before it already knew.

We started with one question: **from storage to screen, what is the minimum number of steps — and the minimum number of bytes at each step?**

**Lux** (Latin, *light*) — not a metaphor, but an engineering constraint. Binary encoding is decided at compile time. Field selection flows from client all the way down to SQL.

**O** (*origin*) — everything starts from the schema. Database tables, type definitions, codecs, client SDKs — all grown from a single `.luxo` file.

> **Luxo — One origin. Speed of light.**

## What Does This Package Do?

`@luxojs/client` is the **core transport layer** for Luxo. It connects your frontend (or any JS/TS environment) to a Luxo API server.

```
┌─────────────┐     ┌──────────────┐     ┌──────────────┐
│  Your Code  │ ──→ │ @luxojs/client│ ──→ │ Luxo Server  │
│  (React/Vue)│     │ HTTP/2 + WS  │     │  (Luvia)     │
└─────────────┘     └──────────────┘     └──────────────┘
                     JSON (dev)
                     Binary (prod, 3x smaller)
```

## Schema metadata

On the introspection `LuxoSchema` returned by the Vite plugin's `generateSDK`,
read `schema.apis.browse?.deprecatedReason` or `defaultPageSize` for API
metadata. The model and field entries expose descriptions, directives and
relationship metadata, including `viaPaths` and the federation keys.
Omitted properties read as `undefined`. Parameter `hasDefault` reports
whether a default exists. Keep the original Schema JSON for exact artifact comparisons.

## Typed query controls

Generated imports in this guide assume your code is in `src/` and the
[Vite plugin](https://www.npmjs.com/package/@luxojs/vite-plugin) writes to its
default `src/luxo/` directory. Adjust relative imports if you set `outDir`.

For a generated API `listUsers` exposing an Int `count` filter and sorter, the generated query helpers preserve the full Int64 range:

```ts
import { LuxoQuery_listUsers } from './luxo/queries.js'
const filters = [LuxoQuery_listUsers.count_eq(9007199254740993n)]
const sorters = [LuxoQuery_listUsers.count_desc()]
```

Pass these values to the generated `$filters` / `$sorters` arguments. The SDK generates each argument independently, only when the API advertises it in the Schema. A paginated API may support neither. The helpers cover the advertised fields and operators without a runtime Schema lookup. The server also checks dynamic requests and rejects unsupported filters or sort keys.

## Install

```bash
pnpm add --save-exact @luxojs/client@1.0.0-beta.3
```

## Quick Start

This JSON example assumes an API `getUser(id: Int)` with selectable `id` and
`name` fields and a paginated `listPosts` with selectable `id` and `title` fields.
Use an existing user ID, supply an access token for protected APIs, and provide
your application's `refreshToken()` helper for the renewal callback.

```ts
import { FetchTransport } from '@luxojs/client'

const transport = new FetchTransport('http://localhost:8080/luvia', {
  token: 'your-jwt-token',
  timeout: 30000,
  onTokenExpired: async () => {
    const { token } = await refreshToken()
    return token // auto-retry with new token
  },
})

// Every API call is one line
const user = await transport.call('getUser', { id: 1n, $select: 'id, name' })
const posts = await transport.call('listPosts', { page: 1n, pageSize: 20n, $select: 'id, title' })
```

## Features

### Native Node.js HTTP/2

`FetchTransport` limits collected response bodies to 2 MiB by default. Set
`maxResponseBytes` to a positive byte limit to override it. A streamed response
that exceeds the limit fails with `ParseError` and its reader is cancelled.
Custom HTTP executors returning only a completed `arrayBuffer()` must enforce
their own collection limit; the transport can only check that completed buffer.

Node applications can use the dedicated entry point with their generated client:

```ts
import { NodeHTTP2Transport } from '@luxojs/client/node'
import { LuxoClient } from './luxo/client.js'

const transport = new NodeHTTP2Transport('https://api.example.com/luvia', {
  mode: 'binary',
  timeout: 30000,
  maxConcurrentRequests: 16,
})
const client = new LuxoClient(transport)
// Use the generated client's API methods. Close on application shutdown.
// transport.close()
```

This transport uses Node's built-in HTTP/2 implementation and a reusable TLS
connection. It requires HTTPS with verified certificates and negotiated HTTP/2;
it does not silently fall back to HTTP/1.1 or replay failed requests. The existing
token-refresh policy remains shared with `FetchTransport`. After a graceful
GOAWAY, accepted requests can finish on the original connection. A new call
can open a replacement while the old connection drains. Both count toward the
same local concurrency limit. Once the last stream finishes, the client releases
the old TLS socket even if the peer keeps its side open. A stream refused by
GOAWAY fails without replay. `close()` cancels requests on all connections.

Requests above the local or known peer concurrency limit fail rather than enter
an unbounded queue. Encoded request and response bodies are each limited to
2 MiB by default (`maxRequestBytes` and `maxResponseBytes`). Cancelling one
request leaves other streams active. `close()` cancels pending requests and
permanently closes this transport. Private CAs and mutual TLS can be configured
through `tls.ca`, `tls.cert`, and `tls.key`; certificate verification stays enabled.

The Node entry point is separate from browser imports. Generated `create()`
calls and `FetchTransport` retain their existing fetch-based behavior.

### Fetch Transport

Uses native `fetch()` and the runtime's HTTP connection management. HTTP/2 multiplexing depends on the runtime, endpoint and negotiated protocol; the SDK cannot force browsers or Node.js to use HTTP/2. JSON mode also requires the native lossless-number APIs described below.

Custom HTTP headers are normalized once at construction. The SDK owns
`Content-Type` and `X-Luxo-Mode` regardless of casing; `setToken()` replaces the
authorization header and `setToken(null)` clears it. Requests reuse immutable
per-mode snapshots, so token updates do not change already-dispatched headers.
JSON parameters cannot replace the API name passed to `call()`.

```ts
import { LuxoClient } from './luxo/client.js'

const client = LuxoClient.create('https://api.example.com/luvia')
```

### WebSocket — Real-time Subscriptions

The first connection starts immediately. After a disconnect, new calls share
the automatic reconnect delay. The first retry waits 500–1,000 ms, with later
retries capped at 30 seconds. A successful connection resets the ten-attempt
budget. Changing accounts retires old waiters and keeps the scheduled dial
time for the new credentials.
Ordinary disconnects report `NetworkError`. A gateway restart (close code
`1012`) reports `ServiceRestart` (503) to subscriptions. A restarting module
ends only the affected streams with the same error. In-flight calls can have
unknown outcomes. The transport never replays calls or subscriptions.

`timeout` separately bounds connection setup, each response/subscription ACK and
token renewal. A stalled handshake fails its waiters with `TimeoutError` and
closes that socket; it is not a single deadline covering all these phases.

```ts
import { LuxoClient } from './luxo/client.js'

const ws = LuxoClient.create('wss://api.example.com/luvia', {
  token: 'your-jwt-token',
})
```

### Resume a durable stream during restarts

The WebSocket client advertises `luxo_drain=1` in its URL. A retiring Luvia
gateway can ask it to stop sending new work. The client acknowledges the drain,
keeps reading accepted responses, and queues unsent calls and subscriptions.
Each operation starts its own timeout when it first waits for a draining or
closing socket to be replaced. That budget covers the close, reconnect backoff,
any further handoffs and encoding. An expired operation returns `TimeoutError`
without sending. Other waiters can still use the replacement. A separate timer
handles a missing close event. Once sent, the response or acknowledgement has
its own timeout. Automatic renewal keeps queued work in the same session.
Changing credentials with `setToken` cancels old handoff waiters even after the
replacement opens. Switching back cannot revive them. A stream retired during
decoding cannot deliver that result.

客户端用 URL 参数 `luxo_drain=1` 协商平滑摘流。收到网关通知后继续接收已发请求的
响应，新调用和订阅共用新连接。每项操作从第一次等待摘流中或关闭中的连接被替换
时起独立计时，涵盖旧连接关闭、重连退避、后续交接和编码。超时返回
`TimeoutError`，不发帧，其他等待者仍可使用新连接。客户端另设定时器处理缺失的
关闭事件。发帧后单独计算响应或订阅确认超时。自动续签保留同一会话的排队请求。
手动切换凭据会取消旧会话的交接等待，即使新连接已就绪，切回原凭据也不会恢复。
解码期间订阅若已终止，客户端会丢弃该条数据。

Only use cursor recovery for an API backed by a durable event log. Read the
last **committed** cursor on each attempt, tolerate duplicates and forward the
supplied callbacks unchanged to one generated subscription on the same transport.

After an ACK, only `ServiceRestart` (503) starts recovery. Each attempt uses
a new subscription ID and jittered backoff. Five consecutive attempts without
a delivered event exhaust the budget. Setup failures, normal completion and
other errors end recovery. Cancel the returned handle when leaving the screen.
Closing the transport or changing credentials stops recovery. Pending setup
rejects with `CancelledError` without waiting for the cursor or factory. A
terminal event after the ACK counts as successful setup. A late handle is
cancelled, and an old factory's failure cannot stop its replacement.
Start new work after `setToken` returns. Calls made by synchronous cleanup
callbacks during an account switch are cancelled.

仅在服务端能按持久游标补发时使用。网关关闭码 `1012` 和模块滚动的单流结束都能
触发已确认订阅的恢复。每轮读取业务已提交的游标，处理端要能去重。连续五次恢复
仍无数据时停止。建立失败、正常结束、其他错误、取消、关闭和切换凭据都会停止恢复。
普通调用不会重放，断线时写入结果可能未知。关闭或切换账号时，尚在建立的订阅
立即返回 `CancelledError`，无需等待游标或工厂返回。ACK 之后收到终止通知仍算
建立成功。旧工厂迟到的句柄会被取消，迟到的异常不会中断新订阅。切号期间同步清理回调发起的
请求也会取消，请在 `setToken` 返回后再发起新请求。

#### Save events and their cursor in IndexedDB

`onData` returns `void`. TypeScript accepts an `async` callback, but the SDK
does not await it. If 42 commits before 41 fails, resuming after 42 can skip
41. Keep one write queue per subscription. Read the cursor only after all
earlier writes commit. A failed write must also block later writes.

`onData` 的返回类型是 `void`。TypeScript 允许传入 `async` 函数，SDK 不会等待它。
如果 42 先提交、41 写入失败，从 42 之后续订就会漏掉 41。下面按顺序保存事件，
续订前等队列写完。任意一笔失败，后续写入和续订都会停止。

Pass the same `WsTransport` to the client and the subscription. A manually
created transport defaults to JSON. For a production gateway that only accepts
Binary, use `new WsTransport(url, { mode: 'binary' })`.

客户端和订阅共用同一个 `WsTransport`。手动创建时默认使用 JSON。
连接只接受 Binary 的生产网关时，用 `new WsTransport(url, { mode: 'binary' })`。

```ts
import type { WsTransport } from '@luxojs/client'
import { LuxoClient } from './luxo/client.js'
import { watchInbox } from './inbox.js'

async function start(ws: WsTransport, db: IDBDatabase, account: string) {
  const client = new LuxoClient(ws)
  return watchInbox(ws, db, account, (after, data, observer) =>
    client.subscribeWatchEvents({ after }, data, observer))
}
```

Save the helper below as `inbox.ts`. Call `const stop = await start(ws, db, account)`
and `await stop()` on exit. Handle rejection from both. This example allows 128
uncommitted IDs, including the active write. The next ID stops intake and the
queue drains. After fixing storage or reducing load, start again to replay
everything after the committed cursor.

将下方示例保存为 `inbox.ts`，用 `const stop = await start(ws, db, account)` 启动，
退出时 `await stop()`，两处都要处理异常。示例最多保留 128 个未提交的 ID，
含正在写入的一笔。再来一条就停止接收，等已接收的写完。修复存储问题或降低
负载后重新启动，服务端从最后提交的游标之后补发。

<details>
<summary>IndexedDB helper · 保存事件和游标的 <code>inbox.ts</code></summary>

This example uses one consumer per account and feed. The server replays IDs in
increasing order after an exclusive `after: Int`, starting with positive IDs.
Pass an open IndexedDB database with a store created by
`db.createObjectStore('inbox')` in `onupgradeneeded` (no key path). The event
ID is the whole payload here. Its row and the cursor share one transaction.
Include tenant, project and filters in the key if they affect the feed.

每个账号、每条流只启动一个消费者。服务端按 ID 递增顺序补发 `after` 之后的事件，
ID 从正数开始。传入已打开的 IndexedDB 数据库，在 `onupgradeneeded` 中事先用
`db.createObjectStore('inbox')` 建无键路径的对象仓库。
这里事件本身就是 ID。事件和游标在同一事务提交。按需将租户、项目和筛选条件
一起放进游标键。

```ts
import type { ResumableSubscription, WsTransport } from '@luxojs/client'

function checkpoint(db: IDBDatabase, feed: string, id?: bigint) {
  return new Promise<bigint>((resolve, reject) => {
    const tx = db.transaction('inbox', id === undefined ? 'readonly' : 'readwrite')
    const store = tx.objectStore('inbox')
    const read = store.get(feed)
    let cursor = 0n
    tx.onabort = () => reject(tx.error ?? new Error('IndexedDB transaction aborted'))
    tx.oncomplete = () => resolve(cursor)
    read.onsuccess = () => {
      const saved: unknown = read.result
      if (saved !== undefined && typeof saved !== 'bigint') return tx.abort()
      cursor = saved ?? 0n
      if (id === undefined || id <= cursor) return
      store.put(id, [feed, id.toString()]) // IndexedDB keys cannot contain bigint
      store.put(id, feed)
      cursor = id
    }
  })
}

export async function watchInbox(
  ws: WsTransport, db: IDBDatabase, account: string,
  subscribe: ResumableSubscription<bigint, bigint>['subscribe'],
) {
  const feed = JSON.stringify([account, 'watchEvents'])
  let writes = Promise.resolve()
  let queued = 0
  let halted: { cause: unknown } | undefined
  let stop: (() => void) | undefined

  function halt(cause: unknown) {
    if (halted) return
    halted = { cause }
    stop?.()
    console.error(cause)
  }
  async function drain() {
    await writes
    if (halted) throw halted.cause
  }

  const cancel = await ws.subscribeResumable<bigint, bigint>({
    subscribe,
    async cursor() {
      await drain()
      return checkpoint(db, feed)
    },
    onData(id) {
      if (halted) return
      if (queued === 128) return halt(new Error('Inbox queue full'))
      queued++
      writes = writes.then(async () => {
        await checkpoint(db, feed, id)
        queued--
      })
      void writes.catch(halt) // Keep the queue rejected on storage failure.
    },
    onError: error => console.error(error),
  }).catch(async error => {
    // Setup can fail or be cancelled after events have arrived.
    try { await drain() } catch (cause) {
      throw new AggregateError([error, cause], 'Subscription setup and inbox writes failed')
    }
    throw error
  })
  stop = cancel
  if (halted) {
    cancel() // The halt may precede the cancellation handle.
    await drain()
  }
  return () => { cancel(); return drain() }
}
```

</details>

### Binary Mode

The generated `LuxoClient.create()` factory uses Binary by default for HTTP and WebSocket.
Pass `{ mode: 'json' }` when debugging against a gateway that accepts JSON. When
constructing a transport directly, you can set Binary and register the schema explicitly:

```ts
import { LUXO_SCHEMA } from './luxo/schema.js'

transport.setMode('binary')
transport.setSchema(LUXO_SCHEMA)

// Request the same fields in Binary mode
const user = await transport.call('getUser', { id: 1n, $select: 'id, name' })
```

Schema registration validates API, parameter and selection-field IDs, including nested
type directories. Invalid or duplicate IDs throw `RangeError` before replacing the
previous registration. HTTP, WebSocket and WeChat transports keep an owned metadata
snapshot: later edits to the caller's schema do not change request encoding. Call
`setSchema` explicitly to apply an updated schema. Validation and copying happen at
registration, not on every request or stream message; the wire format is unchanged.

### Exact Integers in JSON and Binary

Schema `Int` and `Duration` use `bigint`, including input/output arrays, nullable
values and pagination fields. Their range is `-9223372036854775808n` through
`9223372036854775807n`. Do not convert identifiers through `Number`: precision
may already be lost before the SDK receives the value.

Generated clients register `LUXO_SCHEMA` automatically. In JSON mode, HTTP,
WebSocket calls/subscriptions and WeChat reject non-bigint or out-of-range
schema integers before sending. Integer paths are compiled at `setSchema`,
shared by structured type, and checked without rebuilding schema metadata or
adding another serialization pass. Binary encoding retains its existing checks;
it does not run the JSON validator. Structured JSON parameter nesting is bounded
at 128 levels. Missing/defaulted fields remain absent; null remains distinct.

Raw JSON transport calls without a schema cannot infer which values are Luxo
integers. Register the schema for typed validation. `Float` remains `number`, and
opaque `JSON` fields are not restricted to int64: their larger integer tokens
are preserved by the lossless JSON codec. Fractional/exponent tokens and negative
zero retain their original text as `LuxoJSONNumber` values (`rawJSON`),
including `1e400`, `1e-400` and high-precision decimals. This also applies to
Binary-embedded JSON and error `data`. Neither decoding nor
`normalizeLuxoJSON` silently converts them to `number`; exact integers keep the
existing safe-number/bigint fast path. Both values of the legacy
`preserveNumberSyntax` argument now preserve number syntax.

```typescript
import { jsonNumber, isJSONNumber, encodeLuxoJSON, floatFromJSON } from '@luxojs/client'

const amount = jsonNumber('0.12345678901234567890123456789')
if (isJSONNumber(amount)) console.log(amount.rawJSON)
encodeLuxoJSON({ amount }) // unquoted original numeric token
const approximate = floatFromJSON(amount) // explicit IEEE-754 rounding
```

`jsonNumber` validates a single numeric token; object/string/boolean fragments
and whitespace are rejected. `int64FromJSON` checks integer syntax and signed
range. `floatFromJSON` permits normal IEEE-754 rounding but rejects overflow and
a nonzero raw value underflowing to zero. Creating a JS `number` yourself cannot
recover precision already lost before the SDK receives it. Business
Int/Duration/Float types are unchanged.

Generated JSON decoders require actual strings for String, DateTime, UUID,
Decimal, enum and Base64 Bytes values, and actual booleans for Boolean values.
These checks also cover array elements and nested selected fields; numbers and
the string `"false"` cannot bypass the declared type. Nullable fields still allow
null, and unselected fields stay absent. DateTime additionally checks RFC3339
syntax, at most nine fractional digits and UTC years 0000–9999; UUID syntax and
enum membership remain separate checks. `stringFromJSON` and `booleanFromJSON` expose
the same checks to handwritten decoders without coercing values.

Generated enums preserve known members as string literals and represent unknown
response members as `UnknownEnumValue<'EnumName'>`. Narrow with
`value instanceof UnknownEnumValue`, then read `value.rawValue` for an explicit
fallback; `enumName` and `kind: 'unknown'` identify the immutable value. Generated
JSON/Binary readers apply this to nested fields, lists, pagination and streams.
Schema-directed request encoders unwrap enum values without changing their wire
string; a different enum's unknown value is rejected. `StateValues` still lists
only the members declared in that client's schema. Regenerate the client with the
matching plugin; the server continues to validate against its own declared members.

DateTime remains a string: do not pass it through JS `Date` when exact subsecond
precision matters. Binary carries signed floor seconds plus unsigned nanoseconds;
JSON retains fractional digits without millisecond rounding. `dateTimeFromJSON`
also exposes the strict date check. Regenerate clients with the matching core and
runtime; the old whole-second layout is incompatible. Database precision and
performance are not implied by this protocol contract.

Direct JavaScript `-0` inputs also preserve their sign: `encodeLuxoJSON(-0)`
emits `-0`, not `0`. This applies to nested fields, arrays and Binary-embedded
JSON. Positive zero remains `0`; raw-number tokens retain their own spelling.

通用 JSON 的小数、指数和负零保留原文，整数沿用无损 number/bigint 路径；
Binary 内嵌 JSON 和错误 data 也遵守此规则。用 `jsonNumber` 构造数字，
`isJSONNumber` 判断后读取 `rawJSON`；`encodeLuxoJSON` 仍输出数字而非字符串。
只有显式转成 Float 才发生浮点舍入；溢出及非零值下溢成零会报错。
已在调用方转成不精确 number 的值无法恢复，普通 Int/Duration/Float 类型不变。
直接传入 JavaScript `-0` 也保留符号；嵌套字段、数组及 Binary 内嵌 JSON 一致，
正零仍输出 `0`，原始数字 token 不会被改写。

JSON mode requires native `JSON.rawJSON`, `JSON.isRawJSON`, and `JSON.parse`
reviver source context ([ECMAScript specification](https://tc39.es/proposal-json-parse-with-source/)). A newer TypeScript compiler does not add these runtime
features. Unsupported runtimes fail explicitly instead of rounding values;
verify the target browser, server or mini-program engine before deployment.

Binary decoding reads embedded JSON, including error `data`, losslessly on
runtimes without those JSON APIs. JSON mode and encoding values as JSON still
require the native APIs.

String validation also requires native
[`String.prototype.isWellFormed`](https://tc39.es/ecma262/multipage/text-processing.html#sec-string.prototype.iswellformed).
JSON strings, object keys and generic JSON/error data reject isolated UTF-16
surrogates, including escaped values hidden by duplicate keys. Binary String
writes reject the same malformed host strings before UTF-8 encoding can replace
them. Valid surrogate pairs, U+FFFD, literal backslash sequences and opaque Bytes
keep their original meaning. No polyfill or replacement-character fallback is used.

Typed `Bytes` parameters remain `Uint8Array` in application code. JSON transport
projects only schema-declared Bytes paths to Base64 using native
[`Uint8Array.toBase64`](https://tc39.es/ecma262/2026/multipage/indexed-collections.html#sec-uint8array.prototype.tobase64).
The runtime must provide this API when sending Bytes in JSON mode; no implicit
object serialization or fallback is used. Projection does not mutate caller-owned
objects or traverse opaque JSON fields. Binary encoding is unchanged.

业务代码仍用 `Uint8Array` 表示 `Bytes`。JSON 请求只对 Schema 声明的 Bytes 路径
使用原生 `Uint8Array.toBase64` 转为 Base64；缺少该能力时明确报错，不隐式序列化成对象。
转换不修改调用方数据，也不遍历不透明 JSON 字段；Binary 编码不变。

WebSocket call IDs are unsigned transport metadata, separate from signed schema
integers. JSON `$id` and Binary sequences cover `0…18446744073709551615`.
Internally the SDK keeps safe IDs as `number` and switches to `bigint` only beyond
`Number.MAX_SAFE_INTEGER`; callers do not manage this representation. Adjacent
large IDs remain distinct, including out-of-order success/error responses.
Exhaustion throws `RequestIDExhausted` without wrapping or replacing pending
calls. Call parameters cannot override `$id` or `$api`.

Missing, negative, negative-zero, boolean, quoted, fractional, exponent or
overflowing IDs in a valid JSON envelope cannot consume a pending call.
Malformed Binary frame tags or ID varints instead retire the connection with
`ParseError`; an ID cannot be trusted after a damaged Binary header. JSON subscription acknowledgements require `ok: true`
unless they contain an error; successful Binary acknowledgements must have no
trailing payload. These checks do not change business `Int`/`Duration` encoding.

WebSocket 调用编号是独立的无符号协议元数据，JSON/Binary 采用相同 UInt64 范围。
SDK 内部仅在超过安全整数范围后改用 bigint，调用方不需要切换表示；大编号的成功、
错误及乱序响应保持精确匹配。耗尽时明确失败，不复用等待中的编号；非法 ID 不消费
待响应请求，调用参数不能覆盖 `$id/$api`。订阅成功必须有合法确认，不改变业务整数编码。

`src/uint64.bench.ts` retains pre-fix baselines for metadata parsing, counter
allocation and the shared signed/unsigned word writer. Run
`pnpm exec vitest bench src/uint64.bench.ts --run --disableConsoleIntercept`.

Subscriptions now allocate independent UInt64 IDs using the same exact counter.
JSON sends `$id` with the API-name `$sub`; ACK/data/cancellation use the numeric
ID, not the API name. Binary stream frames use `0x10`–`0x16` with a UInt64 prefix.
Multiple subscriptions to one API have distinct identities; repeated old cancel
handles and late frames cannot remove a newer subscription. IDs never wrap.
Transport and generated subscription methods accept an optional `StreamObserver`
after `onData`, with `onComplete()` and `onError(LuxoError)` callbacks. JSON `$end`
and Binary `0x15`/`0x16` terminate only the matching subscription, after its accepted
data, without closing the multiplexed connection. State is removed before invoking
callbacks, at most once; error data retains exact JSON number tokens. Explicit
cancellation is silent, and establishment failures still reject the subscribe Promise.
Disconnect retires all subscriptions before notifying observers. A pending
call or subscription setup rejects without a duplicate observer notification.
`subscribeResumable` opens a fresh subscription only after an acknowledged
stream reports a restart. Old sockets,
frames and cancellation handles cannot affect a new subscription. Explicit
cancel/close is silent for established subscriptions; explicit close immediately
rejects pending work even if the browser's close event arrives later.

An unparseable JSON message (including an invalid root or malformed Unicode)
closes its connection and fails all pending calls/setup and established streams
with `ParseError`. IDs are never guessed from a damaged document. Reconnection
does not replay subscriptions. Invalid Binary frame tags, missing/truncated IDs
or UInt64 overflow use the same connection-wide `ParseError` cleanup. A successful
Binary subscription ACK with trailing bytes and a valid ID fails only that
subscription with `ParseError`; valid late or retired IDs are still ignored.
A valid envelope with a bad business payload still fails only that subscription
with `DecodeError`.

All disconnect observers are notified even if one throws or closes the transport.
A single callback failure is rethrown unchanged; multiple failures are preserved
in an `AggregateError`. They are application failures, not protocol errors.
Reconnect timers are cancelled on explicit close or a new connection attempt;
failed socket construction does not permanently cache a rejected connection.
A request that sees a closing socket waits for the close code, even if the
browser has already marked the socket closed. Aborting one waiter leaves other
calls and active subscriptions alone.
Reconnect remains bounded by ten attempts and never promises gap-free delivery.

The low-level transport now receives decoding and delivery separately:
`subscribe<T>(api, params, decode, onData, observer?)`. Regenerate clients and
adapt handwritten transports; generated public subscription methods are unchanged.
Only `decode(payload)` is inside the decoding error boundary. A failure retires
that subscription before notifying `onError` once with `DecodeError`, and attempts
remote cancellation without closing the shared connection. Cancellation-send
failure cannot undo local retirement. Late frames and repeated cancel handles
are ignored; other subscriptions and ordinary calls continue.
`onData` and observer exceptions remain application exceptions, not protocol
errors. No reflection, re-encoding, or per-message wrapper object is introduced;
subscription setup captures the decoder and handler once. Allocation and full
request performance acceptance remain separate.

This requires a matching server. Go and all four SDKs implement terminal frames;
all four SDKs now terminate subscriptions on disconnect. TS implements typed
decoder failure isolation; the corresponding Dart/Kotlin/Swift migration and
separate performance gates remain pending, so the cross-SDK stream contract is not frozen. Application
callback exceptions are not swallowed by the JSON frame parser.

Scoped speedups do not waive JSON-validation or final request-level performance
gates; full live Go/SDK acceptance remains required before protocol freeze.

### 401 Auto-Refresh

For an HTTP 401 with a valid Luxo error envelope whose `code` is also 401, the
SDK calls your callback and retries at most once. Malformed bodies, failed body
reads and mismatched status/code values never refresh or resend a request.
Returning `null` preserves the original error; a thrown refresh error propagates
unchanged. The retry retains the request's original JSON/Binary mode even if the
callback changes the mode for future calls.

A refresh callback can call its refresh endpoint through the same Fetch or
Node HTTP/2 client with `{ refreshOnUnauthorized: false }` in the call options.
For example, a generated endpoint with parameters can be called as
`client.refresh({ refreshToken }, { refreshOnUnauthorized: false })`. The call
uses its usual credentials and deadline, and a validated 401 is returned to
the callback without joining the pending refresh. Other HTTP calls continue
to share the refresh and can retry once.

```ts
const transport = new FetchTransport(endpoint, {
  onTokenExpired: async () => {
    const res = await fetch('/auth/refresh')
    return res.json().then(r => r.token) // null = give up
  },
})
```

HTTP、WebSocket 与微信共用严格错误字段解码：`error`、`message` 必须为字符串，
`code` 必须为安全整数，`traceId`/`cause` 只能缺省、为 null 或字符串；非法值报告
`ParseError`，不补默认值。`data` 中的全宽整数保持精确。错误码的当前安全整数边界
不是业务 `Int` 的限制，跨 SDK 错误码范围仍需在协议冻结前统一。

Fetch 仅在 HTTP 状态和合法错误体的 code 均为 401 时刷新，最多重试一次；读响应体
失败或解析失败不触发刷新，重试保留原传输模式。Binary 错误还拒绝重复字段、非法
UTF-8、截断和尾随数据。行式、列式字符串和 Binary 内的 JSON 字节同样严格解码，
保留合法的开头 U+FEFF，不用替代字符掩盖非法编码；原始 Bytes 不做文本校验。
Fetch JSON 也从原始字节严格解码，不受 Content-Type 中 charset 影响；保留原有
文档开头 BOM 接受行为，但不删除字符串值里的 U+FEFF。非法成功/错误响应均报告
ParseError，不触发刷新。已有真实本机 HTTP 分块回归；微信宿主文本及浏览器/最低
版本的完整验收仍须单独进行，不由 Node 测试推出。

HTTP, WebSocket and WeChat share strict error-field decoding. Required `error`
and `message` fields must be strings and `code` a safe integer; optional
`traceId`/`cause` accept only absent, null or string values. Invalid fields yield
`ParseError`, not substituted defaults. Full-width integers inside `data` remain
exact. The current error-code limit does not constrain schema `Int`; the common
cross-SDK error-code domain remains a protocol-freeze requirement. Binary errors
also reject duplicates, invalid UTF-8, truncation and trailing data. Row/column
strings and JSON bytes inside Binary also use strict UTF-8 decoding, preserve a
leading U+FEFF, and never mask invalid encoding with replacement characters.
Opaque Bytes remain bytes. Fetch JSON also strictly decodes raw UTF-8 bytes,
regardless of a declared charset. It retains the existing document-leading BOM
acceptance without deleting U+FEFF inside string values. Malformed success/error
bodies yield ParseError without token refresh. Actual loopback HTTP tests cover
chunked text; WeChat host text and browser/minimum-version acceptance still
require separate validation beyond Node tests.

### Field Selection — End to End

The client selects fields for the response. For ordinary reads, Luxo also reads
columns needed for backend logic, primary keys and relationship loading.
The response contains the requested fields.

```ts
// Raw transport calls need an explicit $select, even with the Vite plugin.
const user = await transport.call('getUser', {
  id: 1n,
  $select: 'name, email, posts { title }',
})
```

Public APIs returning structured values require a non-empty `$select`.
The Vite plugin injects a selection for calls it can trace to the generated
client, including stream callback payloads. For dynamic field access on those
calls, it emits a safe projection.

On the generated client, explicit selections return `Foo<true>` and use
`Selected<T>` (`T | undefined`) for selectable fields, so `undefined` means
unselected while `null` remains an explicitly selected nullable value. Input
DTOs stay strict; shared input/output types generate separate `Foo` and
`FooInput` interfaces.

### Codec Utilities

Binary readers enforce the same metadata limits as Go: 1,000,000 array elements,
10,000,000 columnar rows and 64 MiB advertised arena bytes. Counts are validated
before allocating result arrays, and byte lengths cannot exceed the remaining
payload. These are metadata limits, not narrower ranges for business Int/Duration
values: both JSON and Binary preserve signed 64-bit values as `bigint`.

Low-level readers retain the first error in `decoder.error`; their fallback
values are not successful results. Generated model/list decoders check this
error. `decodeScalarArray` additionally rejects malformed and trailing cell bytes,
so an invalid nested array cannot silently become an empty array. Unsupported
scalar array types fail explicitly.

Low-level binary encoding for custom protocols or advanced use:

```ts
import { Encoder, Decoder } from '@luxojs/client'

const enc = new Encoder()
enc.writeSvarint(42n)
enc.writeString('hello')
enc.writeSvarint(-100n)
enc.writeFixed64(3.14)

const dec = new Decoder(enc.bytes())
dec.readInt()      // 42n
dec.readString()   // 'hello'
dec.readInt()      // -100n
dec.readFloat()    // 3.14
if (dec.error !== null) throw new Error(dec.error)
```

## Ecosystem

| Package | Description |
|---------|-------------|
| **[`@luxojs/client`](https://www.npmjs.com/package/@luxojs/client/v/1.0.0-beta.3)** | Core transport + binary codec |
| [`@luxojs/react`](https://www.npmjs.com/package/@luxojs/react/v/1.0.0-beta.3) | React hooks — `useLuxoQuery` / `useLuxoMutation` |
| [`@luxojs/vite-plugin`](https://www.npmjs.com/package/@luxojs/vite-plugin/v/1.0.0-beta.3) | Compile-time `$select` injection + typed client codegen |
| [`luxo_client`](https://pub.dev/packages/luxo_client) | Dart/Flutter SDK |

## vs. Others

| | Axios / fetch | Apollo Client | tRPC | **@luxojs/client** |
|---|---|---|---|---|
| **Binary protocol** | ❌ | ❌ | ❌ | ✅ JSON + Binary |
| **Field selection** | ❌ | ✅ (GraphQL) | ❌ | ✅ Compile-time |
| **WebSocket** | ❌ | ✅ | ✅ | ✅ Auto-reconnect |
| **Auto 401 refresh** | ❌ manual | ❌ manual | ❌ | ✅ Built-in |
| **Bundle size** | ~2KB | ~40KB | ~10KB | ~15KB |
| **Schema → SDK** | ❌ | Codegen needed | ✅ | ✅ Zero-config |

## Build and verification

`pnpm build` emits CommonJS and ESM bundles with tsdown and declarations with
TypeScript 7. The root declaration is `dist/index.d.ts`. The bundler is only
needed during development.

By default, Node.js loads the same CommonJS implementation for `import` and
`require()` at both `@luxojs/client` and `@luxojs/client/node`. With a single
installed copy, errors from either loader pass `instanceof LuxoError`. Browser
imports and Node bundlers that set the `module` condition keep the ESM entry
for tree shaking. Separate copies of the SDK can still have distinct classes.

Node.js 默认让 `import` 和 `require()` 共享同一份安装中的 SDK 类，跨入口捕获
错误时可以用 `instanceof LuxoError`。浏览器和启用 `module` 条件的 Node 打包器
仍能使用 ESM 并移除未用代码。安装或打包了多份 SDK 时，各副本的类仍可能不同。

Run `pnpm typecheck` for strict production-source checks and `pnpm test` for the
unit suite. The React and Vite plugin consumer suites also verify built client
packages in CJS/ESM applications. Run `pnpm exec vitest bench --run` separately
from builds and other tests. The HTTP benchmark checks a successful response
before measuring; framework changes require comparable baselines, not comparisons
between different Vitest versions.

`src/codec-metadata.bench.ts` exports `measureMetadata(before, after)` and
`measureText(before, after)` for two
separately TS-compiled codec snapshots. It compares warmed, alternating batches
without Vite runtime wrappers. Keep snapshots under the repository `.tmp/`, use
the same compiler/runtime for both, and run measurements without concurrent
builds/tests. Results include decoder construction and array/cell reads, but do
not establish allocation, browser, network or release-SHA performance gates.

`src/json-params.bench.ts` also requires native CommonJS modules, supplied by
`LUXO_BENCH_MODULES`; compile into a dedicated directory under the core checkout's
`.tmp/` with TS 7 (`--module Node16 --moduleResolution Node16`,
`--verbatimModuleSyntax false --emitDeclarationOnly false --declaration false`).
The Bytes-free comparison isolates `validate` versus `prepare` on the same integer
plan, not the entire change from a release revision. Never benchmark the old
incorrect object encoding of Bytes as an equivalent successful request.

## Links

- [Luxo Framework](https://github.com/light-speak/luxo) · [中文文档](https://github.com/light-speak/luxo/blob/main/README_CN.md)
- [Why "Luxo"?](https://github.com/light-speak/luxo#why-luxo) — The origin story
- [Full comparison table](https://github.com/light-speak/luxo#why-not) — vs GraphQL, gRPC, REST

## License

Apache-2.0 · Copyright 2026 [light-speak](https://github.com/light-speak)
