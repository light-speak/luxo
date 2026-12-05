export function verifyPayload(actual, expected) {
  if (!(actual instanceof Uint8Array) || actual.length !== expected.length) {
    throw new Error('response type or length mismatch')
  }
  for (let i = 0; i < actual.length; i++) {
    if (actual[i] !== expected[i]) throw new Error(`response mismatch at ${i}`)
  }
}
