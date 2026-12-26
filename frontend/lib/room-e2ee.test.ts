import assert from 'node:assert/strict'
import {
  alignPlainOffset,
  cipherOffset,
  cipherSize,
  commitPublicKey,
  derivePeerSession,
  E2EE_FRAME_BYTES,
  E2EE_TAG_BYTES,
  FrameOpener,
  generateRoomKeyPair,
  isValidKeyCommitment,
  isValidPublicKey,
  openMeta,
  sealFile,
  sealMeta,
  signFingerprint,
  transferKey,
  verifyFingerprint,
  verifyKeyCommitment,
} from './room-e2ee'

async function collect(gen: AsyncGenerator<Uint8Array>): Promise<Uint8Array> {
  const parts: Uint8Array[] = []
  for await (const part of gen) parts.push(part)
  const out = new Uint8Array(parts.reduce((n, p) => n + p.length, 0))
  let at = 0
  for (const part of parts) {
    out.set(part, at)
    at += part.length
  }
  return out
}

async function openAll(opener: FrameOpener, cipher: Uint8Array, step: number): Promise<Uint8Array> {
  const parts: Uint8Array[] = []
  for (let at = 0; at < cipher.length; at += step) parts.push(...(await opener.push(cipher.subarray(at, at + step))))
  const out = new Uint8Array(parts.reduce((n, p) => n + p.length, 0))
  let at = 0
  for (const part of parts) {
    out.set(part, at)
    at += part.length
  }
  return out
}

