/**
 * Zero-knowledge client-side encryption for Clyp Link Shares.
 *
 * A 256-bit random master key lives only in the URL fragment (`#k=<base64url>`),
 * which browsers never transmit to the server. Each uploaded file or text note
 * is sealed in the browser before upload:
 *
 * Binary file container ("CLYPENC1"):
 *   - 8 bytes: ASCII magic "CLYPENC1"
 *   - 16 bytes: random per-file HKDF salt
 *   - 2 bytes (uint16 BE): ciphertext length of metadata frame 0
 *   - Frame 0: AES-256-GCM sealed JSON `{ n: name, t: contentType, s: plainSize }`
 *              (nonce = 0, AAD = frame 0 || plainSize)
 *   - Frames 1..N: 64 KiB plaintext chunks sealed with AES-256-GCM
 *                  (nonce = frame index, AAD = frame index || plainSize)
 *
 * Text note container:
 *   "CLYPENC1." + base64url(16-byte salt || AES-256-GCM(JSON { name, text }))
 */

import { Sha256 } from './session/sha256'

const MAGIC_TEXT = 'CLYPENC1'
const MAGIC_BYTES = new TextEncoder().encode(MAGIC_TEXT)
const TEXT_PREFIX = `${MAGIC_TEXT}.`
const SALT_BYTES = 16
const HEADER_PREFIX_BYTES = MAGIC_BYTES.length + SALT_BYTES + 2
const TAG_BYTES = 16
export const SHARE_E2EE_FRAME_BYTES = 64 * 1024
const CIPHER_FRAME_BYTES = SHARE_E2EE_FRAME_BYTES + TAG_BYTES

const encoder = new TextEncoder()
const decoder = new TextDecoder()

export class ShareE2eeError extends Error {
  readonly code: 'missing_key' | 'invalid_key' | 'decrypt_failed' | 'unsupported'
  constructor(code: 'missing_key' | 'invalid_key' | 'decrypt_failed' | 'unsupported', message: string) {
    super(message)
    this.name = 'ShareE2eeError'
    this.code = code
  }
}

export interface ShareFileMeta {
  name: string
  contentType: string
  size: number
}

export interface ChunkSource {
  readonly size: number
  sliceChunk(start: number, end: number): Promise<Blob> | Blob
}

export interface ShareEncryptor extends ChunkSource {
  readonly salt: Uint8Array
  readonly plainSize: number
  sha256Hex(): Promise<string>
}

export interface ShareDecryptStream {
  readonly meta: ShareFileMeta | null
  push(chunk: Uint8Array, onPlaintext: (plain: Uint8Array) => Promise<void> | void): Promise<ShareFileMeta | null>
  finish(): Promise<ShareFileMeta>
}

export function canUseShareE2ee(): boolean {
  const subtle = globalThis.crypto?.subtle
  return (
    typeof globalThis.crypto?.getRandomValues === 'function' &&
    typeof subtle?.importKey === 'function' &&
    typeof subtle?.deriveKey === 'function' &&
    typeof subtle?.encrypt === 'function' &&
    typeof subtle?.decrypt === 'function'
  )
}

function toBase64Url(bytes: Uint8Array): string {
  let binary = ''
  for (let i = 0; i < bytes.length; i++) binary += String.fromCharCode(bytes[i])
  return btoa(binary).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '')
}

function fromBase64Url(text: string): Uint8Array {
  if (!/^[A-Za-z0-9_-]*$/.test(text)) throw new ShareE2eeError('invalid_key', 'The decryption key in this link is invalid.')
  const binary = atob(text.replace(/-/g, '+').replace(/_/g, '/') + '==='.slice((text.length + 3) % 4))
  const out = new Uint8Array(binary.length)
  for (let i = 0; i < binary.length; i++) out[i] = binary.charCodeAt(i)
  return out
}

/** Generates a 256-bit random share encryption key encoded as 43 base64url characters. */
export function generateShareKey(): string {
  const raw = new Uint8Array(32)
  crypto.getRandomValues(raw)
  return toBase64Url(raw)
}

export function isValidShareKey(value: string | undefined | null): value is string {
  if (!value || value.length !== 43) return false
  try {
    return fromBase64Url(value).length === 32
  } catch {
    return false
  }
}

/** Builds a share link, attaching `#k=<key>` in the fragment when E2EE is enabled. */
export function buildShareLink(origin: string, shareId: string, shareKey?: string | null): string {
  const base = origin ? new URL(`/s/${encodeURIComponent(shareId)}`, origin).href : `/s/${encodeURIComponent(shareId)}`
  return shareKey && isValidShareKey(shareKey) ? `${base}#k=${shareKey}` : base
}

