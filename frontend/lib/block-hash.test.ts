import assert from 'node:assert/strict'
import { BLOCK_HASH_BYTES, blockRoot, validBlockRoot } from './block-hash'

async function main() {
  const size = BLOCK_HASH_BYTES * 3 + 12345 // several blocks plus a short tail
  const bytes = new Uint8Array(size)
  for (let i = 0; i < size; i++) bytes[i] = (i * 31 + 7) & 255
  const blob = new Blob([bytes])

  const root = await blockRoot(blob)
  assert.ok(validBlockRoot(root))
  // Same bytes split differently (as a receiver assembles them) give the same root.
  const pieces = new Blob([bytes.subarray(0, 1000), bytes.subarray(1000, 5_000_000), bytes.subarray(5_000_000)])
  assert.equal(await blockRoot(pieces), root)
  assert.equal(await blockRoot(blob, { concurrency: 1 }), root, 'concurrency does not change the result')

  // One flipped byte anywhere, a missing tail or an extra byte all change it.
  for (const at of [0, BLOCK_HASH_BYTES - 1, BLOCK_HASH_BYTES, size - 1]) {
    const changed = bytes.slice()
    changed[at] ^= 1
    assert.notEqual(await blockRoot(new Blob([changed])), root, `flip at ${at}`)
  }
  assert.notEqual(await blockRoot(new Blob([bytes.subarray(0, size - 1)])), root)
  assert.notEqual(await blockRoot(new Blob([bytes, new Uint8Array(1)])), root)

  // Empty and tiny files work.
  assert.ok(validBlockRoot(await blockRoot(new Blob([]))))
  assert.notEqual(await blockRoot(new Blob([])), await blockRoot(new Blob([new Uint8Array(1)])))

  // Abort stops the work.
  const controller = new AbortController()
  controller.abort()
  await assert.rejects(blockRoot(blob, { signal: controller.signal }))

  assert.ok(!validBlockRoot('xyz') && !validBlockRoot(root!.toUpperCase()) && !validBlockRoot(undefined))

  // Speed: native hashing, so a 256 MiB file takes a fraction of a second.
  const big = new Blob([new Uint8Array(256 * 1024 * 1024)])
  const started = performance.now()
  await blockRoot(big)
  const mbps = 256 / ((performance.now() - started) / 1000)
  console.log(`block-hash tests passed (${mbps.toFixed(0)} MB/s)`)
}

void main().catch((error) => {
  console.error(error)
  process.exit(1)
})
