import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { pathToFileURL } from 'node:url'

const [entry, role, planFile] = process.argv.slice(2)
const { WsTransport } = await import(pathToFileURL(entry).href)
const plan = JSON.parse(readFileSync(planFile, 'utf8'))
const { base, a, b } = JSON.parse(readFileSync(0, 'utf8'))
assert.equal(new URL(base).hostname, '127.0.0.1')
assert.ok(role === 'A' || role === 'H')
let pair = 0, successfulCalls = 0
const progress = () => ({ transports: pair, successfulCalls })

function makeSocket(mode, scenario) {
  const url = new URL('/luvia', base)
  url.protocol = 'ws:'
  url.search = `?case=ts-${++pair}&region=local`
  const options = { mode, timeout: 3000 }
  if (scenario === 'start-query' || scenario === 'clear-query') {
    url.search += `&t%6Fken=${encodeURIComponent(a)}`
  } else if (scenario !== 'start-anonymous') {
    options.token = a
  }
  const socket = new WsTransport(url.href, options)
  socket.setSchema({ identity: { id: 71 } })
  return socket
}

async function checkCall(socket, expected) {
  const value = await socket.call('identity')
  assert.deepEqual(value, value instanceof Uint8Array ? Uint8Array.of(expected) : expected)
  return expected
}

async function trial(mode, scenario, iterations) {
  const before = progress()
  const keep = scenario === 'steady-token' || scenario === 'same-token'
  const changed = scenario === 'rotate' || scenario === 'clear-query'
  const kept = keep ? makeSocket(mode, scenario) : undefined
  let elapsed = 0n, checksum = 0
  try {
    if (kept) {
      await checkCall(kept, 17)
      successfulCalls++
    }
    for (let i = 0; i < iterations; i++) {
      const initial = changed ? makeSocket(mode, scenario) : undefined
      const startExpected = scenario === 'start-anonymous' ? 1 : 17
      let socket = kept ?? initial
      try {
        if (initial) {
          await checkCall(initial, 17)
          successfulCalls++
        }
        const start = process.hrtime.bigint()
        socket ??= makeSocket(mode, scenario)
        if (scenario === 'same-token') socket.setToken(a)
        if (changed) socket.setToken(scenario === 'rotate' ? b : null)
        const expected = changed && role === 'H' ? scenario === 'rotate' ? 34 : 2 : startExpected
        checksum += await checkCall(socket, expected)
        elapsed += process.hrtime.bigint() - start
        successfulCalls++
      } finally {
        if (!kept) socket?.close()
      }
    }
  } finally {
    kept?.close()
  }
  return { mode, scenario, iterations, elapsedNs: Number(elapsed), checksum, before, after: progress() }
}

const results = []
for (const mode of plan.modes) {
  for (const [scenario, iterations] of Object.entries(plan.equivalent)) {
    await trial(mode, scenario, plan.warmup)
    results.push(await trial(mode, scenario, iterations))
  }
}
for (const mode of plan.modes) {
  for (const [scenario, iterations] of Object.entries(plan.changed)) {
    results.push(await trial(mode, scenario, role === 'H' ? iterations : 1))
  }
}
console.log(JSON.stringify({ role, engine: process.version, results }))
