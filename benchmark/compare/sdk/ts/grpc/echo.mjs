import { measurePhase } from '../measurement-phase.mjs'
import { readFileSync } from 'node:fs'
import { createRequire } from 'node:module'
import { resolve } from 'node:path'
import { verifyPayload } from '../payload.mjs'

const [directory, format, endpoint, caFile, ...numbers] = process.argv.slice(2)
const [size, concurrency, calls, warmup] = numbers.map(Number)
if (!directory || !['cjs', 'esm'].includes(format) || new URL(endpoint).protocol !== 'https:' ||
    !caFile || numbers.length !== 4 || ![size, concurrency, calls, warmup].every(Number.isSafeInteger) ||
    size < 1 || size > 1024 * 1024 || concurrency < 1 || concurrency > 16 || calls < 1 || warmup < 1) {
  throw new Error('generated-directory cjs|esm https-endpoint ca-file size concurrency calls warmup required')
}
const require = createRequire(resolve(directory, 'echo_grpc_pb.js'))
const { EchoClient } = require('./echo_grpc_pb.js')
const { credentials } = require('@grpc/grpc-js')
const { BytesValue } = require('google-protobuf/google/protobuf/wrappers_pb.js')
const client = new EchoClient(new URL(endpoint).host, credentials.createSsl(readFileSync(caFile)), {
  'grpc.max_send_message_length': 2 * 1024 * 1024,
  'grpc.max_receive_message_length': 2 * 1024 * 1024,
})
const payload = Uint8Array.from({ length: size }, (_, i) => (i * 31 + 7) & 255)
function echo() {
  const request = new BytesValue()
  request.setValue(payload)
  return new Promise((resolve, reject) => {
    client.call(request, { deadline: Date.now() + 30000 }, (error, response) => {
      if (error) reject(error)
      else resolve(response.getValue_asU8())
    })
  })
}
async function batch(count, measured) {
  const latencies = measured ? new Array(count * concurrency) : []
  const measurement_started_unix_ms = Date.now()
  const start = process.hrtime.bigint()
  await Promise.all(Array.from({ length: concurrency }, async (_, worker) => {
    for (let i = 0; i < count; i++) {
      const begin = process.hrtime.bigint()
      const actual = await echo()
      const elapsed = process.hrtime.bigint() - begin
      verifyPayload(actual, payload)
      if (measured) latencies[worker * count + i] = Number(elapsed)
    }
  }))
  const elapsed_ns = Number(process.hrtime.bigint() - start)
  return { elapsed_ns, measurement_started_unix_ms, measurement_finished_unix_ms: Date.now(),
    latencies_ns: latencies, verified_calls: count * concurrency, failed_calls: 0 }
}
try {
  await batch(warmup, false)
  console.log(JSON.stringify({ implementation: 'grpc', platform: `node-${format}`,
    runtime: process.version, workload: 'echo-bytes', payload_bytes: size,
    connection_mode: 'warm', concurrency, warmup_calls: concurrency * warmup,
    ...await measurePhase(() => batch(calls, true)) }))
} finally { client.close() }
