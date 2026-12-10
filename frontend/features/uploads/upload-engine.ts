import type { ApiClient } from '@/lib/api/client'
import type { Upload } from '@/lib/api/types'

/** Chunk size is a tuned default; the server, not the client, decides what is accepted. */
export const UPLOAD_CHUNK_BYTES = 5 * 1024 * 1024
export const MAX_PARALLEL_UPLOADS = 2

interface SendOptions {
  api: ApiClient
  token: string
  upload: Upload
  file: Blob
  signal?: AbortSignal
  onProgress: (offset: number) => void
}

/**
 * Sends the bytes the server has not acknowledged yet. The caller must read the
 * upload's offset from the server first; local progress is never trusted.
 */
export async function sendRemainingBytes({ api, token, upload, file, signal, onProgress }: SendOptions): Promise<void> {
  let offset = upload.offset
  while (offset < upload.size) {
    const end = Math.min(offset + UPLOAD_CHUNK_BYTES, upload.size)
    const result = await api.appendUploadChunk(upload.id, token, offset, file.slice(offset, end), signal)
    offset = result.offset
    onProgress(offset)
  }
}
