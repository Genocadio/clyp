// Extracted from use-live-room.ts; behavior unchanged.
import { Sha256 } from '@/lib/session/sha256'
import { HASH_SLICE_BYTES } from './constants'

// File identity must not include the sender's participant ID: a reconnecting
// sender can get a new ID, and old rows would then appear as duplicates.
export function makeFileKey(name: string, size: number, sha256: string): string {
  return sha256 ? `${name}:${size}:${sha256}` : `${name}:${size}`
}

/** Reads the DTLS fingerprint line from an SDP. It stays the same across an ICE restart. */
export function sdpFingerprint(sdp: string): string {
  const line = sdp.split(/\r\n|\n/).find((entry) => entry.startsWith('a=fingerprint:'))
  return line ?? ''
}

export function makeOpfsKey(roomID: string, name: string, size: number, sha256: string): string {
  let hash = 2166136261
  const input = `${roomID}:${name}:${size}:${sha256}`
  for (let i = 0; i < input.length; i++) {
    hash ^= input.charCodeAt(i)
    hash = Math.imul(hash, 16777619)
  }
  return `resume_${roomID}_${(hash >>> 0).toString(36)}`
}

export function wait(milliseconds: number): Promise<void> {
  return new Promise((resolve) => window.setTimeout(resolve, milliseconds))
}

export function toHex(bytes: ArrayBuffer): string {
  return Array.from(new Uint8Array(bytes), (byte) => byte.toString(16).padStart(2, '0')).join('')
}

export function randomTransferID(): string {
  if (typeof globalThis.crypto?.randomUUID === 'function') {
    return globalThis.crypto.randomUUID()
  }
  const bytes = new Uint8Array(16)
  if (typeof globalThis.crypto?.getRandomValues === 'function') {
    globalThis.crypto.getRandomValues(bytes)
  } else {
    for (let i = 0; i < bytes.length; i++) bytes[i] = Math.floor(Math.random() * 256)
  }
  return Array.from(bytes, (b) => b.toString(16).padStart(2, '0')).join('')
}

/**
 * SHA-256 of a blob as hex. Plain-HTTP pages (e.g. a LAN IP in local mode) have no
 * crypto.subtle, so they use the bundled implementation instead of skipping the check.
 */
/** Coarse device facts for transfer telemetry: phone or computer, and CPU threads. */
export function deviceTelemetry(): { device: 'mobile' | 'desktop'; cores?: number } {
  if (typeof navigator === 'undefined') return { device: 'desktop' }
  const hinted = (navigator as Navigator & { userAgentData?: { mobile?: boolean } }).userAgentData?.mobile
  const mobile = hinted ?? /Android|iPhone|iPad|iPod|Mobile/i.test(navigator.userAgent)
  const cores = navigator.hardwareConcurrency
  return { device: mobile ? 'mobile' : 'desktop', ...(Number.isInteger(cores) && cores > 0 ? { cores } : {}) }
}

/** Whole-file SHA-256: native Web Crypto, with the slow incremental hasher only as a fallback. */
export async function digest(blob: Blob): Promise<string> {
  if (!globalThis.crypto?.subtle) return digestFile(blob)
  return toHex(await crypto.subtle.digest('SHA-256', await blob.arrayBuffer()))
}

/** Hashes a file in slices, so a large file never sits in memory as one buffer. */
export async function digestFile(file: Blob): Promise<string> {
  const hasher = new Sha256()
  for (let offset = 0; offset < file.size; offset += HASH_SLICE_BYTES) {
    const end = Math.min(offset + HASH_SLICE_BYTES, file.size)
    hasher.update(new Uint8Array(await file.slice(offset, end).arrayBuffer()))
  }
  return hasher.hex()
}
