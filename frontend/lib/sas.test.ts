import assert from 'node:assert/strict'
import { deriveSas, hexToBytes, SAS_EMOJI, SAS_LENGTH } from './sas'

async function main() {
  assert.equal(SAS_EMOJI.length, 64)
  assert.equal(new Set(SAS_EMOJI.map(([emoji]) => emoji)).size, 64, 'emoji are distinct')

  const a = hexToBytes('6b8bf0655f78e2513bac6ff33f461b35dcb85f641a24c243f0a158d0a12c1908')
  const b = hexToBytes('0f1e2d3c4b5a69788796a5b4c3d2e1f00112233445566778899aabbccddeeff0')
  const c = hexToBytes('0f1e2d3c4b5a69788796a5b4c3d2e1f00112233445566778899aabbccddeeff1')

  const ab = await deriveSas(a, b, 'offline')
  assert.equal(ab.length, SAS_LENGTH)
  assert.deepEqual(await deriveSas(b, a, 'offline'), ab, 'both sides get the same emoji')
  assert.notDeepEqual(await deriveSas(a, c, 'offline'), ab, 'a swapped key changes the emoji')
  assert.notDeepEqual(await deriveSas(a, b, 'room'), ab, 'context separates uses')
  // Length prefixes keep concatenation ambiguity out.
  assert.notDeepEqual(
    await deriveSas(Uint8Array.of(1, 2), Uint8Array.of(3), 'x'),
    await deriveSas(Uint8Array.of(1), Uint8Array.of(2, 3), 'x'),
  )
  await assert.rejects(deriveSas(new Uint8Array(), b, 'x'))

  // Every symbol index is reachable: indexes are spread over the table.
  const seen = new Set<string>()
  for (let i = 0; i < 64; i++) {
    for (const symbol of await deriveSas(a, Uint8Array.of(i, 7), 'spread')) seen.add(symbol.emoji)
  }
  assert.ok(seen.size > 56, `emoji spread over the table (${seen.size}/64)`)
  assert.throws(() => hexToBytes('zz'))

  console.log(`sas tests passed (${ab.map((s) => s.emoji).join(' ')})`)
}

void main().catch((error) => {
  console.error(error)
  process.exit(1)
})
