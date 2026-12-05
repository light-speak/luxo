import assert from 'node:assert/strict'
import { execFile } from 'node:child_process'
import { readFileSync } from 'node:fs'
import { createRequire } from 'node:module'
import { resolve } from 'node:path'
import { promisify } from 'node:util'
import test from 'node:test'

const generated = process.env.TEST_GRPC_GENERATED
const tls = process.env.TEST_TLS_DIR
if (!generated || !tls) throw new Error('TEST_GRPC_GENERATED and TEST_TLS_DIR required')
const require = createRequire(resolve(generated, 'echo_grpc_pb.js'))
const grpc = require('@grpc/grpc-js')
const { EchoService } = require('./echo_grpc_pb.js')
const execute = promisify(execFile)

test('official client uses verified TLS, finite deadlines and full response checks', async () => {
  const deadlines = []
  let corrupt = false
  const server = new grpc.Server()
  server.addService(EchoService, { call(call, callback) {
    deadlines.push(Number(call.getDeadline()) - Date.now())
    if (corrupt) call.request.setValue(new Uint8Array(32))
    callback(null, call.request)
  } })
  const credentials = grpc.ServerCredentials.createSsl(null, [{
    cert_chain: readFileSync(resolve(tls, 'server.crt')),
    private_key: readFileSync(resolve(tls, 'server.key')),
  }])
  const port = await new Promise((resolve, reject) => {
    server.bindAsync('localhost:0', credentials, (error, port) => error ? reject(error) : resolve(port))
  })
  const args = [resolve(import.meta.dirname, 'echo.mjs'), generated, 'cjs',
    `https://localhost:${port}`, resolve(tls, 'server.crt'), '32', '1', '2', '1']
  try {
    const { stdout } = await execute(process.execPath, args, { timeout: 10000 })
    const result = JSON.parse(stdout)
    assert.equal(result.verified_calls, 2)
    assert.equal(result.failed_calls, 0)
    assert.equal(deadlines.length, 3)
    assert.ok(deadlines.every(value => Number.isFinite(value) && value > 20000 && value <= 30000),
      `30s per-call deadline required: ${deadlines}`)
    corrupt = true
    await assert.rejects(execute(process.execPath, args, { timeout: 10000 }), /response mismatch/)
  } finally { server.forceShutdown() }
})
