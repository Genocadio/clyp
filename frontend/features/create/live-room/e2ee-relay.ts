import { getChunkedRelaySupport } from '@/lib/api/client'
import { E2EE_FRAME_BYTES, E2EE_TAG_BYTES, sealFile } from '@/lib/room-e2ee'
import { isOpfsWritableSupported, openOpfsTransferWriter, removeOpfsTransfer } from '@/lib/session/opfs-stream'
import { MAX_IN_MEMORY_DIRECT_BYTES } from '@/lib/validation'
import { uploadViaHttpRelay } from './transport'

/** Sealed bodies above this size go to a temporary OPFS file instead of memory. */
const SEALED_MEMORY_BYTES = 64 * 1024 * 1024
/** Number of 64 KiB E2EE frames sealed per chunked relay PUT (~4 MiB per slice). */
export const CHUNKED_RELAY_FRAMES = 64
const CHUNKED_RELAY_PLAIN_BYTES = CHUNKED_RELAY_FRAMES * E2EE_FRAME_BYTES

let streamingUnsupported = false
let chunkedUnsupported = false

/** Feature test for fetch upload streams (Chrome/Edge; needs HTTP/2 or HTTP/3 at run time). */
function supportsRequestStreams(): boolean {
  if (streamingUnsupported || typeof ReadableStream !== 'function' || typeof Request !== 'function') return false
  try {
    let duplexAccessed = false
    const hasContentType = new Request('https://example.invalid/', {
      body: new ReadableStream(),
      method: 'POST',
      get duplex() {
        duplexAccessed = true
        return 'half'
      },
    } as RequestInit).headers.has('Content-Type')
    return duplexAccessed && !hasContentType
  } catch {
    return false
  }
}

class StreamingUnavailable extends Error {}
class ChunkedRelayUnavailable extends Error {}

/** Approximate plaintext bytes behind `cipherBytes` of a sealed stream. */
export function plainBytesFor(cipherBytes: number): number {
  return Math.floor((cipherBytes * E2EE_FRAME_BYTES) / (E2EE_FRAME_BYTES + E2EE_TAG_BYTES))
}

async function streamUpload(
  url: string,
  token: string,
  file: Blob,
  key: CryptoKey,
  startFrame: number,
  onProgress: (cipherBytes: number) => void,
  signal: AbortSignal,
): Promise<void> {
  const frames = sealFile(file, key, startFrame)
  let pulled = 0
  const body = new ReadableStream<Uint8Array>(
    {
      async pull(controller) {
        const { done, value } = await frames.next()
        if (done) {
          controller.close()
          return
        }
        pulled += value.length
        onProgress(pulled)
        controller.enqueue(value)
      },
      cancel() {
        void frames.return(undefined)
      },
    },
    // One frame of read-ahead keeps progress close to what the network took.
    { highWaterMark: 1 },
  )
  let response: Response
  try {
    response = await fetch(url, {
      method: 'PUT',
      headers: { Authorization: `Bearer ${token}`, 'Content-Type': 'application/octet-stream' },
      body,
      duplex: 'half',
      signal,
      cache: 'no-store',
    } as RequestInit)
  } catch (error) {
    // fetch rejected with no response. Chrome refuses upload streams over
    // HTTP/1.1 (ERR_H2_OR_QUIC_REQUIRED) only after the stream has already
    // read ahead, so "nothing pulled" cannot tell this apart. Any TypeError
    // that is not our abort means "use chunked or sealed upload": the retry
    // reseals the same frames with the same key, so nothing is lost.
    if (!signal.aborted && error instanceof TypeError) {
      streamingUnsupported = true
      throw new StreamingUnavailable()
    }
    throw error
  }
  if (!response.ok) throw new Error(`Relay upload failed (${response.status})`)
}

interface SealedSlice {
  blob: Blob
  size: number
  isFinal: boolean
}

/**
 * Streams a large sealed file over sequential ~4 MiB HTTP PUT slices for browsers
 * without ReadableStream fetch upload bodies (Safari, Firefox, or HTTP/1.1).
 * Pipelines sealing of slice N+1 while slice N uploads so encryption is hidden behind I/O.
 */
