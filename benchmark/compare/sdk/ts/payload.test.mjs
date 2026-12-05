import assert from 'node:assert/strict'
import test from 'node:test'
import { verifyPayload } from './payload.mjs'

test('require every decoded byte, including the final byte', () => {
  const expected = Uint8Array.of(7, 38, 69)
  verifyPayload(Uint8Array.of(7, 38, 69), expected)
  for (const invalid of [null, [7, 38, 69], Uint8Array.of(7, 38), Uint8Array.of(7, 38, 70)]) {
    assert.throws(() => verifyPayload(invalid, expected))
  }
})
