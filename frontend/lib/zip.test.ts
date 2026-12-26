import assert from 'node:assert/strict'
import { buildZip, crc32, safeEntryName, uniqueEntryNames } from './zip'

const encoder = new TextEncoder()
const decoder = new TextDecoder()

// Known CRC-32 values.
assert.equal(crc32(encoder.encode('')), 0)
assert.equal(crc32(encoder.encode('123456789')), 0xcbf43926)
// CRC continues correctly across slices.
assert.equal(crc32(encoder.encode('6789'), crc32(encoder.encode('12345'))), 0xcbf43926)

assert.equal(safeEntryName('../../etc/passwd'), 'passwd')
assert.equal(safeEntryName('C:\\Users\\me\\photo.jpg'), 'photo.jpg')
assert.equal(safeEntryName('..'), 'file')
assert.equal(safeEntryName('a\u0000b.txt'), 'ab.txt')
assert.deepEqual(uniqueEntryNames(['a.txt', 'A.txt', 'a.txt', 'notes']), ['a.txt', 'A (2).txt', 'a (3).txt', 'notes'])

/** Reads a stored ZIP back through its central directory. */
function readZip(bytes: Uint8Array): Array<{ name: string; data: string; crc: number }> {
  const view = new DataView(bytes.buffer, bytes.byteOffset, bytes.byteLength)
  const endAt = bytes.length - 22
  assert.equal(view.getUint32(endAt, true), 0x06054b50)
  const count = view.getUint16(endAt + 10, true)
  let at = view.getUint32(endAt + 16, true)
  const out = []
  for (let i = 0; i < count; i++) {
    assert.equal(view.getUint32(at, true), 0x02014b50)
    assert.equal(view.getUint16(at + 8, true) & 0x0800, 0x0800, 'UTF-8 flag set')
    const crc = view.getUint32(at + 16, true)
    const size = view.getUint32(at + 20, true)
    const nameLength = view.getUint16(at + 28, true)
    const localAt = view.getUint32(at + 42, true)
    const name = decoder.decode(bytes.subarray(at + 46, at + 46 + nameLength))
    assert.equal(view.getUint32(localAt, true), 0x04034b50)
    const localNameLength = view.getUint16(localAt + 26, true)
    const dataAt = localAt + 30 + localNameLength
    const data = bytes.subarray(dataAt, dataAt + size)
    assert.equal(crc32(data), crc)
    out.push({ name, data: decoder.decode(data), crc })
    at += 46 + nameLength
  }
  return out
}

async function main() {
  const progress: number[] = []
  const zip = await buildZip(
    [
      { name: 'hello.txt', data: new Blob(['hello world']) },
      { name: 'hello.txt', data: new Blob(['second']) },
      { name: 'résumé.md', data: new Blob(['# ünïcode']) },
      { name: 'empty.bin', data: new Blob([]) },
    ],
    (processed) => progress.push(processed),
  )
  assert.equal(zip.type, 'application/zip')
  const entries = readZip(new Uint8Array(await zip.arrayBuffer()))
  assert.deepEqual(
    entries.map((entry) => [entry.name, entry.data]),
    [
      ['hello.txt', 'hello world'],
      ['hello (2).txt', 'second'],
      ['résumé.md', '# ünïcode'],
      ['empty.bin', ''],
    ],
  )
  assert.deepEqual(progress, [11, 17, 17 + encoder.encode('# ünïcode').length, 17 + encoder.encode('# ünïcode').length])

  console.log('zip tests passed')
}

void main().catch((error) => {
  console.error(error)
  process.exit(1)
})
