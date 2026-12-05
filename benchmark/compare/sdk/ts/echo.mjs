import { measurePhase } from './measurement-phase.mjs'
import { resolve } from 'node:path'
import { pathToFileURL } from 'node:url'
import { verifyPayload } from './payload.mjs'

const [directory, format, endpoint, ...numbers] = process.argv.slice(2)
const [size, concurrency, calls, warmup] = numbers.map(Number)
if (!directory || !['cjs', 'esm'].includes(format) || new URL(endpoint).protocol !== 'https:' ||
    numbers.length !== 4 || ![size, concurrency, calls, warmup].every(Number.isSafeInteger) ||
    size < 1 || size > 1024 * 1024 || concurrency < 1 || concurrency > 16 || calls < 1 || warmup < 1) {
  throw new Error('directory cjs|esm https-endpoint size concurrency calls-per-worker warmup-per-worker required')
}
const backend = process.env.LUXO_BENCH_HTTP_BACKEND ?? 'fetch'
if (!['fetch', 'node-h2'].includes(backend)) throw new Error('unknown HTTP backend')
const { LuxoClient } = await import(pathToFileURL(resolve(directory, format, 'out/client.js')).href)
const client = backend === 'node-h2'
  ? (await import(pathToFileURL(resolve(directory, format, 'out/node-client.js')).href)).createNodeClient(endpoint)
  : LuxoClient.create(endpoint, { mode: 'binary' })
const payload = Uint8Array.from({ length: size }, (_, i) => (i * 31 + 7) & 255)
async function batch(count, measured) {
  const latencies = measured ? new Array(count * concurrency) : []
  const measurement_started_unix_ms = Date.now()
  const start = process.hrtime.bigint()
  await Promise.all(Array.from({ length: concurrency }, async (_, worker) => {
    for (let i = 0; i < count; i++) {
      const begin = process.hrtime.bigint()
      const actual = await client.echo({ data: payload })
      const elapsed = process.hrtime.bigint() - begin
      verifyPayload(actual, payload)
      if (measured) latencies[worker * count + i] = Number(elapsed)
    }
  }))
  const elapsed_ns = Number(process.hrtime.bigint() - start)
  const measurement_finished_unix_ms = Date.now()
  return { elapsed_ns, measurement_started_unix_ms, measurement_finished_unix_ms, latencies_ns: latencies,
    verified_calls: count * concurrency, failed_calls: 0 }
}
try {
  await batch(warmup, false)
  const result = await measurePhase(() => batch(calls, true))
  console.log(JSON.stringify({ implementation: 'luxo', platform: `node-${format}`,
    runtime: process.version, http_backend: backend, workload: 'echo-bytes', payload_bytes: size,
    connection_mode: 'warm', concurrency, warmup_calls: concurrency * warmup,
    ...result,
  }))
} finally { client.close() }
