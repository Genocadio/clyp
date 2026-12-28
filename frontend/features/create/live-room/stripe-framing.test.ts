import assert from 'node:assert/strict'
import { decodeStripeFrame, encodeStripeFrame, recordReceivedRange } from './datachannel-transfer'

// 1) Round-trip encode/decode including offsets > 4 GiB (64-bit safe integers).
{
  const payload = new Uint8Array([1, 2, 3, 4, 5, 6, 7, 8, 9, 10])
  const largeOffset = 5 * 1024 * 1024 * 1024 + 12345 // > 4 GiB
  const frame = encodeStripeFrame(largeOffset, payload)
  const decoded = decodeStripeFrame(frame.buffer as ArrayBuffer)
  assert.ok(decoded !== null)
  assert.equal(decoded.offset, largeOffset)
  assert.deepEqual(new Uint8Array(decoded.payload), payload)
}

// 2) Rejects malformed / wrong-magic frames.
{
  assert.equal(decodeStripeFrame(new ArrayBuffer(8)), null)
  const bad = new Uint8Array(16)
  assert.equal(decodeStripeFrame(bad.buffer), null)
}

// 3) Out-of-order range recording advances contiguousOffset only when gaps close.
{
  const state = { contiguousOffset: 0, pendingRanges: new Map<number, number>() }
  // Arrive chunks 2, 3, 1, 0 out of order (100 bytes each).
  assert.equal(recordReceivedRange(state, 200, 100), 100)
  assert.equal(state.contiguousOffset, 0)
  assert.equal(recordReceivedRange(state, 300, 100), 100)
  assert.equal(state.contiguousOffset, 0)
  assert.equal(recordReceivedRange(state, 100, 100), 100)
  assert.equal(state.contiguousOffset, 0)
  // Duplicate chunk does not double-count.
  assert.equal(recordReceivedRange(state, 200, 100), 0)
  // Filling chunk 0 collapses all adjacent ranges up to 400.
  assert.equal(recordReceivedRange(state, 0, 100), 100)
  assert.equal(state.contiguousOffset, 400)
  assert.equal(state.pendingRanges.size, 0)
}

// 4) Resumed transfer starting at non-zero offset.
{
  const state = { contiguousOffset: 1000, pendingRanges: new Map<number, number>() }
  assert.equal(recordReceivedRange(state, 500, 500), 0) // already below watermark
  assert.equal(recordReceivedRange(state, 1500, 500), 500)
  assert.equal(state.contiguousOffset, 1000)
  assert.equal(recordReceivedRange(state, 1000, 500), 500)
  assert.equal(state.contiguousOffset, 2000)
  assert.equal(state.pendingRanges.size, 0)
}

console.log('stripe-framing tests passed')
