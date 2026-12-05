import test from 'node:test'
import assert from 'node:assert/strict'
import { spawn } from 'node:child_process'
import { createInterface } from 'node:readline'
import { once } from 'node:events'
import { measurePhase } from './measurement-phase.mjs'

const source = `import { measurePhase } from ${JSON.stringify(new URL('./measurement-phase.mjs', import.meta.url).href)};
const result = await measurePhase(async () => ({verified_calls: 1}));
console.log(JSON.stringify(result));`

test('disabled control preserves callback result', async () => {
  assert.deepEqual(await measurePhase(async () => ({value: 7})), {value: 7})
})

test('measurement is bracketed by ready/go and done/ack', {timeout: 5000}, async () => {
  const child = spawn(process.execPath, ['--input-type=module', '-e', source], {
    env: {...process.env, LUXO_BENCH_PHASE_CONTROL: '1'}, stdio: ['pipe', 'pipe', 'pipe'],
  })
  const closed = once(child, 'close')
  const lines = createInterface({input: child.stdout})[Symbol.asyncIterator]()
  try {
    assert.deepEqual(JSON.parse((await lines.next()).value), {benchmark_phase: 'ready'})
    child.stdin.write('go\n')
    assert.deepEqual(JSON.parse((await lines.next()).value), {benchmark_phase: 'done'})
    child.stdin.write('ack\n')
    assert.deepEqual(JSON.parse((await lines.next()).value), {verified_calls: 1})
    child.stdin.end()
    assert.equal((await closed)[0], 0)
  } finally { child.kill() }
})

for (const input of ['wrong\n', null]) {
  test(`reject invalid controller response: ${input}`, {timeout: 5000}, async () => {
    const child = spawn(process.execPath, ['--input-type=module', '-e', source], {
      env: {...process.env, LUXO_BENCH_PHASE_CONTROL: '1'}, stdio: ['pipe', 'pipe', 'pipe'],
    })
    const closed = once(child, 'close')
    const lines = createInterface({input: child.stdout})[Symbol.asyncIterator]()
    try {
      await lines.next()
      child.stdin.end(input)
      assert.notEqual((await closed)[0], 0)
    } finally { child.kill() }
  })
}
