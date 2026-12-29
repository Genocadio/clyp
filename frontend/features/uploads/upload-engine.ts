import type { ApiClient } from '@/lib/api/client'
import type { Upload } from '@/lib/api/types'
import type { ChunkSource } from '@/lib/share-e2ee'

/** Chunk size is a tuned default; the server, not the client, decides what is accepted. */
export const UPLOAD_CHUNK_BYTES = 16 * 1024 * 1024
/** Chunks in flight at the start of an upload. The count then adapts to the link. */
export const UPLOAD_PARALLEL_CHUNKS = 3
export const UPLOAD_MIN_PARALLEL_CHUNKS = 1
export const UPLOAD_MAX_PARALLEL_CHUNKS = 6
export const MAX_PARALLEL_UPLOADS = 2

/**
 * Picks the next chunk count from the last two measured rates (bytes per ms).
 * More chunks hide latency on a long link, but too many split a slow link into
 * small pieces. A 10% band stops the count from moving on noise.
 */
export function nextParallelChunks(current: number, previousRate: number, rate: number): number {
  if (previousRate <= 0 || rate <= 0) return current
  if (rate > previousRate * 1.1) return Math.min(current + 1, UPLOAD_MAX_PARALLEL_CHUNKS)
  if (rate < previousRate * 0.9) return Math.max(current - 1, UPLOAD_MIN_PARALLEL_CHUNKS)
  return current
}

interface SendOptions {
  api: ApiClient
  token: string
  upload: Upload
  file: Blob | ChunkSource
  signal?: AbortSignal
  onProgress: (offset: number) => void
}

/**
 * Sends the bytes the server has not acknowledged yet. Up to `parallel` chunks
 * are in flight at once, and a new one starts as soon as any finishes, so one
 * slow chunk does not hold the others back (a whole batch used to wait for its
 * slowest chunk). Chunks may arrive out of order; the server reports how many
 * bytes from 0 are in place, and only that number counts as progress.
 */
export async function sendRemainingBytes({ api, token, upload, file, signal, onProgress }: SendOptions): Promise<void> {
  let parallel = UPLOAD_PARALLEL_CHUNKS
  let previousRate = 0
  let offset = upload.offset
  for (let pass = 0; pass < 3; pass++) {
    let progress = 0
    // The rate is measured over windows of about `parallel` chunks.
    let windowStartedAt = performance.now()
    let windowBytes = 0
    const inFlight = new Set<Promise<void>>()
    let failure: unknown = null

    const launch = (start: number, end: number) => {
      const task = (async () => {
        const chunk = 'sliceChunk' in file ? await file.sliceChunk(start, end) : file.slice(start, end)
        const result = await api.appendUploadChunk(upload.id, token, start, chunk, signal)
        if (result.offset > progress) {
          progress = result.offset
          onProgress(progress)
        }
        windowBytes += end - start
        if (windowBytes >= parallel * UPLOAD_CHUNK_BYTES) {
          const elapsed = performance.now() - windowStartedAt
          if (elapsed > 0) {
            const rate = windowBytes / elapsed
            parallel = nextParallelChunks(parallel, previousRate, rate)
            previousRate = rate
          }
          windowStartedAt = performance.now()
          windowBytes = 0
        }
      })()
        .catch((error: unknown) => {
          failure ??= error
        })
        .finally(() => inFlight.delete(task))
      inFlight.add(task)
    }

    while ((offset < upload.size || inFlight.size > 0) && failure === null) {
      while (offset < upload.size && inFlight.size < parallel && failure === null) {
        const end = Math.min(offset + UPLOAD_CHUNK_BYTES, upload.size)
        launch(offset, end)
        offset = end
      }
      if (inFlight.size > 0) await Promise.race(inFlight)
    }
    if (failure !== null) {
      await Promise.allSettled(inFlight)
      throw failure
    }

    // Ask the server what is in place; a gap is re-sent from its offset.
    const { upload: confirmed } = await api.getUpload(upload.id, token)
    onProgress(confirmed.offset)
    if (confirmed.offset >= upload.size) return
    offset = confirmed.offset
  }
  throw new Error('The server did not confirm every uploaded byte.')
}
