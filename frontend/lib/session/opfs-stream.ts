const OPFS_DIR_NAME = 'clyp-transfers'
const WRITE_BATCH_BYTES = 1024 * 1024 // 1 MiB write coalescing buffer for createWritable fallback
const WORKER_WRITE_BATCH_BYTES = 512 * 1024 // 512 KiB coalescing buffer before transferring to Worker
const WORKER_MAX_IN_FLIGHT = 8 // Bounded pipelined writes in flight to the OPFS Worker

export interface OpfsTransferWriter {
  write: (chunk: ArrayBuffer) => Promise<void>
  /** Writes a chunk directly at a byte offset (used by parallel striped channels). */
  writeAt: (chunk: ArrayBuffer, offset: number) => Promise<void>
  /** Flushes pending bytes and closes the handle while keeping the partial file on disk for resume. */
  pause: (truncateTo?: number) => Promise<number>
  finish: () => Promise<File>
  abort: () => Promise<void>
  /** True when backed by a Dedicated Worker + FileSystemSyncAccessHandle. */
  readonly usesWorkerSyncHandle?: boolean
}

let workerSyncSupported: boolean | null = null

function canAttemptWorkerSync(): boolean {
  if (workerSyncSupported === false) return false
  return (
    typeof navigator !== 'undefined' &&
    typeof navigator.storage?.getDirectory === 'function' &&
    typeof Worker === 'function' &&
    typeof Blob === 'function' &&
    typeof URL !== 'undefined' &&
    typeof URL.createObjectURL === 'function'
  )
}

function isCreateWritableSupported(): boolean {
  return (
    typeof navigator !== 'undefined' &&
    typeof navigator.storage?.getDirectory === 'function' &&
    typeof FileSystemFileHandle !== 'undefined' &&
    typeof FileSystemFileHandle.prototype.createWritable === 'function'
  )
}

export function isOpfsWritableSupported(): boolean {
  return canAttemptWorkerSync() || isCreateWritableSupported()
}

async function getTransfersDir(): Promise<FileSystemDirectoryHandle> {
  const root = await navigator.storage.getDirectory()
  return root.getDirectoryHandle(OPFS_DIR_NAME, { create: true })
}

function safeOpfsFilename(transferKey: string): string {
  return `${transferKey.replace(/[^a-zA-Z0-9_-]/g, '_').slice(0, 120)}.bin`
}

/**
 * Self-contained Dedicated Worker script using FileSystemSyncAccessHandle for
 * high-throughput, off-main-thread OPFS writes (2-4x faster than main-thread
 * FileSystemWritableFileStream and supported on Safari/iOS as well).
 */
const OPFS_SYNC_WORKER_SOURCE = `
let dirHandle = null;
let fileName = '';
let syncHandle = null;
let cursor = 0;

self.onmessage = async (event) => {
  const msg = event.data;
  const id = msg && msg.id;
  try {
    if (msg.op === 'open') {
      const root = await navigator.storage.getDirectory();
      dirHandle = await root.getDirectoryHandle(msg.dirName, { create: true });
      fileName = msg.filename;
      const handle = await dirHandle.getFileHandle(fileName, { create: msg.mode === 'create' });
      if (typeof handle.createSyncAccessHandle !== 'function') {
        throw new Error('createSyncAccessHandle unavailable');
      }
      syncHandle = await handle.createSyncAccessHandle();
      if (msg.mode === 'create') {
        syncHandle.truncate(0);
        cursor = 0;
      } else {
        const existingSize = syncHandle.getSize();
        if (existingSize === 0) {
          syncHandle.close();
          syncHandle = null;
          throw new Error('empty_resume_file');
        }
        cursor = Math.min(existingSize, msg.expectedOffset || 0);
        if (cursor < existingSize) {
          syncHandle.truncate(cursor);
        }
      }
      self.postMessage({ id, ok: true, size: cursor });
      return;
    }

    if (msg.op === 'write') {
      if (!syncHandle) throw new Error('writer_closed');
      const view = new Uint8Array(msg.chunk);
      const at = typeof msg.offset === 'number' ? msg.offset : cursor;
      let written = 0;
      while (written < view.byteLength) {
        const slice = written === 0 ? view : view.subarray(written);
        const n = syncHandle.write(slice, { at: at + written });
        if (n <= 0) throw new Error('short_write');
        written += n;
      }
      const end = at + written;
      if (end > cursor) cursor = end;
      self.postMessage({ id, ok: true, size: cursor });
      return;
    }

    if (msg.op === 'pause') {
      let finalSize = cursor;
      if (syncHandle) {
        if (typeof msg.truncateTo === 'number' && msg.truncateTo >= 0 && msg.truncateTo < syncHandle.getSize()) {
          syncHandle.truncate(msg.truncateTo);
        }
        syncHandle.flush();
        finalSize = syncHandle.getSize();
        syncHandle.close();
        syncHandle = null;
      }
      self.postMessage({ id, ok: true, size: finalSize });
      return;
    }

    if (msg.op === 'finish') {
      if (!syncHandle) throw new Error('writer_closed');
      syncHandle.flush();
      const finalSize = syncHandle.getSize();
      syncHandle.close();
      syncHandle = null;
      self.postMessage({ id, ok: true, size: finalSize });
      return;
    }

    if (msg.op === 'abort') {
      if (syncHandle) {
        try { syncHandle.close(); } catch {}
        syncHandle = null;
      }
      if (dirHandle && fileName) {
        try { await dirHandle.removeEntry(fileName); } catch {}
      }
      self.postMessage({ id, ok: true, size: 0 });
      return;
    }

    throw new Error('unknown_op');
  } catch (err) {
    self.postMessage({
      id,
      ok: false,
      error: err && err.message ? String(err.message) : 'opfs_worker_error',
    });
  }
};
`