async function main() {
  const room = 'room-1'
  const alice = await generateRoomKeyPair()
  const bob = await generateRoomKeyPair()
  const mallory = await generateRoomKeyPair()
  assert.ok(isValidPublicKey(alice.publicKey))
  assert.ok(!isValidPublicKey(alice.publicKey.slice(1)))

  const a = await derivePeerSession(alice, bob.publicKey, room)
  const b = await derivePeerSession(bob, alice.publicKey, room)
  assert.deepEqual(a.sas, b.sas, 'both sides see the same emoji')
  // A server that swaps keys (alice<->mallory<->bob) makes each side's emoji differ.
  const aliceWithMallory = await derivePeerSession(alice, mallory.publicKey, room)
  const bobWithMallory = await derivePeerSession(bob, mallory.publicKey, room)
  assert.notDeepEqual(aliceWithMallory.sas, bobWithMallory.sas, 'MITM shows different emoji')
  await assert.rejects(derivePeerSession(alice, alice.publicKey, room))
  // A point that is not on the curve is refused.
  const bad = `B${'A'.repeat(86)}`
  await assert.rejects(derivePeerSession(alice, bad, room))

  // DTLS fingerprint binding.
  const fp = '6b8bf0655f78e2513bac6ff33f461b35dcb85f641a24c243f0a158d0a12c1908'
  const auth = await signFingerprint(a, fp)
  assert.ok(await verifyFingerprint(b, fp, auth), 'peer accepts the real fingerprint')
  assert.ok(!(await verifyFingerprint(b, fp.replace('6b', '6c'), auth)), 'a swapped fingerprint is refused')
  assert.ok(!(await verifyFingerprint(bobWithMallory, fp, auth)), 'a MITM key cannot verify')
  assert.ok(!(await verifyFingerprint(a, fp, auth)), 'a reflected tag is refused')
  assert.ok(!(await verifyFingerprint(b, fp, 'not!base64')))

  // Framing sizes.
  assert.equal(cipherSize(0), 0)
  assert.equal(cipherSize(1), 1 + E2EE_TAG_BYTES)
  assert.equal(cipherSize(E2EE_FRAME_BYTES), E2EE_FRAME_BYTES + E2EE_TAG_BYTES)
  assert.equal(cipherSize(E2EE_FRAME_BYTES + 1), E2EE_FRAME_BYTES + 1 + 2 * E2EE_TAG_BYTES)
  assert.equal(alignPlainOffset(E2EE_FRAME_BYTES * 3 + 5), E2EE_FRAME_BYTES * 3)

  // Round trip, arbitrary network chunking, and a resume from frame 2.
  const size = E2EE_FRAME_BYTES * 3 + 12345
  const plain = new Uint8Array(size)
  for (let i = 0; i < size; i++) plain[i] = (i * 31 + 7) & 0xff
  const file = new Blob([plain])
  const sendKey = await transferKey(a, 't1', true)
  const recvKey = await transferKey(b, 't1', false)
  const cipher = await collect(sealFile(file, sendKey, 0))
  assert.equal(cipher.length, cipherSize(size))
  for (const step of [1000, 70000, cipher.length]) {
    const opener = new FrameOpener(recvKey, size, 0)
    assert.deepEqual(await openAll(opener, cipher, step), plain)
    assert.ok(opener.complete)
  }
  const resumeAt = alignPlainOffset(E2EE_FRAME_BYTES * 2 + 99)
  const tail = await collect(sealFile(file, sendKey, resumeAt / E2EE_FRAME_BYTES))
  assert.deepEqual(tail, cipher.subarray(cipherOffset(resumeAt, size)), 'resume ciphertext matches the full stream')
  const resumed = new FrameOpener(recvKey, size, resumeAt / E2EE_FRAME_BYTES)
  assert.deepEqual(await openAll(resumed, tail, 5000), plain.subarray(resumeAt))
  assert.equal(cipherOffset(size, size), cipherSize(size))

  // Tampering, reordering, truncation, wrong direction.
  const tampered = cipher.slice()
  tampered[10] ^= 1
  await assert.rejects(new FrameOpener(recvKey, size, 0).push(tampered), /integrity/)
  const swapped = cipher.slice()
  swapped.set(cipher.subarray(E2EE_FRAME_BYTES + E2EE_TAG_BYTES, 2 * (E2EE_FRAME_BYTES + E2EE_TAG_BYTES)), 0)
  await assert.rejects(new FrameOpener(recvKey, size, 0).push(swapped), /integrity/)
  const truncated = new FrameOpener(recvKey, size, 0)
  await truncated.push(cipher.subarray(0, cipher.length - 1))
  assert.ok(!truncated.complete, 'a truncated stream is incomplete')
  await assert.rejects(new FrameOpener(recvKey, size + 1, 0).push(cipher), /integrity/, 'size is authenticated')
  const reverseKey = await transferKey(b, 't1', true) // bob sending with the same id
  await assert.rejects(new FrameOpener(reverseKey, size, 0).push(cipher), /integrity/, 'directions use different keys')
  await assert.rejects(new FrameOpener(recvKey, size, 0).push(new Uint8Array([...cipher, 1])), /extra bytes/)

  // Empty file.
  const empty = await collect(sealFile(new Blob([]), sendKey, 0))
  assert.equal(empty.length, 0)
  assert.ok(new FrameOpener(recvKey, 0, 0).complete)

  // Sealed metadata.
  const sealed = await sealMeta(a, 't1', { name: 'secret.pdf', content_type: 'application/pdf', sha256: fp })
  assert.ok(!sealed.includes('secret'))
  assert.deepEqual(await openMeta(b, 't1', sealed), { name: 'secret.pdf', content_type: 'application/pdf', sha256: fp })
  await assert.rejects(openMeta(b, 't2', sealed), 'metadata is bound to its transfer')

  // Key commitment binds the peer to its public key before reveal.
  const aliceCommit = await commitPublicKey(alice.publicKey, room)
  assert.ok(isValidKeyCommitment(aliceCommit))
  assert.ok(await verifyKeyCommitment(alice.publicKey, room, aliceCommit))
  assert.ok(!(await verifyKeyCommitment(bob.publicKey, room, aliceCommit)), 'different key fails commitment')
  assert.ok(!(await verifyKeyCommitment(alice.publicKey, 'room-2', aliceCommit)), 'different room fails commitment')
  assert.ok(!(await verifyKeyCommitment(alice.publicKey, room, 'not-a-valid-commit')))

  console.log(`room-e2ee tests passed (SAS ${a.sas.map((s) => s.emoji).join(' ')})`)
}

void main().catch((error) => {
  console.error(error)
  process.exit(1)
})
