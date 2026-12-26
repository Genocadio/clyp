const OPFS_DIR_NAME = 'clyp-transfers'
const WRITE_BATCH_BYTES = 1024 * 1024 // 1 MiB write coalescing buffer

export interface OpfsTransferWriter {
  write: (chunk: ArrayBuffer) => Promise<void>
  /** Flushes pending bytes and closes the handle while keeping the partial file on disk for resume. */
  pause: () => Promise<number>
  finish: () => Promise<File>
  abort: () => Promise<void>
}

export function isOpfsWritableSupported(): boolean {
  return (
    typeof navigator !== 'undefined' &&
    typeof navigator.storage?.getDirectory === 'function' &&
    typeof FileSystemFileHandle !== 'undefined' &&
    typeof FileSystemFileHandle.prototype.createWritable === 'function'
  )
}

async function getTransfersDir(): Promise<FileSystemDirectoryHandle> {
  const root = await navigator.storage.getDirectory()
  return root.getDirectoryHandle(OPFS_DIR_NAME, { create: true })
}

function safeOpfsFilename(transferKey: string): string {
  return `${transferKey.replace(/[^a-zA-Z0-9_-]/g, '_').slice(0, 120)}.bin`
}

async function createWriterFromHandle(
  dir: FileSystemDirectoryHandle,
  filename: string,
  handle: FileSystemFileHandle,
  writable: FileSystemWritableFileStream,
  initialBytes: number,
  originalName: string,
  contentType: string,
): Promise<OpfsTransferWriter> {
  let pending: Uint8Array[] = []
  let pendingBytes = 0
  let writtenBytes = initialBytes
  let closed = false

  async function flush() {
    if (pendingBytes === 0) return
    if (pending.length === 1) {
      await writable.write(pending[0] as unknown as BufferSource)
    } else {
      const merged = new Uint8Array(pendingBytes)
      let offset = 0
      for (const part of pending) {
        merged.set(part, offset)
        offset += part.byteLength
      }
      await writable.write(merged)
    }
    writtenBytes += pendingBytes
    pending = []
    pendingBytes = 0
  }

  return {
    async write(chunk: ArrayBuffer) {
      if (closed) return
      pending.push(new Uint8Array(chunk))
      pendingBytes += chunk.byteLength
      if (pendingBytes >= WRITE_BATCH_BYTES) {
        await flush()
      }
    },
    async pause() {
      if (closed) return writtenBytes
      try {
        await flush()
        await writable.close()
      } catch {
        // Ignore close errors if browser already interrupted the stream.
      } finally {
        closed = true
      }
      try {
        const partial = await handle.getFile()
        writtenBytes = partial.size
      } catch {
        // Keep tracked writtenBytes if getFile fails.
      }
      return writtenBytes
    },
    async finish() {
      if (closed) throw new Error('Transfer writer is already closed.')
      await flush()
      await writable.close()
      closed = true
      const rawFile = await handle.getFile()
      return new File([rawFile], originalName, {
        type: contentType || 'application/octet-stream',
        lastModified: Date.now(),
      })
    },
    async abort() {
      if (!closed) {
        closed = true
        pending = []
        pendingBytes = 0
        try {
          await writable.abort()
        } catch {
          // Ignore abort errors on already-closed streams.
        }
      }
      try {
        await dir.removeEntry(filename)
      } catch {
        // Ignore missing entry cleanup.
      }
    },
  }
}

/**
 * Opens a fresh OPFS-backed streaming writer that coalesces incoming chunks
 * into ~1 MiB writes so multi-GB transfers use minimal RAM and disk I/O.
 */
export async function openOpfsTransferWriter(
  transferKey: string,
  originalName: string,
  contentType: string,
): Promise<OpfsTransferWriter> {
  const dir = await getTransfersDir()
  const filename = safeOpfsFilename(transferKey)
  const handle = await dir.getFileHandle(filename, { create: true })
  const writable = await handle.createWritable()
  return createWriterFromHandle(dir, filename, handle, writable, 0, originalName, contentType)
}

