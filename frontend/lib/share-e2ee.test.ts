import assert from 'node:assert/strict'
import {
  buildShareLink,
  createShareDecryptor,
  createShareEncryptor,
  extractShareKeyFromHash,
  generateShareKey,
  isEncryptedShareBytes,
  isEncryptedShareText,
  isValidShareKey,
  openShareBlob,
  openShareText,
  sealShareFile,
  sealShareText,
  SHARE_E2EE_FRAME_BYTES,
} from './share-e2ee'

async function sha256HexWebCrypto(data: Uint8Array): Promise<string> {
  const digest = new Uint8Array(await crypto.subtle.digest('SHA-256', data as BufferSource))
  return Array.from(digest, (b) => b.toString(16).padStart(2, '0')).join('')
}

async function main() {
  const key = generateShareKey()
  const wrongKey = generateShareKey()
  assert.ok(isValidShareKey(key))
  assert.ok(!isValidShareKey('short'))
  assert.ok(!isValidShareKey(`${key}!`))

  // URL fragment round-trip.
  const link = buildShareLink('https://clyp.app', 'shr_abc123456789', key)
  assert.equal(link, `https://clyp.app/s/shr_abc123456789#k=${key}`)
  assert.equal(extractShareKeyFromHash(new URL(link).hash), key)
  assert.equal(extractShareKeyFromHash('#code=1234566'), undefined)
  assert.equal(buildShareLink('https://clyp.app', 'shr_abc123456789'), 'https://clyp.app/s/shr_abc123456789')

  // Multi-frame file encryption (2.3 frames) hides both content and filename.
  const plain = new Uint8Array(SHARE_E2EE_FRAME_BYTES * 2 + 19_000)
  for (let i = 0; i < plain.length; i++) plain[i] = (i * 53 + 9) & 0xff
  const file = new File([plain], 'secret-budget.pdf', { type: 'application/pdf' })
  const fixedSalt = new Uint8Array(16)
  for (let i = 0; i < 16; i++) fixedSalt[i] = i + 1

  const encryptor = await createShareEncryptor(file, key, fixedSalt)
  const sealed = await sealShareFile(file, key, fixedSalt)
  const sealedBytes = new Uint8Array(await sealed.arrayBuffer())
  assert.equal(encryptor.size, sealedBytes.length)
  assert.ok(isEncryptedShareBytes(sealedBytes))
  assert.ok(!new TextDecoder().decode(sealedBytes).includes('secret-budget'), 'filename is sealed')

  // Random-access chunked slicing (unaligned mid-header and mid-frame boundaries) matches full ciphertext byte-for-byte.
  const cuts = [0, 5, 29, 97, SHARE_E2EE_FRAME_BYTES + 13, SHARE_E2EE_FRAME_BYTES * 2 - 7, encryptor.size]
  const reassembled = new Uint8Array(encryptor.size)
  for (let i = 0; i < cuts.length - 1; i++) {
    const piece = new Uint8Array(await (await encryptor.sliceChunk(cuts[i], cuts[i + 1])).arrayBuffer())
    reassembled.set(piece, cuts[i])
  }
  assert.deepEqual(reassembled, sealedBytes)

  // Streaming SHA-256 matches full ciphertext digest.
  assert.equal(await encryptor.sha256Hex(), await sha256HexWebCrypto(sealedBytes))

  // Streaming decryption with small unaligned network chunks.
  const decryptor = createShareDecryptor(key, sealedBytes.length)
  const decryptedChunks: Uint8Array[] = []
  const stepSizes = [3, 17, 137, 4096, 50_000, 19_999]
  let pos = 0
  let stepIdx = 0
  while (pos < sealedBytes.length) {
    const step = stepSizes[stepIdx % stepSizes.length]
    stepIdx++
    const next = Math.min(sealedBytes.length, pos + step)
    await decryptor.push(sealedBytes.subarray(pos, next), (chunk) => {
      decryptedChunks.push(chunk)
    })
    pos = next
  }
  const streamedMeta = await decryptor.finish()
  assert.equal(streamedMeta.name, 'secret-budget.pdf')
  assert.equal(streamedMeta.contentType, 'application/pdf')
  assert.equal(streamedMeta.size, plain.length)
  const joined = new Uint8Array(plain.length)
  let writeAt = 0
  for (const chunk of decryptedChunks) {
    joined.set(chunk, writeAt)
    writeAt += chunk.length
  }
  assert.deepEqual(joined, plain)

  // openShareBlob helper round-trip.
  const opened = await openShareBlob(sealed, key)
  assert.equal(opened.name, 'secret-budget.pdf')
  assert.equal(opened.contentType, 'application/pdf')
  assert.equal(opened.size, plain.length)
  assert.deepEqual(new Uint8Array(await opened.blob.arrayBuffer()), plain)

  // Missing key, wrong key, tampered ciphertext, and truncated stream all fail cleanly.
  await assert.rejects(openShareBlob(sealed, undefined), /full share link/)
  await assert.rejects(openShareBlob(sealed, wrongKey), /Could not decrypt/)
  const tampered = sealedBytes.slice()
  tampered[tampered.length - 5] ^= 1
  await assert.rejects(openShareBlob(new Blob([tampered]), key), /integrity/)

  const truncatedDecryptor = createShareDecryptor(key, sealedBytes.length)
  await truncatedDecryptor.push(sealedBytes.subarray(0, sealedBytes.length - 20), () => undefined)
  await assert.rejects(truncatedDecryptor.finish(), /truncated/)

  // Empty file round-trip.
  const emptySealed = await sealShareFile(new File([], 'empty.txt', { type: 'text/plain' }), key)
  const emptyOpened = await openShareBlob(emptySealed, key)
  assert.equal(emptyOpened.name, 'empty.txt')
  assert.equal(emptyOpened.size, 0)
  assert.equal(emptyOpened.blob.size, 0)

  // Cross-language golden vector (shared with backend/internal/sharee2ee/sharee2ee_test.go).
  // Master key = 32 bytes [0x00..0x1f] base64url = "AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8"
  // Salt = 16 bytes [0x10..0x1f], file = "hello.txt" ("text/plain"), content = "hello clyp e2ee!"
  const goldenKey = 'AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8'
  const goldenSalt = new Uint8Array(16)
  for (let i = 0; i < 16; i++) goldenSalt[i] = 0x10 + i
  const goldenFile = new File([new TextEncoder().encode('hello clyp e2ee!')], 'hello.txt', { type: 'text/plain' })
  // Bun 1.3+ normalizes File({ type: 'text/plain' }) to 'text/plain;charset=utf-8'; pin exact MIME type for the Go/browser golden vector.
  Object.defineProperty(goldenFile, 'type', { value: 'text/plain', configurable: true })
  const goldenSealed = new Uint8Array(await (await sealShareFile(goldenFile, goldenKey, goldenSalt)).arrayBuffer())
  const goldenSha = await sha256HexWebCrypto(goldenSealed)
  assert.equal(goldenSealed.length, 115)
  assert.equal(goldenSha, 'd82a1be3b89d5b2133c3250161685932ad7ca6a5a518b0f352f631e3ccd085a2')
  const goldenOpened = await openShareBlob(new Blob([goldenSealed]), goldenKey)
  assert.equal(goldenOpened.name, 'hello.txt')
  assert.equal(await goldenOpened.blob.text(), 'hello clyp e2ee!')

  // Encrypted text note round-trip.
  const sealedNote = await sealShareText(key, { name: 'Wi-Fi Password', text: 'hunter2-correct-horse' })
  assert.ok(isEncryptedShareText(sealedNote))
  assert.ok(!sealedNote.includes('hunter2'))
  assert.ok(!sealedNote.includes('Wi-Fi'))
  assert.deepEqual(await openShareText(sealedNote, key), { name: 'Wi-Fi Password', text: 'hunter2-correct-horse' })
  await assert.rejects(openShareText(sealedNote, undefined), /full share link/)
  await assert.rejects(openShareText(sealedNote, wrongKey), /Could not decrypt/)

  console.log('share-e2ee tests passed (golden sha256:', goldenSha, ')')
}

void main().catch((error) => {
  console.error(error)
  process.exit(1)
})