/** Extracts a valid `#k=<key>` fragment value from a URL hash (e.g. `#k=...` or `#code=...&k=...`). */
export function extractShareKeyFromHash(hash: string): string | undefined {
  const raw = hash.startsWith('#') ? hash.slice(1) : hash
  if (!raw) return undefined
  for (const part of raw.split('&')) {
    const eq = part.indexOf('=')
    if (eq <= 0) continue
    if (part.slice(0, eq) === 'k') {
      const candidate = part.slice(eq + 1).trim()
      return isValidShareKey(candidate) ? candidate : undefined
    }
  }
  return undefined
}

async function deriveItemKey(shareKey: string, salt: Uint8Array, info: string): Promise<CryptoKey> {
  if (!isValidShareKey(shareKey)) {
    throw new ShareE2eeError('invalid_key', 'The decryption key in this link is invalid.')
  }
  const master = fromBase64Url(shareKey)
  const ikm = await crypto.subtle.importKey('raw', master as BufferSource, 'HKDF', false, ['deriveKey'])
  return crypto.subtle.deriveKey(
    { name: 'HKDF', hash: 'SHA-256', salt: salt as BufferSource, info: encoder.encode(info) },
    ikm,
    { name: 'AES-GCM', length: 256 },
    false,
    ['encrypt', 'decrypt'],
  )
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

function bodyCipherSize(plainSize: number): number {
  if (plainSize === 0) return 0
  const frames = Math.ceil(plainSize / SHARE_E2EE_FRAME_BYTES)
  return plainSize + frames * TAG_BYTES
}

function plainSizeFromBodyCipher(bodyLen: number): number {
  const fullFrames = Math.floor(bodyLen / CIPHER_FRAME_BYTES)
  const rem = bodyLen % CIPHER_FRAME_BYTES
  if (rem > 0 && rem <= TAG_BYTES) {
    throw new ShareE2eeError('decrypt_failed', 'Encrypted file body is truncated.')
  }
  return fullFrames * SHARE_E2EE_FRAME_BYTES + (rem > 0 ? rem - TAG_BYTES : 0)
}

export function isEncryptedShareBytes(bytes: Uint8Array): boolean {
  if (bytes.length < MAGIC_BYTES.length) return false
  for (let i = 0; i < MAGIC_BYTES.length; i++) {
    if (bytes[i] !== MAGIC_BYTES[i]) return false
  }
  return true
}

export function isEncryptedShareText(text: string): boolean {
  return text.startsWith(TEXT_PREFIX)
}

/** Returns an obfuscated server-facing filename so the real name never reaches the server. */
export function obfuscatedUploadName(index: number): string {
  const tag = new Uint8Array(4)
  crypto.getRandomValues(tag)
  const hex = Array.from(tag, (b) => b.toString(16).padStart(2, '0')).join('')
  return `sealed-${index + 1}-${hex}.clyp`
}

/**
 * Creates a streaming, random-access `CLYPENC1` encryptor backed by the source
 * `File`. Only the requested byte range is read and encrypted on demand, keeping
 * memory bounded even for multi-GB uploads while staying byte-identical across retries.
 */
export async function createShareEncryptor(
  file: File,
  shareKey: string,
  explicitSalt?: Uint8Array,
): Promise<ShareEncryptor> {
  if (!canUseShareE2ee()) {
    throw new ShareE2eeError('unsupported', 'End-to-end encryption requires HTTPS or localhost.')
  }
  const salt = explicitSalt ? new Uint8Array(explicitSalt) : new Uint8Array(SALT_BYTES)
  if (!explicitSalt) crypto.getRandomValues(salt)
  if (salt.length !== SALT_BYTES) {
    throw new ShareE2eeError('decrypt_failed', 'Invalid encryption salt length.')
  }

  const key = await deriveItemKey(shareKey, salt, 'clyp-share-e2ee-v1|file')
  const metaPlain = encoder.encode(
    JSON.stringify({
      n: file.name || 'file',
      t: file.type || 'application/octet-stream',
      s: file.size,
    }),
  )
  const metaCipher = new Uint8Array(
    await crypto.subtle.encrypt(
      { name: 'AES-GCM', iv: frameNonce(0) as BufferSource, additionalData: frameAad(0, file.size) as BufferSource },
      key,
      metaPlain as BufferSource,
    ),
  )
  if (metaCipher.length > 0xffff) {
    throw new ShareE2eeError('decrypt_failed', 'File metadata is too large to encrypt.')
  }

  const headerBytes = new Uint8Array(HEADER_PREFIX_BYTES + metaCipher.length)
  headerBytes.set(MAGIC_BYTES, 0)
  headerBytes.set(salt, MAGIC_BYTES.length)
  new DataView(headerBytes.buffer).setUint16(MAGIC_BYTES.length + SALT_BYTES, metaCipher.length, false)
  headerBytes.set(metaCipher, HEADER_PREFIX_BYTES)

  const totalSize = headerBytes.length + bodyCipherSize(file.size)
  const totalFrames = Math.ceil(file.size / SHARE_E2EE_FRAME_BYTES)

  async function sliceChunk(rawStart: number, rawEnd: number): Promise<Blob> {
    const start = Math.max(0, Math.min(rawStart, totalSize))
    const end = Math.max(start, Math.min(rawEnd, totalSize))
    if (start >= end) return new Blob([], { type: 'application/octet-stream' })

    const parts: BlobPart[] = []
    if (start < headerBytes.length) {
      parts.push(headerBytes.slice(start, Math.min(end, headerBytes.length)))
    }
    if (end > headerBytes.length && totalFrames > 0) {
      const bodyStart = Math.max(start, headerBytes.length) - headerBytes.length
      const bodyEnd = end - headerBytes.length
      const firstFrame = Math.floor(bodyStart / CIPHER_FRAME_BYTES)
      const lastFrame = Math.min(totalFrames - 1, Math.floor((bodyEnd - 1) / CIPHER_FRAME_BYTES))

      const SLAB_FRAMES = 32 // 2 MiB plaintext slabs keep peak RAM bounded
      for (let slabStart = firstFrame; slabStart <= lastFrame; slabStart += SLAB_FRAMES) {
        const slabEnd = Math.min(lastFrame, slabStart + SLAB_FRAMES - 1)
        const plainFrom = slabStart * SHARE_E2EE_FRAME_BYTES
        const plainTo = Math.min((slabEnd + 1) * SHARE_E2EE_FRAME_BYTES, file.size)
        const slab = new Uint8Array(await file.slice(plainFrom, plainTo).arrayBuffer())

        for (let frame = slabStart; frame <= slabEnd; frame++) {
          const offsetInSlab = (frame - slabStart) * SHARE_E2EE_FRAME_BYTES
          const chunk = slab.subarray(offsetInSlab, Math.min(offsetInSlab + SHARE_E2EE_FRAME_BYTES, slab.length))
          const frameIndex = frame + 1
          const sealed = new Uint8Array(
            await crypto.subtle.encrypt(
              {
                name: 'AES-GCM',
                iv: frameNonce(frameIndex) as BufferSource,
                additionalData: frameAad(frameIndex, file.size) as BufferSource,
              },
              key,
              chunk as BufferSource,
            ),
          )
          const frameCipherStart = frame * CIPHER_FRAME_BYTES
          const sliceFrom = Math.max(0, bodyStart - frameCipherStart)
          const sliceTo = Math.min(sealed.length, bodyEnd - frameCipherStart)
          parts.push(sliceFrom === 0 && sliceTo === sealed.length ? sealed : sealed.slice(sliceFrom, sliceTo))
        }
      }
    }
    return new Blob(parts, { type: 'application/octet-stream' })
  }

  async function sha256Hex(): Promise<string> {
    const hasher = new Sha256()
    const HASH_SLAB = 2 * 1024 * 1024
    for (let offset = 0; offset < totalSize; offset += HASH_SLAB) {
      const chunk = await sliceChunk(offset, Math.min(offset + HASH_SLAB, totalSize))
      hasher.update(new Uint8Array(await chunk.arrayBuffer()))
    }
    return hasher.hex()
  }

  return {
    size: totalSize,
    salt,
    plainSize: file.size,
    sliceChunk,
    sha256Hex,
  }
}

/**
 * Encrypts a File into a self-describing `CLYPENC1` Blob carrying the sealed
 * original filename, MIME type, and 64 KiB AES-256-GCM data frames.
 */
export async function sealShareFile(file: File, shareKey: string, explicitSalt?: Uint8Array): Promise<Blob> {
  const encryptor = await createShareEncryptor(file, shareKey, explicitSalt)
  return encryptor.sliceChunk(0, encryptor.size)
}

/**
 * Creates a streaming `CLYPENC1` decryptor that decrypts incoming network chunks
 * frame-by-frame with O(64 KiB) peak memory instead of buffering the whole file.
 */
export function createShareDecryptor(shareKey: string | undefined, totalCipherSize: number): ShareDecryptStream {
  let pending: Uint8Array = new Uint8Array(0)
  let headerParsed = false
  let bodyStart = 0
  let derivedPlainSize = 0
  let totalFrames = 0
  let key: CryptoKey | null = null
  let meta: ShareFileMeta | null = null
  let nextFrameIndex = 1

  function appendPending(chunk: Uint8Array) {
    if (chunk.byteLength === 0) return
    if (pending.byteLength === 0) {
      pending = chunk
      return
    }
    const merged = new Uint8Array(pending.byteLength + chunk.byteLength)
    merged.set(pending, 0)
    merged.set(chunk, pending.byteLength)
    pending = merged
  }

  function consumePending(count: number) {
    if (count >= pending.byteLength) {
      pending = new Uint8Array(0)
    } else {
      pending = pending.subarray(count)
    }
  }

  return {
    get meta() {
      return meta
    },
    async push(chunk, onPlaintext) {
      appendPending(chunk)

      if (!headerParsed) {
        if (pending.byteLength < HEADER_PREFIX_BYTES) return null
        if (!isEncryptedShareBytes(pending)) {
          throw new ShareE2eeError('decrypt_failed', 'Data is not an encrypted Clyp file.')
        }
        if (!shareKey) {
          throw new ShareE2eeError(
            'missing_key',
            'This file is end-to-end encrypted. Open the full share link (including #k=…) to decrypt it.',
          )
        }
        if (!canUseShareE2ee()) {
          throw new ShareE2eeError('unsupported', 'Decrypting end-to-end encrypted files requires HTTPS or localhost.')
        }
        const salt = pending.slice(MAGIC_BYTES.length, MAGIC_BYTES.length + SALT_BYTES)
        const metaLen = new DataView(pending.buffer, pending.byteOffset, pending.byteLength).getUint16(
          MAGIC_BYTES.length + SALT_BYTES,
          false,
        )
        bodyStart = HEADER_PREFIX_BYTES + metaLen
        if (metaLen <= TAG_BYTES || bodyStart > totalCipherSize) {
          throw new ShareE2eeError('decrypt_failed', 'Encrypted file metadata is damaged.')
        }
        derivedPlainSize = plainSizeFromBodyCipher(totalCipherSize - bodyStart)
        totalFrames = Math.ceil(derivedPlainSize / SHARE_E2EE_FRAME_BYTES)
        key = await deriveItemKey(shareKey, salt, 'clyp-share-e2ee-v1|file')
        headerParsed = true
      }

      if (!meta) {
        if (pending.byteLength < bodyStart) return null
        let metaRaw: Uint8Array
        try {
          metaRaw = new Uint8Array(
            await crypto.subtle.decrypt(
              {
                name: 'AES-GCM',
                iv: frameNonce(0) as BufferSource,
                additionalData: frameAad(0, derivedPlainSize) as BufferSource,
              },
              key!,
              pending.subarray(HEADER_PREFIX_BYTES, bodyStart) as BufferSource,
            ),
          )
        } catch {
          throw new ShareE2eeError(
            'decrypt_failed',
            'Could not decrypt this file. Check that you opened the complete share link.',
          )
        }
        const parsed = JSON.parse(decoder.decode(metaRaw)) as { n?: unknown; t?: unknown; s?: unknown }
        if (
          typeof parsed.n !== 'string' ||
          typeof parsed.t !== 'string' ||
          typeof parsed.s !== 'number' ||
          parsed.s !== derivedPlainSize
        ) {
          throw new ShareE2eeError('decrypt_failed', 'Encrypted file metadata failed validation.')
        }
        meta = {
          name: parsed.n || 'file',
          contentType: parsed.t || 'application/octet-stream',
          size: derivedPlainSize,
        }
        consumePending(bodyStart)
      }

      while (nextFrameIndex <= totalFrames) {
        const zeroBased = nextFrameIndex - 1
        const plainChunkLen =
          zeroBased === totalFrames - 1
            ? derivedPlainSize - zeroBased * SHARE_E2EE_FRAME_BYTES
            : SHARE_E2EE_FRAME_BYTES
        const cipherLen = plainChunkLen + TAG_BYTES
        if (pending.byteLength < cipherLen) break
        let plain: Uint8Array
        try {
          plain = new Uint8Array(
            await crypto.subtle.decrypt(
              {
                name: 'AES-GCM',
                iv: frameNonce(nextFrameIndex) as BufferSource,
                additionalData: frameAad(nextFrameIndex, derivedPlainSize) as BufferSource,
              },
              key!,
              pending.subarray(0, cipherLen) as BufferSource,
            ),
          )
        } catch {
          throw new ShareE2eeError('decrypt_failed', 'Encrypted file failed its integrity check.')
        }
        consumePending(cipherLen)
        nextFrameIndex++
        await onPlaintext(plain)
      }

      return meta
    },
    async finish() {
      if (!headerParsed || !meta) {
        throw new ShareE2eeError('decrypt_failed', 'Encrypted file header is truncated.')
      }
      if (nextFrameIndex <= totalFrames || pending.byteLength !== 0) {
        throw new ShareE2eeError('decrypt_failed', 'Encrypted file body is truncated.')
      }
      return meta
    },
  }
}

export interface OpenedShareFile {
  blob: Blob
  name: string
  contentType: string
  size: number
}

/**
 * Decrypts a `CLYPENC1` Blob using `shareKey`, returning the verified plaintext
 * Blob together with its restored original filename and MIME type.
 */
export async function openShareBlob(encrypted: Blob, shareKey?: string): Promise<OpenedShareFile> {
  const decryptor = createShareDecryptor(shareKey, encrypted.size)
  const parts: BlobPart[] = []
  const SLAB_BYTES = 2 * 1024 * 1024
  for (let offset = 0; offset < encrypted.size; offset += SLAB_BYTES) {
    const chunk = new Uint8Array(await encrypted.slice(offset, Math.min(offset + SLAB_BYTES, encrypted.size)).arrayBuffer())
    await decryptor.push(chunk, (plain) => {
      parts.push(plain as BlobPart)
    })
  }
  const meta = await decryptor.finish()
  return {
    blob: new Blob(parts, { type: meta.contentType }),
    name: meta.name,
    contentType: meta.contentType,
    size: meta.size,
  }
}

export async function sealShareText(shareKey: string, note: { name: string; text: string }): Promise<string> {
  if (!canUseShareE2ee()) {
    throw new ShareE2eeError('unsupported', 'End-to-end encryption requires HTTPS or localhost.')
  }
  const salt = new Uint8Array(SALT_BYTES)
  crypto.getRandomValues(salt)
  const key = await deriveItemKey(shareKey, salt, 'clyp-share-e2ee-v1|text')
  const plain = encoder.encode(JSON.stringify(note))
  const cipher = new Uint8Array(
    await crypto.subtle.encrypt(
      { name: 'AES-GCM', iv: frameNonce(0) as BufferSource, additionalData: encoder.encode('text') as BufferSource },
      key,
      plain as BufferSource,
    ),
  )
  const combined = new Uint8Array(SALT_BYTES + cipher.length)
  combined.set(salt, 0)
  combined.set(cipher, SALT_BYTES)
  return `${TEXT_PREFIX}${toBase64Url(combined)}`
}

export async function openShareText(raw: string, shareKey?: string): Promise<{ name: string; text: string }> {
  if (!isEncryptedShareText(raw)) {
    throw new ShareE2eeError('decrypt_failed', 'Note is not encrypted.')
  }
  if (!shareKey) {
    throw new ShareE2eeError(
      'missing_key',
      'This note is end-to-end encrypted. Open the full share link (including #k=…) to decrypt it.',
    )
  }
  if (!canUseShareE2ee()) {
    throw new ShareE2eeError('unsupported', 'Decrypting end-to-end encrypted notes requires HTTPS or localhost.')
  }
  const combined = fromBase64Url(raw.slice(TEXT_PREFIX.length))
  if (combined.length <= SALT_BYTES + TAG_BYTES) {
    throw new ShareE2eeError('decrypt_failed', 'Encrypted note is truncated.')
  }
  const salt = combined.subarray(0, SALT_BYTES)
  const cipher = combined.subarray(SALT_BYTES)
  const key = await deriveItemKey(shareKey, salt, 'clyp-share-e2ee-v1|text')
  try {
    const plain = new Uint8Array(
      await crypto.subtle.decrypt(
        { name: 'AES-GCM', iv: frameNonce(0) as BufferSource, additionalData: encoder.encode('text') as BufferSource },
        key,
        cipher as BufferSource,
      ),
    )
    const parsed = JSON.parse(decoder.decode(plain)) as { name?: unknown; text?: unknown }
    if (typeof parsed.name !== 'string' || typeof parsed.text !== 'string') {
      throw new ShareE2eeError('decrypt_failed', 'Encrypted note metadata is invalid.')
    }
    return { name: parsed.name, text: parsed.text }
  } catch (error) {
    if (error instanceof ShareE2eeError) throw error
    throw new ShareE2eeError('decrypt_failed', 'Could not decrypt this note. Check that you opened the complete share link.')
  }
}