async function chunkedUpload(
  url: string,
  token: string,
  file: Blob,
  key: CryptoKey,
  startFrame: number,
  onProgress: (cipherBytes: number) => void,
  signal: AbortSignal,
): Promise<void> {
  const parsedBase = new URL(url)
  const baseCipherOffset = Number.parseInt(parsedBase.searchParams.get('offset') || '0', 10) || 0
  const frames = sealFile(file, key, startFrame)
  const totalPlainRemaining = Math.max(0, file.size - startFrame * E2EE_FRAME_BYTES)
  const totalFramesRemaining = totalPlainRemaining === 0 ? 0 : Math.ceil(totalPlainRemaining / E2EE_FRAME_BYTES)
  let framesSealed = 0
  let sentCipherBytes = 0
  let chunkIndex = 0

  const sealSlice = async (): Promise<SealedSlice | null> => {
    if (framesSealed >= totalFramesRemaining) return null
    const targetFrames = Math.min(CHUNKED_RELAY_FRAMES, totalFramesRemaining - framesSealed)
    const parts: BlobPart[] = []
    let size = 0
    for (let i = 0; i < targetFrames; i++) {
      if (signal.aborted) throw new Error('Relay upload aborted.')
      const next = await frames.next()
      if (next.done) break
      parts.push(next.value as BlobPart)
      size += next.value.byteLength
      framesSealed++
    }
    return {
      blob: new Blob(parts, { type: 'application/octet-stream' }),
      size,
      isFinal: framesSealed >= totalFramesRemaining,
    }
  }

  let nextSlicePromise: Promise<SealedSlice | null> | null = sealSlice()
  try {
    while (nextSlicePromise) {
      const current: SealedSlice | null = await nextSlicePromise
      nextSlicePromise = null
      if (!current) break
      // Pipeline sealing of the next 4 MiB slice while the current slice uploads.
      nextSlicePromise = current.isFinal ? null : sealSlice()

      const chunkUrl = new URL(url)
      chunkUrl.searchParams.set('chunk', '1')
      chunkUrl.searchParams.set('chunk_offset', String(baseCipherOffset + sentCipherBytes))
      chunkUrl.searchParams.set('final', current.isFinal ? '1' : '0')

      const baseLoaded = sentCipherBytes
      try {
        await uploadViaHttpRelay(
          chunkUrl.toString(),
          token,
          current.blob,
          (loaded) => onProgress(baseLoaded + loaded),
          signal,
        )
      } catch (error) {
        // Older servers that do not recognize chunk=1 reject the initial chunk; fall back to single-PUT sealedBody.
        const msg = error instanceof Error ? error.message : ''
        if (chunkIndex === 0 && !signal.aborted && /\((400|405|501)\)/.test(msg)) {
          chunkedUnsupported = true
          throw new ChunkedRelayUnavailable()
        }
        throw error
      }
      sentCipherBytes += current.size
      chunkIndex++
    }
  } finally {
    if (nextSlicePromise) {
      void nextSlicePromise.catch(() => null)
    }
    await frames.return(undefined).catch(() => undefined)
  }
}

/** Seals the whole remaining file up front, into OPFS when large, else memory. */
async function sealedBody(
  file: Blob,
  key: CryptoKey,
  startFrame: number,
  signal: AbortSignal,
): Promise<{ body: Blob; cleanup: () => Promise<void> }> {
  const remaining = file.size - startFrame * E2EE_FRAME_BYTES
  if (remaining > SEALED_MEMORY_BYTES && isOpfsWritableSupported()) {
    const opfsKey = `e2ee-out-${crypto.randomUUID()}`
    const writer = await openOpfsTransferWriter(opfsKey, 'sealed.bin', 'application/octet-stream')
    try {
      for await (const frame of sealFile(file, key, startFrame)) {
        if (signal.aborted) throw new Error('Relay upload aborted.')
        await writer.write(frame.buffer as ArrayBuffer)
      }
      const body = await writer.finish()
      return { body, cleanup: () => removeOpfsTransfer(opfsKey) }
    } catch (error) {
      await writer.abort()
      throw error
    }
  }
  if (remaining > MAX_IN_MEMORY_DIRECT_BYTES) {
    throw new Error('This browser cannot encrypt a file this large for the relay. Use Chrome or Edge, or put both devices on the same network.')
  }
  const parts: BlobPart[] = []
  for await (const frame of sealFile(file, key, startFrame)) {
    if (signal.aborted) throw new Error('Relay upload aborted.')
    parts.push(frame as BlobPart)
  }
  return { body: new Blob(parts, { type: 'application/octet-stream' }), cleanup: async () => undefined }
}

/**
 * Uploads `file` from frame `startFrame` on, sealed end to end.
 * 1) Uses single-request ReadableStream fetch upload when supported (Chrome/Edge over H2/H3).
 * 2) For larger files on Safari/Firefox/HTTP/1.1, streams in pipelined 4 MiB encrypted PUT chunks
 *    so the receiver starts downloading immediately instead of waiting for full-file pre-encryption.
 * 3) For small files (<= 4 MiB) or servers without chunked relay support, seals once and PUTs.
 * onProgress receives ciphertext bytes handed to the network.
 */
export async function uploadSealedRelay(
  url: string,
  token: string,
  file: Blob,
  key: CryptoKey,
  startFrame: number,
  onProgress: (cipherBytes: number) => void,
  signal: AbortSignal,
): Promise<void> {
  if (supportsRequestStreams()) {
    try {
      await streamUpload(url, token, file, key, startFrame, onProgress, signal)
      return
    } catch (error) {
      if (!(error instanceof StreamingUnavailable)) throw error
    }
  }
  const remaining = Math.max(0, file.size - startFrame * E2EE_FRAME_BYTES)
  if (!chunkedUnsupported && getChunkedRelaySupport() !== 'unsupported' && remaining > CHUNKED_RELAY_PLAIN_BYTES) {
    try {
      await chunkedUpload(url, token, file, key, startFrame, onProgress, signal)
      return
    } catch (error) {
      if (!(error instanceof ChunkedRelayUnavailable)) throw error
    }
  }
  const { body, cleanup } = await sealedBody(file, key, startFrame, signal)
  try {
    await uploadViaHttpRelay(url, token, body, onProgress, signal)
  } finally {
    await cleanup().catch(() => undefined)
  }
}