interface WorkerReply {
  id: number
  ok: boolean
  size?: number
  error?: string
}

async function openWorkerSyncWriter(
  filename: string,
  mode: 'create' | 'resume',
  expectedOffset: number,
  originalName: string,
  contentType: string,
): Promise<{ writer: OpfsTransferWriter; offset: number }> {
  const blobUrl = URL.createObjectURL(new Blob([OPFS_SYNC_WORKER_SOURCE], { type: 'application/javascript' }))
  let worker: Worker
  try {
    worker = new Worker(blobUrl)
  } finally {
    URL.revokeObjectURL(blobUrl)
  }

  let nextId = 1
  const pendingRpc = new Map<number, { resolve: (size: number) => void; reject: (err: Error) => void }>()
  let workerFailed: Error | null = null
  let closed = false
  let writtenBytes = 0
  let seqPending: Uint8Array[] = []
  let seqPendingBytes = 0
  const inFlightWrites = new Set<Promise<void>>()

  const rejectAll = (err: Error) => {
    workerFailed = err
    for (const entry of pendingRpc.values()) entry.reject(err)
    pendingRpc.clear()
  }

  worker.onmessage = (event: MessageEvent<WorkerReply>) => {
    const reply = event.data
    if (!reply || typeof reply.id !== 'number') return
    const waiter = pendingRpc.get(reply.id)
    if (!waiter) return
    pendingRpc.delete(reply.id)
    if (reply.ok) {
      if (typeof reply.size === 'number') writtenBytes = reply.size
      waiter.resolve(reply.size ?? writtenBytes)
    } else {
      waiter.reject(new Error(reply.error || 'OPFS worker write failed.'))
    }
  }

  worker.onerror = (event) => {
    rejectAll(new Error(event.message || 'OPFS worker crashed.'))
  }

  function rpc(payload: Record<string, unknown>, transfer?: Transferable[]): Promise<number> {
    if (workerFailed) return Promise.reject(workerFailed)
    const id = nextId++
    return new Promise<number>((resolve, reject) => {
      pendingRpc.set(id, { resolve, reject })
      try {
        if (transfer && transfer.length > 0) {
          worker.postMessage({ ...payload, id }, transfer)
        } else {
          worker.postMessage({ ...payload, id })
        }
      } catch (err) {
        pendingRpc.delete(id)
        reject(err instanceof Error ? err : new Error('Failed to post message to OPFS worker.'))
      }
    })
  }

  let initialOffset = 0
  try {
    initialOffset = await rpc({
      op: 'open',
      dirName: OPFS_DIR_NAME,
      filename,
      mode,
      expectedOffset,
    })
    workerSyncSupported = true
  } catch (err) {
    worker.terminate()
    const msg = err instanceof Error ? err.message : ''
    if (msg.includes('createSyncAccessHandle')) {
      workerSyncSupported = false
    }
    throw err
  }

  async function drainInFlight(maxRemaining = 0): Promise<void> {
    while (inFlightWrites.size > maxRemaining) {
      const next = inFlightWrites.values().next().value as Promise<void> | undefined
      if (!next) break
      await next
    }
    if (workerFailed) throw workerFailed
  }

  async function dispatchWrite(buffer: ArrayBuffer, offset?: number): Promise<void> {
    if (inFlightWrites.size >= WORKER_MAX_IN_FLIGHT) {
      await drainInFlight(WORKER_MAX_IN_FLIGHT - 1)
    }
    const promise = rpc({ op: 'write', chunk: buffer, offset }, [buffer])
      .then(() => undefined)
      .catch((err: unknown) => {
        workerFailed = err instanceof Error ? err : new Error('OPFS write failed.')
        throw workerFailed
      })
    inFlightWrites.add(promise)
    void promise.finally(() => inFlightWrites.delete(promise))
  }

  async function flushSeqPending(): Promise<void> {
    if (seqPendingBytes === 0) return
    let buffer: ArrayBuffer
    if (seqPending.length === 1 && seqPending[0].byteOffset === 0 && seqPending[0].byteLength === seqPending[0].buffer.byteLength) {
      buffer = seqPending[0].buffer as ArrayBuffer
    } else {
      const merged = new Uint8Array(seqPendingBytes)
      let pos = 0
      for (const part of seqPending) {
        merged.set(part, pos)
        pos += part.byteLength
      }
      buffer = merged.buffer
    }
    seqPending = []
    seqPendingBytes = 0
    await dispatchWrite(buffer)
  }

  const writer: OpfsTransferWriter = {
    usesWorkerSyncHandle: true,
    async write(chunk: ArrayBuffer) {
      if (closed) return
      if (workerFailed) throw workerFailed
      seqPending.push(new Uint8Array(chunk))
      seqPendingBytes += chunk.byteLength
      if (seqPendingBytes >= WORKER_WRITE_BATCH_BYTES) {
        await flushSeqPending()
      }
    },
    async writeAt(chunk: ArrayBuffer, offset: number) {
      if (closed) return
      if (workerFailed) throw workerFailed
      if (seqPendingBytes > 0) await flushSeqPending()
      await dispatchWrite(chunk, offset)
    },
    async pause(truncateTo?: number) {
      if (closed) return writtenBytes
      closed = true
      try {
        await flushSeqPending()
        await drainInFlight(0)
        writtenBytes = await rpc({ op: 'pause', truncateTo })
      } catch {
        // Ignore close errors if browser already interrupted the worker.
      } finally {
        worker.terminate()
      }
      return writtenBytes
    },
    async finish() {
      if (closed) throw new Error('Transfer writer is already closed.')
      closed = true
      try {
        await flushSeqPending()
        await drainInFlight(0)
        await rpc({ op: 'finish' })
      } finally {
        worker.terminate()
      }
      const dir = await getTransfersDir()
      const handle = await dir.getFileHandle(filename, { create: false })
      const rawFile = await handle.getFile()
      return new File([rawFile], originalName, {
        type: contentType || 'application/octet-stream',
        lastModified: Date.now(),
      })
    },
    async abort() {
      if (!closed) {
        closed = true
        seqPending = []
        seqPendingBytes = 0
        try {
          await Promise.allSettled(Array.from(inFlightWrites))
          await rpc({ op: 'abort' })
        } catch {
          // Best-effort cleanup in worker; also remove on main thread below.
        } finally {
          worker.terminate()
        }
      }
      try {
        const dir = await getTransfersDir()
        await dir.removeEntry(filename)
      } catch {
        // Ignore missing entry cleanup.
      }
    },
  }

  return { writer, offset: initialOffset }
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
    usesWorkerSyncHandle: false,
    async write(chunk: ArrayBuffer) {
      if (closed) return
      pending.push(new Uint8Array(chunk))
      pendingBytes += chunk.byteLength
      if (pendingBytes >= WRITE_BATCH_BYTES) {
        await flush()
      }
    },
    async writeAt(chunk: ArrayBuffer, offset: number) {
      if (closed) return
      if (pendingBytes > 0) await flush()
      await writable.write({ type: 'write', position: offset, data: chunk })
      const end = offset + chunk.byteLength
      if (end > writtenBytes) writtenBytes = end
    },
    async pause(truncateTo?: number) {
      if (closed) return writtenBytes
      try {
        await flush()
        if (typeof truncateTo === 'number' && truncateTo >= 0 && truncateTo < writtenBytes) {
          await writable.truncate(truncateTo)
          writtenBytes = truncateTo
        }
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
 * Opens a fresh OPFS-backed streaming writer. Prefers a Dedicated Worker with
 * FileSystemSyncAccessHandle for 2-4x faster off-main-thread disk I/O (and Safari
 * support), falling back seamlessly to FileSystemWritableFileStream when unavailable.
 */
export async function openOpfsTransferWriter(
  transferKey: string,
  originalName: string,
  contentType: string,
): Promise<OpfsTransferWriter> {
  const filename = safeOpfsFilename(transferKey)
  if (canAttemptWorkerSync()) {
    try {
      const { writer } = await openWorkerSyncWriter(filename, 'create', 0, originalName, contentType)
      return writer
    } catch {
      // Fall back to main-thread createWritable if Worker/SyncAccessHandle is unavailable.
    }
  }
  if (!isCreateWritableSupported()) {
    throw new Error('OPFS streaming is unavailable in this browser.')
  }
  const dir = await getTransfersDir()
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
  const filename = safeOpfsFilename(transferKey)
  if (canAttemptWorkerSync()) {
    try {
      return await openWorkerSyncWriter(filename, 'resume', expectedOffset, originalName, contentType)
    } catch (err) {
      const msg = err instanceof Error ? err.message : ''
      if (msg === 'empty_resume_file' || msg.includes('NotFoundError')) return null
      // Fall back to main-thread createWritable if Worker/SyncAccessHandle failed.
    }
  }
  if (!isCreateWritableSupported()) return null
  try {
    const dir = await getTransfersDir()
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
