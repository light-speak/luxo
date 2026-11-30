import assert from 'node:assert/strict'
import { spawn } from 'node:child_process'
import { once } from 'node:events'
import { readFile } from 'node:fs/promises'
import { dirname, join, resolve } from 'node:path'
import { createInterface } from 'node:readline'
import { setTimeout as delay } from 'node:timers/promises'
import { fileURLToPath, pathToFileURL } from 'node:url'

const here = dirname(fileURLToPath(import.meta.url))
const plan = JSON.parse(await readFile(resolve(process.argv[2]), 'utf8'))
const gateway = spawn(join(here, 'gateway'), { stdio: ['pipe', 'pipe', 'inherit'] })
const ended = once(gateway, 'exit')
const lines = createInterface({ input: gateway.stdout })
const results = []
let keeper

function observed(task) {
  return task.then(
    value => ({ value: value instanceof Uint8Array ? value[0] : value }),
    error => ({ error: error.error ?? error.name }),
  )
}

async function withDeadline(task, milliseconds, ifLate) {
  const controller = new AbortController()
  const timeout = delay(milliseconds, ifLate, { signal: controller.signal }).catch(() => {})
  try { return await Promise.race([task, timeout]) }
  finally { controller.abort() }
}

async function gate(info, action, key) {
  const url = new URL(action, info.base)
  url.searchParams.set('case', key)
  const response = await fetch(url, { signal: AbortSignal.timeout(2000) })
  assert.equal(response.status, 200)
  return Number(await response.text())
}

async function waitForFirst(info, key) {
  const end = performance.now() + 2000
  while (performance.now() < end) {
    const count = await gate(info, '/state', key)
    if (count > 0) {
      assert.equal(count, 1)
      return
    }
    await delay(10)
  }
  assert.fail('Go gateway never observed the first upgrade')
}

async function exercise(WsTransport, info, role, mode, phase, scenario) {
  const key = [role, mode, phase, scenario].join('-')
  const url = new URL('/luvia', info.base)
  url.protocol = 'ws:'
  url.searchParams.set('case', key)
  url.searchParams.set('region', 'local')
  if (phase === 'connecting') url.searchParams.set('hold', '1')

  // Clear covers a credential supplied in the configured endpoint. Rotation
  // and same-token cover the ordinary explicit SDK option.
  const options = { mode, timeout: 2500 }
  if (scenario === 'clear') url.searchParams.append('token', info.a)
  else options.token = info.a

  const transport = new WsTransport(url.href, options)
  transport.setSchema({ identity: { id: 71 } })
  let first, next, nextBeforeRelease

  try {
    const initial = observed(transport.call('identity'))
    await waitForFirst(info, key)
    if (phase === 'active') {
      first = await initial
      assert.deepEqual(first, { value: 17 }, key)
    }

    transport.setToken(scenario === 'rotate' ? info.b : scenario === 'clear' ? null : info.a)
    const following = observed(transport.call('identity'))
    if (phase === 'connecting' && scenario !== 'same') {
      nextBeforeRelease = await withDeadline(following, 600, null) !== null
    }
    if (phase === 'connecting') {
      await gate(info, '/release', key)
      first = await initial
    }
    next = await following
    const upgrades = await gate(info, '/state', key)
    const expected = scenario === 'same' ? 17 : scenario === 'clear' ? 2 : 34
    if (role === 'main' || scenario === 'same') {
      assert.deepEqual(next, { value: 17 }, key)
      assert.deepEqual(first, { value: 17 }, key)
      assert.equal(upgrades, 1, key)
      if (nextBeforeRelease !== undefined) assert.equal(nextBeforeRelease, false, key)
    } else {
      assert.equal(upgrades, 2, key)
      assert.deepEqual(next, { value: expected }, key)
      if (phase === 'connecting') {
        assert.ok(['CancelledError', 'NetworkError'].includes(first.error), key)
        assert.equal(nextBeforeRelease, true, key)
      }
    }
    results.push({ role, mode, phase, scenario, first, next, upgrades, nextBeforeRelease,
      outcome: role === 'main' && scenario !== 'same' ? 'expected-red' : 'green' })
  } finally {
    await gate(info, '/release', key)
    transport.close()
  }
}

try {
  keeper = setTimeout(() => {}, 15000)
  const started = await withDeadline(once(lines, 'line'), 2500, null)
  assert.ok(started, 'Go fixture failed to announce readiness')
  const info = JSON.parse(started[0])
  assert.equal(new URL(info.base).hostname, '127.0.0.1')
  for (const [role, item] of Object.entries(plan.roles)) {
    const { WsTransport } = await import(pathToFileURL(join(item.directory, 'index.mjs')).href)
    for (const mode of ['json', 'binary']) {
      for (const phase of ['active', 'connecting']) {
        for (const scenario of ['rotate', 'clear', 'same']) {
          await exercise(WsTransport, info, role, mode, phase, scenario)
        }
      }
    }
  }
} finally {
  clearTimeout(keeper)
  lines.close()
  gateway.stdin.end()
  const status = await withDeadline(ended, 4000, null)
  if (status === null) {
    gateway.kill('SIGKILL')
    await ended
    assert.fail('Go gateway required forced shutdown')
  }
  assert.deepEqual(status, [0, null])
  assert.throws(() => process.kill(gateway.pid, 0), { code: 'ESRCH' })
}
console.log(JSON.stringify({ gatewayReapedAndAbsent: true, results }, null, 2))
