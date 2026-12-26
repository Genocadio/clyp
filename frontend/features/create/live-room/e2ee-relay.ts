import { E2EE_FRAME_BYTES, E2EE_TAG_BYTES, sealFile } from '@/lib/room-e2ee'
import { isOpfsWritableSupported, openOpfsTransferWriter, removeOpfsTransfer } from '@/lib/session/opfs-stream'
import { MAX_IN_MEMORY_DIRECT_BYTES } from '@/lib/validation'
import { uploadViaHttpRelay } from './transport'

/** Sealed bodies above this size go to a temporary OPFS file instead of memory. */
const SEALED_MEMORY_BYTES = 64 * 1024 * 1024

let streamingUnsupported = false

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
    // that is not our abort means "use a sealed body": the retry reseals the
    // same frames with the same key, so nothing is lost.
    if (!signal.aborted && error instanceof TypeError) {
      streamingUnsupported = true
      throw new StreamingUnavailable()
    }
    throw error
  }
  if (!response.ok) throw new Error(`Relay upload failed (${response.status})`)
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
 * Uploads `file` from frame `startFrame` on, sealed end to end. Streams the
 * ciphertext when the browser can; otherwise seals first, then uploads.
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
  const { body, cleanup } = await sealedBody(file, key, startFrame, signal)
  try {
    await uploadViaHttpRelay(url, token, body, onProgress, signal)
  } finally {
    await cleanup().catch(() => undefined)
  }
}