/**
 * Reopens a previously paused OPFS transfer file at `expectedOffset` so an
 * interrupted transfer can resume without re-downloading already-received bytes.
 */
export async function resumeOpfsTransferWriter(
  transferKey: string,
  originalName: string,
  contentType: string,
  expectedOffset: number,
): Promise<{ writer: OpfsTransferWriter; offset: number } | null> {
  if (!isOpfsWritableSupported() || expectedOffset <= 0) return null
  try {
    const dir = await getTransfersDir()
    const filename = safeOpfsFilename(transferKey)
    const handle = await dir.getFileHandle(filename, { create: false })
    const existing = await handle.getFile()
    if (existing.size === 0) return null
    const resumeOffset = Math.min(existing.size, expectedOffset)
    const writable = await handle.createWritable({ keepExistingData: true })
    if (resumeOffset < existing.size) {
      await writable.truncate(resumeOffset)
    }
    await writable.seek(resumeOffset)
    const writer = await createWriterFromHandle(
      dir,
      filename,
      handle,
      writable,
      resumeOffset,
      originalName,
      contentType,
    )
    return { writer, offset: resumeOffset }
  } catch {
    return null
  }
}

export async function removeOpfsTransfer(transferKey: string): Promise<void> {
  if (!isOpfsWritableSupported()) return
  try {
    const dir = await getTransfersDir()
    await dir.removeEntry(safeOpfsFilename(transferKey))
  } catch {
    // Ignore cleanup errors.
  }
}

export async function purgeOpfsTransfers(): Promise<void> {
  if (!isOpfsWritableSupported()) return
  try {
    const root = await navigator.storage.getDirectory()
    await root.removeEntry(OPFS_DIR_NAME, { recursive: true })
  } catch {
    // Ignore if directory does not exist.
  }
}

export const DEFAULT_OPFS_STALE_MS = 24 * 60 * 60 * 1000 // 24 hours

export interface OpfsSweepableEntry {
  kind: 'file' | 'directory'
  getFile?: () => Promise<{ lastModified: number }>
}

export interface OpfsSweepableDir {
  entries?: () => AsyncIterableIterator<[string, OpfsSweepableEntry]>
  removeEntry(name: string, options?: { recursive?: boolean }): Promise<void>
}

/**
 * Deletes stale transfer files older than `maxAgeMs` from `dir`, preserving
 * recent partial transfers so refreshes can still resume while abandoned files
 * from crashed tabs do not permanently consume browser storage quota.
 */
export async function sweepStaleDirectoryEntries(
  dir: OpfsSweepableDir,
  maxAgeMs = DEFAULT_OPFS_STALE_MS,
  now = Date.now(),
): Promise<number> {
  if (typeof dir.entries !== 'function') return 0
  let removed = 0
  const cutoff = now - maxAgeMs
  const toDelete: string[] = []
  for await (const [name, handle] of dir.entries()) {
    if (handle.kind !== 'file' || typeof handle.getFile !== 'function') continue
    try {
      const file = await handle.getFile()
      if (file.lastModified <= cutoff) toDelete.push(name)
    } catch {
      toDelete.push(name)
    }
  }
  for (const name of toDelete) {
    try {
      await dir.removeEntry(name)
      removed++
    } catch {
      // Ignore concurrent removal.
    }
  }
  return removed
}

/** Sweeps orphaned OPFS temp files older than `maxAgeMs` on app startup. */
export async function sweepStaleOpfsTransfers(maxAgeMs = DEFAULT_OPFS_STALE_MS): Promise<number> {
  if (!isOpfsWritableSupported()) return 0
  try {
    const root = await navigator.storage.getDirectory()
    const dir = (await root.getDirectoryHandle(OPFS_DIR_NAME, { create: false })) as unknown as OpfsSweepableDir
    return await sweepStaleDirectoryEntries(dir, maxAgeMs)
  } catch {
    return 0
  }
}
