/**
 * End-to-end encryption for live-room transfers that go through the server's
 * HTTP relay, so the server only ever sees ciphertext.
 *
 * - Each device makes an ephemeral ECDH P-256 key pair per room connection and
 *   sends the public key to each peer over room signaling.
 * - Both derive one shared secret; the same public keys give the emoji (SAS)
 *   that people compare, so a server that swapped keys shows different emoji.
 * - Each relayed file gets its own AES-256-GCM key (HKDF over the secret, the
 *   transfer ID and the sender's key). The file is cut into fixed 64 KiB frames;
 *   frame i is sealed with nonce i and its index and the file size as AAD, so
 *   frames cannot be reordered, dropped or moved between files, and a resume
 *   at frame k maps exactly onto ciphertext offset k * (64 KiB + 16).
 * - Relay metadata (name, type, SHA-256) travels sealed the same way.
 * - Offers and answers carry an HMAC of the sender's DTLS fingerprint, so the
 *   direct WebRTC path is bound to the same keys as the relay.
 */
import { deriveSas, type SasSymbol } from './sas'

export const E2EE_FRAME_BYTES = 64 * 1024
export const E2EE_TAG_BYTES = 16
const CIPHER_FRAME_BYTES = E2EE_FRAME_BYTES + E2EE_TAG_BYTES
const encoder = new TextEncoder()

export class E2eeError extends Error {
  constructor(message: string) {
    super(message)
    this.name = 'E2eeError'
  }
}

export function canUseE2ee(): boolean {
  const subtle = globalThis.crypto?.subtle
  return typeof subtle?.generateKey === 'function' && typeof subtle?.deriveBits === 'function'
}

// ---------- encoding ----------

export function toBase64Url(bytes: Uint8Array): string {
  let binary = ''
  for (let i = 0; i < bytes.length; i++) binary += String.fromCharCode(bytes[i])
  return btoa(binary).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '')
}

export function fromBase64Url(text: string): Uint8Array {
  if (!/^[A-Za-z0-9_-]*$/.test(text)) throw new E2eeError('invalid base64url')
  const binary = atob(text.replace(/-/g, '+').replace(/_/g, '/') + '==='.slice((text.length + 3) % 4))
  const out = new Uint8Array(binary.length)
  for (let i = 0; i < binary.length; i++) out[i] = binary.charCodeAt(i)
  return out
}

// ---------- keys ----------

export interface RoomKeyPair {
  privateKey: CryptoKey
  /** Uncompressed P-256 point, base64url (87 characters). */
  publicKey: string
}

export async function generateRoomKeyPair(): Promise<RoomKeyPair> {
  const pair = await crypto.subtle.generateKey({ name: 'ECDH', namedCurve: 'P-256' }, false, ['deriveBits'])
  const raw = new Uint8Array(await crypto.subtle.exportKey('raw', pair.publicKey))
  return { privateKey: pair.privateKey, publicKey: toBase64Url(raw) }
}

/**
 * SHA-256 commitment to an ECDH public key, sent before revealing the key so a
 * malicious signaling server cannot grind keys after seeing the other peer's
 * public key to force matching SAS emoji.
 */
export async function commitPublicKey(publicKey: string, roomID: string): Promise<string> {
  const digest = await crypto.subtle.digest('SHA-256', encoder.encode(`clyp-key-commit-v1|${roomID}|${publicKey}`))
  return toBase64Url(new Uint8Array(digest))
}

export function isValidKeyCommitment(text: string): boolean {
  if (text.length !== 43) return false
  try {
    return fromBase64Url(text).length === 32
  } catch {
    return false
  }
}

export async function verifyKeyCommitment(publicKey: string, roomID: string, commitment: string): Promise<boolean> {
  if (!isValidKeyCommitment(commitment)) return false
  const expected = await commitPublicKey(publicKey, roomID)
  if (expected.length !== commitment.length) return false
  let diff = 0
  for (let i = 0; i < expected.length; i++) diff |= expected.charCodeAt(i) ^ commitment.charCodeAt(i)
  return diff === 0
}

/** What two devices share after exchanging public keys. */
export interface PeerSession {
  peerPublicKey: string
  sas: SasSymbol[]
  /** Base key for per-transfer keys. */
  base: CryptoKey
  /** HMAC key for binding DTLS fingerprints. */
  mac: CryptoKey
  ownPublicKey: string
}

export function isValidPublicKey(text: string): boolean {
  if (text.length !== 87) return false
  try {
    const raw = fromBase64Url(text)
    return raw.length === 65 && raw[0] === 4
  } catch {
    return false
  }
}

