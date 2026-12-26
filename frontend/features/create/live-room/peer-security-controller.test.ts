import assert from 'node:assert/strict'
import { generateRoomKeyPair } from '@/lib/room-e2ee'
import { PeerSecurityController } from './peer-security-controller'
import type { PeerSecurity, RoomSignal } from './types'

const SAMPLE_SDP = [
  'v=0',
  'o=- 1 2 IN IP4 127.0.0.1',
  's=-',
  't=0 0',
  'm=application 9 UDP/DTLS/SCTP webrtc-datachannel',
  'a=fingerprint:sha-256 6B:8B:F0:65:5F:78:E2:51:3B:AC:6F:F3:3F:46:1B:35:DC:B8:5F:64:1A:24:C2:43:F0:A1:58:D0:A1:2C:19:08',
  'a=setup:actpass',
  '',
].join('\r\n')

async function flush() {
  await new Promise((r) => setTimeout(r, 20))
}

async function main() {
  const roomID = 'rom_commit_test'
  const aliceSec: Record<string, PeerSecurity | null> = {}
  const bobSec: Record<string, PeerSecurity | null> = {}
  const aliceSent: Array<Omit<RoomSignal, 'from'>> = []
  const bobSent: Array<Omit<RoomSignal, 'from'>> = []

  let bob!: PeerSecurityController
  const alice = new PeerSecurityController({
    roomID,
    allowPlain: false,
    isActive: () => true,
    sendSignal: (sig) => {
      aliceSent.push(sig)
    },
    onPeerSecurity: (id, s) => {
      aliceSec[id] = s
    },
    onEncryptionError: () => undefined,
    keyWaitMs: 500,
  })
  bob = new PeerSecurityController({
    roomID,
    allowPlain: false,
    isActive: () => true,
    sendSignal: (sig) => {
      bobSent.push(sig)
    },
    onPeerSecurity: (id, s) => {
      bobSec[id] = s
    },
    onEncryptionError: () => undefined,
    keyWaitMs: 500,
  })

  // Step 1: Alice initiates -> sends ONLY key_commit (never reveals key before Bob commits).
  await alice.initiateWithPeer('bob')
  assert.equal(aliceSent.length, 1)
  assert.equal(aliceSent[0].type, 'key_commit')

  // Step 2: Deliver Alice's commit to Bob -> Bob sends key_commit AND reveals key.
  await bob.handlePeerCommit('alice', aliceSent[0].key!)
  assert.equal(bobSent.length, 2)
  assert.equal(bobSent[0].type, 'key_commit')
  assert.equal(bobSent[1].type, 'key')

  // Step 3: Deliver Bob's commit to Alice -> Alice reveals key.
  await alice.handlePeerCommit('bob', bobSent[0].key!)
  assert.equal(aliceSent.length, 2)
  assert.equal(aliceSent[1].type, 'key')

  // Step 4: Deliver revealed keys -> both derive matching sessions and SAS emoji.
  alice.handlePeerKey('bob', bobSent[1].key!)
  bob.handlePeerKey('alice', aliceSent[1].key!)
  const [sessA, sessB] = await Promise.all([alice.getPeerSession('bob'), bob.getPeerSession('alice')])
  assert.ok(sessA && sessB, 'both sides derived session')
  assert.deepEqual(sessA.sas, sessB.sas, 'SAS emoji match')
  await flush()
  assert.equal(aliceSec.bob?.encrypted, true)
  assert.equal(aliceSec.bob?.keyChanged, false)

  // DTLS fingerprint HMAC binding: authentic passes, tampered fails.
  const beforeLen = aliceSent.length
  assert.equal(await alice.sendDescription('offer', 'bob', SAMPLE_SDP), true)
  const offerSig = aliceSent[beforeLen]
  assert.equal(offerSig.type, 'offer')
  assert.ok(offerSig.auth)
  assert.equal(await bob.descriptionTrusted('alice', offerSig.sdp!, offerSig.auth), true)
  assert.equal(
    await bob.descriptionTrusted('alice', SAMPLE_SDP.replace('6B:8B', 'AA:BB'), offerSig.auth),
    false,
    'tampered DTLS fingerprint rejected',
  )

  // Malicious server swapping a key that does NOT match the commitment is rejected!
  const malloryKey = await generateRoomKeyPair()
  const victimSec: Record<string, PeerSecurity | null> = {}
  const victim = new PeerSecurityController({
    roomID,
    allowPlain: false,
    isActive: () => true,
    sendSignal: () => undefined,
    onPeerSecurity: (id, s) => {
      victimSec[id] = s
    },
    onEncryptionError: () => undefined,
    keyWaitMs: 100,
  })
  await victim.handlePeerCommit('peer', bobSent[0].key!) // committed to Bob's key
  victim.handlePeerKey('peer', malloryKey.publicKey) // server swapped in Mallory's key!
  assert.equal(await victim.getPeerSession('peer'), null, 'swapped key fails commitment check')
  await flush()
  assert.equal(victimSec.peer?.encrypted, false)
  assert.equal(victimSec.peer?.reason, 'failed')

  // Key change after pinning: waits for explicit user confirmation before files/SDPs flow.
  const bobReloaded = new PeerSecurityController({
    roomID,
    allowPlain: false,
    isActive: () => true,
    sendSignal: (sig) => {
      if (sig.type === 'key_commit' && sig.key) void alice.handlePeerCommit('bob', sig.key)
      if (sig.type === 'key' && sig.key) alice.handlePeerKey('bob', sig.key)
    },
    onPeerSecurity: () => undefined,
    onEncryptionError: () => undefined,
    keyWaitMs: 500,
  })
  alice.resetConnectionState('bob')
  await bobReloaded.initiateWithPeer('alice')
  // Deliver Alice's re-commit back to bobReloaded so bobReloaded reveals its new key.
  const aliceReCommit = aliceSent.findLast((s) => s.type === 'key_commit')!
  await bobReloaded.handlePeerCommit('alice', aliceReCommit.key!)
  await flush()
  assert.equal(aliceSec.bob?.keyChanged, true, 'key change flagged for user confirmation')

  let confirmedResolved = false
  const waitConfirm = alice.getConfirmedSession('bob').then((s) => {
    confirmedResolved = Boolean(s)
  })
  await flush()
  assert.equal(confirmedResolved, false, 'transfers wait while key change is unconfirmed')
  assert.equal(alice.confirmPeerKey('bob'), true)
  await waitConfirm
  assert.equal(confirmedResolved, true, 'transfers resume after confirmation')

  console.log('peer-security-controller tests passed')
}

void main().catch((error) => {
  console.error(error)
  process.exit(1)
})
