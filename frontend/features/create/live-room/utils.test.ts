import assert from 'node:assert/strict'
import { digest, digestFile, makeFileKey, makeOpfsKey, sdpFingerprint } from './utils'

const EMPTY = 'e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855'
const ABC = 'ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad'

async function main() {
  assert.equal(await digestFile(new Blob([])), EMPTY)
  assert.equal(await digestFile(new Blob(['abc'])), ABC)
  assert.equal(await digest(new Blob(['abc'])), ABC)

  // Without crypto.subtle (plain-HTTP pages) the bundled hash is used, not an empty string.
  const subtle = Object.getOwnPropertyDescriptor(globalThis.crypto, 'subtle')
  Object.defineProperty(globalThis.crypto, 'subtle', { value: undefined, configurable: true })
  try {
    assert.equal(await digest(new Blob(['abc'])), ABC)
  } finally {
    if (subtle) Object.defineProperty(globalThis.crypto, 'subtle', subtle)
    else delete (globalThis.crypto as { subtle?: unknown }).subtle
  }
  assert.equal(await digest(new Blob(['abc'])), ABC)

  assert.equal(makeFileKey('a.txt', 3, ''), 'a.txt:3')
  assert.equal(makeFileKey('a.txt', 3, 'ff'), 'a.txt:3:ff')
  assert.equal(makeOpfsKey('room', 'a', 1, 'x'), makeOpfsKey('room', 'a', 1, 'x'))
  assert.notEqual(makeOpfsKey('room', 'a', 1, 'x'), makeOpfsKey('room', 'b', 1, 'x'))
  assert.equal(sdpFingerprint('v=0\r\na=fingerprint:sha-256 AB:CD\r\na=x'), 'a=fingerprint:sha-256 AB:CD')
  assert.equal(sdpFingerprint('v=0'), '')

  console.log('live-room utils tests passed')
}

void main().catch((error) => {
  console.error(error)
  process.exit(1)
})