export async function derivePeerSession(own: RoomKeyPair, peerPublicKey: string, roomID: string): Promise<PeerSession> {
  if (!isValidPublicKey(peerPublicKey)) throw new E2eeError('invalid peer key')
  if (peerPublicKey === own.publicKey) throw new E2eeError('peer reused our key')
  const peerRaw = fromBase64Url(peerPublicKey)
  // importKey validates that the point is on the curve.
  const peerKey = await crypto.subtle.importKey('raw', peerRaw, { name: 'ECDH', namedCurve: 'P-256' }, false, [])
  const shared = new Uint8Array(await crypto.subtle.deriveBits({ name: 'ECDH', public: peerKey }, own.privateKey, 256))
  const ownRaw = fromBase64Url(own.publicKey)
  const [first, second] = [own.publicKey, peerPublicKey].sort()
  const ikm = await crypto.subtle.importKey('raw', shared, 'HKDF', false, ['deriveBits', 'deriveKey'])
  const salt = encoder.encode(`clyp-room-e2ee-v1|${roomID}|${first}|${second}`)
  const base = await crypto.subtle.importKey(
    'raw',
    await crypto.subtle.deriveBits({ name: 'HKDF', hash: 'SHA-256', salt, info: encoder.encode('relay') }, ikm, 256),
    'HKDF',
    false,
    ['deriveKey', 'deriveBits'],
  )
  const mac = await crypto.subtle.deriveKey(
    { name: 'HKDF', hash: 'SHA-256', salt, info: encoder.encode('dtls-binding') },
    ikm,
    { name: 'HMAC', hash: 'SHA-256', length: 256 },
    false,
    ['sign', 'verify'],
  )
  const sas = await deriveSas(ownRaw, peerRaw, `clyp-room|${roomID}`)
  return { peerPublicKey, sas, base, mac, ownPublicKey: own.publicKey }
}

/** AES-GCM key for one relayed file. The sender's public key makes A→B and B→A keys differ. */
export async function transferKey(session: PeerSession, transferID: string, sending: boolean): Promise<CryptoKey> {
  const sender = sending ? session.ownPublicKey : session.peerPublicKey
  return crypto.subtle.deriveKey(
    { name: 'HKDF', hash: 'SHA-256', salt: new Uint8Array(32), info: encoder.encode(`file|${transferID}|${sender}`) },
    session.base,
    { name: 'AES-GCM', length: 256 },
    false,
    ['encrypt', 'decrypt'],
  )
}

// ---------- DTLS fingerprint binding ----------

export async function signFingerprint(session: PeerSession, fingerprintHex: string): Promise<string> {
  const tag = await crypto.subtle.sign('HMAC', session.mac, encoder.encode(`dtls|${session.ownPublicKey}|${fingerprintHex}`))
  return toBase64Url(new Uint8Array(tag))
}

export async function verifyFingerprint(session: PeerSession, fingerprintHex: string, auth: string): Promise<boolean> {
  let tag: Uint8Array
  try {
    tag = fromBase64Url(auth)
  } catch {
    return false
  }
  if (tag.length !== 32) return false
  return crypto.subtle.verify('HMAC', session.mac, tag, encoder.encode(`dtls|${session.peerPublicKey}|${fingerprintHex}`))
}

// ---------- framing ----------

export function frameCount(plainSize: number): number {
  return Math.ceil(plainSize / E2EE_FRAME_BYTES)
}

/** Ciphertext size of a whole file. */
export function cipherSize(plainSize: number): number {
  return plainSize + frameCount(plainSize) * E2EE_TAG_BYTES
}

/** Rounds a plaintext offset down to a frame boundary; a resume can only start there. */
export function alignPlainOffset(offset: number): number {
  return Math.floor(offset / E2EE_FRAME_BYTES) * E2EE_FRAME_BYTES
}

/** Ciphertext offset of a frame-aligned plaintext offset (or of the end of the file). */
export function cipherOffset(plainOffset: number, plainSize: number): number {
  if (plainOffset >= plainSize) return cipherSize(plainSize)
  return (alignPlainOffset(plainOffset) / E2EE_FRAME_BYTES) * CIPHER_FRAME_BYTES
}

function frameNonce(index: number): Uint8Array {
  const nonce = new Uint8Array(12)
  new DataView(nonce.buffer).setBigUint64(4, BigInt(index))
  return nonce
}

function frameAad(index: number, plainSize: number): Uint8Array {
  const aad = new Uint8Array(16)
  const view = new DataView(aad.buffer)
  view.setBigUint64(0, BigInt(index))
  view.setBigUint64(8, BigInt(plainSize))
  return aad
}

