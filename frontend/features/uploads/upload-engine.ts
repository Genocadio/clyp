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
 * Sends the bytes the server has not acknowledged yet. Chunks go in parallel and
 * may arrive out of order; the server reports how many bytes from 0 are in
 * place, and only that number counts as progress.
 */
export async function sendRemainingBytes({ api, token, upload, file, signal, onProgress }: SendOptions): Promise<void> {
  let offset = upload.offset
  let parallel = UPLOAD_PARALLEL_CHUNKS
  let previousRate = 0
  for (let pass = 0; pass < 3; pass++) {
    while (offset < upload.size) {
      const batch: Array<{ start: number; end: number }> = []
      for (let index = 0; index < parallel && offset < upload.size; index++) {
        const start = offset
        const end = Math.min(start + UPLOAD_CHUNK_BYTES, upload.size)
        batch.push({ start, end })
        offset = end
      }
      const startedAt = performance.now()
      const results = await Promise.all(
        batch.map(async ({ start, end }) => {
          const chunk = 'sliceChunk' in file ? await file.sliceChunk(start, end) : file.slice(start, end)
          return api.appendUploadChunk(upload.id, token, start, chunk, signal)
        }),
      )
      const elapsed = performance.now() - startedAt
      const sent = batch.reduce((sum, { start, end }) => sum + (end - start), 0)
      if (elapsed > 0 && sent > 0) {
        const rate = sent / elapsed
        parallel = nextParallelChunks(parallel, previousRate, rate)
        previousRate = rate
      }
      // A chunk past a gap does not advance the server's contiguous offset, so
      // progress can lag one batch behind. Ask the server after the last batch.
      const progress = results.reduce((max, result) => Math.max(max, result.offset), 0)
      if (progress > 0) onProgress(progress)
    }

    const { upload: confirmed } = await api.getUpload(upload.id, token)
    onProgress(confirmed.offset)
    if (confirmed.offset >= upload.size) return
    offset = confirmed.offset
  }
  throw new Error('The server did not confirm every uploaded byte.')
}
