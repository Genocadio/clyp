/**
 * Integrity check for files too large to hash in one piece. The file is cut
 * into fixed 2 MiB blocks, each hashed with Web Crypto (native speed, off the
 * main thread), and the root is SHA-256 over a header and all block digests.
 *
 * Both sides compute it the same way from their own copy, so it does not
 * depend on how the bytes travelled (striped channels, resumes, relays):
 * the sender hashes its file while sending, the receiver hashes what it
 * stored, and they compare one value.
 *
 * Returns null where Web Crypto is unavailable (plain-HTTP local mode); the
 * transfer then goes unverified, as before.
 */

export const BLOCK_HASH_BYTES = 2 * 1024 * 1024
const ROOT_LABEL = new TextEncoder().encode('clyp-block-root-v1')
/** Blocks hashed at once: enough to keep Web Crypto busy, bounded memory. */
const DEFAULT_CONCURRENCY = 4

export interface BlockRootOptions {
  signal?: AbortSignal
  concurrency?: number
}

function toHex(bytes: Uint8Array): string {
  let hex = ''
  for (const byte of bytes) hex += byte.toString(16).padStart(2, '0')
  return hex
}

export function blockHashAvailable(): boolean {
  return typeof globalThis.crypto?.subtle?.digest === 'function'
}

export async function blockRoot(blob: Blob, options: BlockRootOptions = {}): Promise<string | null> {
  if (!blockHashAvailable()) return null
  const subtle = globalThis.crypto.subtle
  const count = Math.max(1, Math.ceil(blob.size / BLOCK_HASH_BYTES))
  const digests = new Uint8Array(count * 32)
  const concurrency = Math.max(1, options.concurrency ?? DEFAULT_CONCURRENCY)
  let next = 0

  const worker = async () => {
    while (next < count) {
      if (options.signal?.aborted) throw new DOMException('Aborted', 'AbortError')
      const index = next++
      const start = index * BLOCK_HASH_BYTES
      const bytes = await blob.slice(start, Math.min(start + BLOCK_HASH_BYTES, blob.size)).arrayBuffer()
      digests.set(new Uint8Array(await subtle.digest('SHA-256', bytes)), index * 32)
    }
  }
  await Promise.all(Array.from({ length: Math.min(concurrency, count) }, worker))

  const header = new Uint8Array(ROOT_LABEL.byteLength + 12)
  header.set(ROOT_LABEL)
  const view = new DataView(header.buffer)
  view.setBigUint64(ROOT_LABEL.byteLength, BigInt(blob.size))
  view.setUint32(ROOT_LABEL.byteLength + 8, BLOCK_HASH_BYTES)
  const input = new Uint8Array(header.byteLength + digests.byteLength)
  input.set(header)
  input.set(digests, header.byteLength)
  return toHex(new Uint8Array(await subtle.digest('SHA-256', input)))
}

export function validBlockRoot(value: unknown): value is string {
  return typeof value === 'string' && /^[0-9a-f]{64}$/.test(value)
}