export async function sealFrame(key: CryptoKey, index: number, plainSize: number, plain: Uint8Array): Promise<Uint8Array> {
  return new Uint8Array(
    await crypto.subtle.encrypt({ name: 'AES-GCM', iv: frameNonce(index), additionalData: frameAad(index, plainSize) }, key, plain),
  )
}

export async function openFrame(key: CryptoKey, index: number, plainSize: number, sealed: Uint8Array): Promise<Uint8Array> {
  try {
    return new Uint8Array(
      await crypto.subtle.decrypt({ name: 'AES-GCM', iv: frameNonce(index), additionalData: frameAad(index, plainSize) }, key, sealed),
    )
  } catch {
    throw new E2eeError('Relayed data failed its integrity check.')
  }
}

/** Seals frames of `file` from frame `startFrame` on, one at a time. */
export async function* sealFile(file: Blob, key: CryptoKey, startFrame: number): AsyncGenerator<Uint8Array> {
  const total = frameCount(file.size)
  const SLAB_FRAMES = 32 // read 2 MiB at a time
  for (let slabStart = startFrame; slabStart < total; slabStart += SLAB_FRAMES) {
    const from = slabStart * E2EE_FRAME_BYTES
    const slab = new Uint8Array(await file.slice(from, Math.min(from + SLAB_FRAMES * E2EE_FRAME_BYTES, file.size)).arrayBuffer())
    for (let at = 0, index = slabStart; at < slab.length; at += E2EE_FRAME_BYTES, index++) {
      yield await sealFrame(key, index, file.size, slab.subarray(at, Math.min(at + E2EE_FRAME_BYTES, slab.length)))
    }
  }
}

/**
 * Turns relayed ciphertext (in arbitrary network chunks) back into plaintext
 * frames, starting at frame `startFrame`.
 */
export class FrameOpener {
  private buffer = new Uint8Array(0)
  private index: number
  private readonly total: number

  constructor(private readonly key: CryptoKey, private readonly plainSize: number, startFrame: number) {
    this.index = startFrame
    this.total = frameCount(plainSize)
  }

  private frameLength(index: number): number {
    const plain = index === this.total - 1 ? this.plainSize - index * E2EE_FRAME_BYTES : E2EE_FRAME_BYTES
    return plain + E2EE_TAG_BYTES
  }

  /** Returns the plaintext of every frame completed by `chunk`. */
  async push(chunk: Uint8Array): Promise<Uint8Array[]> {
    const merged = new Uint8Array(this.buffer.length + chunk.length)
    merged.set(this.buffer)
    merged.set(chunk, this.buffer.length)
    const out: Uint8Array[] = []
    let at = 0
    while (this.index < this.total && merged.length - at >= this.frameLength(this.index)) {
      const length = this.frameLength(this.index)
      out.push(await openFrame(this.key, this.index, this.plainSize, merged.subarray(at, at + length)))
      at += length
      this.index++
    }
    if (this.index >= this.total && merged.length > at) throw new E2eeError('Relayed data has extra bytes.')
    this.buffer = merged.slice(at)
    return out
  }

  /** True once every frame arrived and nothing is left over. */
  get complete(): boolean {
    return this.index >= this.total && this.buffer.length === 0
  }
}

// ---------- sealed metadata ----------

export interface RelayFileMeta {
  name: string
  content_type: string
  sha256: string
}

export async function sealMeta(session: PeerSession, transferID: string, meta: RelayFileMeta): Promise<string> {
  const key = await transferKey(session, `${transferID}|meta`, true)
  const plain = encoder.encode(JSON.stringify(meta))
  return toBase64Url(await sealFrame(key, 0, plain.length, plain))
}

export async function openMeta(session: PeerSession, transferID: string, sealed: string): Promise<RelayFileMeta> {
  const key = await transferKey(session, `${transferID}|meta`, false)
  const bytes = fromBase64Url(sealed)
  if (bytes.length <= E2EE_TAG_BYTES) throw new E2eeError('invalid sealed metadata')
  const plain = await openFrame(key, 0, bytes.length - E2EE_TAG_BYTES, bytes)
  const value = JSON.parse(new TextDecoder().decode(plain)) as Partial<RelayFileMeta>
  if (typeof value.name !== 'string' || typeof value.content_type !== 'string' || typeof value.sha256 !== 'string') {
    throw new E2eeError('invalid sealed metadata')
  }
  return { name: value.name, content_type: value.content_type, sha256: value.sha256 }
}
