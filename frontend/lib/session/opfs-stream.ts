const OPFS_DIR_NAME = 'clyp-transfers'
const WRITE_BATCH_BYTES = 1024 * 1024 // 1 MiB write coalescing buffer

export interface OpfsTransferWriter {
  write: (chunk: ArrayBuffer) => Promise<void>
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

function safeOpfsFilename(transferId: string): string {
  return `${transferId.replace(/[^a-zA-Z0-9_-]/g, '_')}.bin`
}

/**
 * Opens an OPFS-backed streaming writer that coalesces incoming WebRTC chunks
 * into ~1 MiB writes so multi-GB transfers use minimal RAM and disk I/O.
 */
export async function openOpfsTransferWriter(
  transferId: string,
  originalName: string,
  contentType: string,
): Promise<OpfsTransferWriter> {
  const dir = await getTransfersDir()
  const filename = safeOpfsFilename(transferId)
  const handle = await dir.getFileHandle(filename, { create: true })
  const writable = await handle.createWritable()

  let pending: Uint8Array[] = []
  let pendingBytes = 0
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
    async finish() {
      if (closed) throw new Error('Transfer writer is already closed.')
      await flush()
      await writable.close()
      closed = true
      const rawFile = await handle.getFile()
      // Return a disk-backed File view with the original name and content type.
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

export async function removeOpfsTransfer(transferId: string): Promise<void> {
  if (!isOpfsWritableSupported()) return
  try {
    const dir = await getTransfersDir()
    await dir.removeEntry(safeOpfsFilename(transferId))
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
