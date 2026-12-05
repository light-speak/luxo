import { createInterface } from 'node:readline'

async function expect(lines, expected) {
  let timer
  try {
    const line = await Promise.race([
      lines.next(),
      new Promise((_, reject) => {
        timer = setTimeout(() => reject(new Error('benchmark controller timeout')), 30000)
      }),
    ])
    if (line.done || line.value !== expected) throw new Error('invalid benchmark phase response')
  } finally { clearTimeout(timer) }
}

// Control traffic occurs only outside the measured batch; it is not SDK code.
export async function measurePhase(measure) {
  const mode = process.env.LUXO_BENCH_PHASE_CONTROL
  if (mode === undefined) return measure()
  if (mode !== '1') throw new Error('invalid benchmark phase mode')
  const input = createInterface({input: process.stdin, terminal: false})
  const lines = input[Symbol.asyncIterator]()
  try {
    console.log(JSON.stringify({benchmark_phase: 'ready'}))
    await expect(lines, 'go')
    const result = await measure()
    console.log(JSON.stringify({benchmark_phase: 'done'}))
    await expect(lines, 'ack')
    return result
  } finally {
    input.close()
    process.stdin.pause()
  }
}
