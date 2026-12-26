'use client'

import { useCallback, useEffect, useRef, useState } from 'react'
import { useApi } from '@/lib/api/api-context'
import { ApiError, isAbortError } from '@/lib/api/client'
import type { Item } from '@/lib/api/types'
import {
  isOpfsWritableSupported,
  openOpfsTransferWriter,
  removeOpfsTransfer,
  type OpfsTransferWriter,
} from '@/lib/session/opfs-stream'
import {
  createShareDecryptor,
  isEncryptedShareBytes,
  isEncryptedShareText,
  openShareText,
  type ShareDecryptStream,
} from '@/lib/share-e2ee'
import { useWakeLock } from '@/lib/use-wake-lock'

/**
 * Download phases are separate on purpose. "received" means every byte arrived;
 * "finished" means the browser accepted the save and Clyp recorded the download.
 * Neither implies the file is permanently kept on the device.
 */
export type DownloadPhase =
  | 'idle'
  | 'claiming'
  | 'receiving'
  | 'interrupted'
  | 'received'
  | 'saving'
  | 'completing'
  | 'completion_failed'
  | 'finished'
  | 'cancelled'
  | 'failed'

export type SaveMethod = 'confirmed' | 'handed_to_browser'

export interface DownloadState {
  phase: DownloadPhase
  received: number
  total: number
  preview?: string
  /** Original filename restored after client-side E2EE decryption. */
  decryptedName?: string
  saveMethod?: SaveMethod
  notice?: string
  error?: unknown
}

interface SaveWritable {
  write(data: Blob): Promise<void>
  close(): Promise<void>
}

type SaveFilePicker = (options: { suggestedName: string }) => Promise<{
  createWritable(): Promise<SaveWritable>
}>

/** Lease errors mean the server no longer honours this download, so partial bytes must be discarded. */
const LEASE_TERMINAL_CODES = new Set(['lease_expired', 'lease_closed', 'lease_not_found'])
/** Stream files >= 4 MiB through OPFS when supported so 1 GB+ E2EE downloads stay low-RAM. */
const OPFS_DOWNLOAD_THRESHOLD_BYTES = 4 * 1024 * 1024

interface StreamBufferState {
  mode: 'detecting' | 'plain' | 'encrypted'
  probe: Uint8Array
  decryptor: ShareDecryptStream | null
  opfsKey: string | null
  opfsWriter: OpfsTransferWriter | null
  parts: Uint8Array[]
}

function createEmptyStreamState(): StreamBufferState {
  return {
    mode: 'detecting',
    probe: new Uint8Array(0),
    decryptor: null,
    opfsKey: null,
    opfsWriter: null,
    parts: [],
  }
}

export function useDownload(item: Item, token: string, shareKey?: string) {
  const { api } = useApi()
  const [state, setState] = useState<DownloadState>({ phase: 'idle', received: 0, total: item.size })
  const leaseRef = useRef<{ id: string; downloadUrl: string } | null>(null)
  const streamRef = useRef<StreamBufferState>(createEmptyStreamState())
  const receivedRef = useRef(0)
  const blobRef = useRef<Blob | null>(null)
  const activeOpfsKeyRef = useRef<string | null>(null)
  const decryptedNameRef = useRef<string | undefined>(undefined)
  const controllerRef = useRef<AbortController | null>(null)

  useWakeLock(state.phase === 'claiming' || state.phase === 'receiving' || state.phase === 'saving')

  const update = useCallback((changes: Partial<DownloadState>) => {
    setState((previous) => ({ ...previous, ...changes }))
  }, [])

  const discardBytes = useCallback((deferOpfsCleanup = false) => {
    const current = streamRef.current
    streamRef.current = createEmptyStreamState()
    if (current.opfsWriter) {
      void current.opfsWriter.abort()
    }
    const keyToRemove = activeOpfsKeyRef.current ?? current.opfsKey
    activeOpfsKeyRef.current = null
    if (keyToRemove) {
      if (deferOpfsCleanup) {
        window.setTimeout(() => void removeOpfsTransfer(keyToRemove), 60_000)
      } else {
        void removeOpfsTransfer(keyToRemove)
      }
    }
    receivedRef.current = 0
    blobRef.current = null
    decryptedNameRef.current = undefined
  }, [])

  useEffect(() => {
    return () => {
      controllerRef.current?.abort()
      discardBytes(false)
    }
  }, [discardBytes])

  const writePlainChunk = useCallback(async (buf: StreamBufferState, chunk: Uint8Array) => {
    if (chunk.byteLength === 0) return
    if (buf.opfsWriter) {
      const copy = chunk.byteOffset === 0 && chunk.byteLength === chunk.buffer.byteLength
        ? (chunk.buffer as ArrayBuffer)
        : (chunk.slice().buffer as ArrayBuffer)
      await buf.opfsWriter.write(copy)
      return
    }
    buf.parts.push(chunk)
  }, [])

  const openOpfsIfEligible = useCallback(
    async (buf: StreamBufferState, name: string, contentType: string) => {
      if (buf.opfsWriter || item.kind === 'text') return
      if (item.size < OPFS_DOWNLOAD_THRESHOLD_BYTES || !isOpfsWritableSupported()) return
      try {
        const key = `dl_${item.id}_${Date.now()}_${Math.random().toString(36).slice(2, 8)}`
        buf.opfsWriter = await openOpfsTransferWriter(key, name, contentType)
        buf.opfsKey = key
      } catch {
        // Fall back to in-memory Blob if OPFS quota/write is unavailable.
      }
    },
    [item.id, item.kind, item.size],
  )

  const feedChunk = useCallback(
    async (buf: StreamBufferState, chunk: Uint8Array) => {
      if (item.kind === 'text') {
        buf.mode = 'plain'
        buf.parts.push(chunk)
        return
      }

      if (buf.mode === 'detecting') {
        const merged = new Uint8Array(buf.probe.byteLength + chunk.byteLength)
        merged.set(buf.probe, 0)
        merged.set(chunk, buf.probe.byteLength)
        buf.probe = merged
        if (buf.probe.byteLength < 8 && receivedRef.current < item.size) return

        const initial = buf.probe
        buf.probe = new Uint8Array(0)
        if (isEncryptedShareBytes(initial)) {
          buf.mode = 'encrypted'
          buf.decryptor = createShareDecryptor(shareKey, item.size)
          await openOpfsIfEligible(buf, item.name, 'application/octet-stream')
          const meta = await buf.decryptor.push(initial, (plain) => writePlainChunk(buf, plain))
          if (meta && decryptedNameRef.current !== meta.name) {
            decryptedNameRef.current = meta.name
            update({ decryptedName: meta.name })
          }
        } else {
          buf.mode = 'plain'
          await openOpfsIfEligible(buf, item.name, item.content_type)
          await writePlainChunk(buf, initial)
        }
        return
      }

      if (buf.mode === 'encrypted' && buf.decryptor) {
        const meta = await buf.decryptor.push(chunk, (plain) => writePlainChunk(buf, plain))
        if (meta && decryptedNameRef.current !== meta.name) {
          decryptedNameRef.current = meta.name
          update({ decryptedName: meta.name })
        }
        return
      }

      await writePlainChunk(buf, chunk)
    },
    [item.content_type, item.kind, item.name, item.size, openOpfsIfEligible, shareKey, update, writePlainChunk],
  )

  const receive = useCallback(
    async (lease: { id: string; downloadUrl: string }, signal: AbortSignal) => {
      const resumeFrom = receivedRef.current
      update({ phase: 'receiving', received: resumeFrom })

      const response = await api.openDownload(lease.downloadUrl, token, resumeFrom > 0 ? resumeFrom : undefined, signal)
      if (resumeFrom > 0 && response.status !== 206) discardBytes(false)

      const buf = streamRef.current
      const reader = response.body?.getReader()
      if (reader) {
        for (;;) {
          const { done, value } = await reader.read()
          if (done) break
          receivedRef.current += value.byteLength
          await feedChunk(buf, value)
          update({ received: receivedRef.current })
        }
      } else {
        const bytes = new Uint8Array(await response.arrayBuffer())
        receivedRef.current += bytes.byteLength
        await feedChunk(buf, bytes)
        update({ received: receivedRef.current })
      }

      if (receivedRef.current !== item.size) {
        update({ phase: 'interrupted', received: receivedRef.current, notice: 'The connection ended before the file finished.' })
        return
      }

      // Handle very small (< 8 byte) files that stayed in probe until EOF.
      if (buf.mode === 'detecting') {
        buf.mode = 'plain'
        if (buf.probe.byteLength > 0) {
          await writePlainChunk(buf, buf.probe)
          buf.probe = new Uint8Array(0)
        }
      }

      let blob: Blob
      let preview: string | undefined
      let decryptedName: string | undefined

      if (item.kind === 'text') {
        const rawBlob = new Blob(buf.parts as BlobPart[], { type: item.content_type })
        const text = await rawBlob.text()
        if (isEncryptedShareText(text)) {
          const opened = await openShareText(text, shareKey)
          decryptedName = opened.name
          preview = opened.text
          blob = new Blob([opened.text], { type: 'text/plain;charset=utf-8' })
        } else {
          preview = text
          blob = rawBlob
        }
      } else if (buf.mode === 'encrypted' && buf.decryptor) {
        const meta = await buf.decryptor.finish()
        decryptedName = meta.name
        if (buf.opfsWriter) {
          const rawFile = await buf.opfsWriter.finish()
          buf.opfsWriter = null
          activeOpfsKeyRef.current = buf.opfsKey
          buf.opfsKey = null
          blob = new File([rawFile], meta.name, { type: meta.contentType, lastModified: Date.now() })
        } else {
          blob = new Blob(buf.parts as BlobPart[], { type: meta.contentType })
        }
      } else if (buf.opfsWriter) {
        blob = await buf.opfsWriter.finish()
        buf.opfsWriter = null
        activeOpfsKeyRef.current = buf.opfsKey
        buf.opfsKey = null
      } else {
        blob = new Blob(buf.parts as BlobPart[], { type: item.content_type })
      }

      buf.parts = []
      blobRef.current = blob
      decryptedNameRef.current = decryptedName
      update({ phase: 'received', received: item.size, preview, decryptedName })
    },
    [api, discardBytes, feedChunk, item.content_type, item.kind, item.size, shareKey, token, update, writePlainChunk],
  )

  const start = useCallback(async () => {
    const controller = new AbortController()
    controllerRef.current = controller
    update({ phase: 'claiming', error: undefined, notice: undefined })
    try {
      const claim = await api.claimDownload(item.id, token)
      if (leaseRef.current?.id !== claim.lease.id) discardBytes(false)
      leaseRef.current = { id: claim.lease.id, downloadUrl: claim.download_url }
      await receive(leaseRef.current, controller.signal)
    } catch (error) {
      if (isAbortError(error)) return
      if (error instanceof ApiError && LEASE_TERMINAL_CODES.has(error.code)) {
        leaseRef.current = null
        discardBytes(false)
        update({ phase: 'failed', received: 0, error })
        return
      }
      if (error instanceof Error && error.name === 'ShareE2eeError') {
        const lease = leaseRef.current
        leaseRef.current = null
        discardBytes(false)
        update({ phase: 'failed', received: 0, error })
        if (lease) await api.releaseLease(lease.id, token).catch(() => undefined)
        return
      }
      update({ phase: 'interrupted', received: receivedRef.current, error })
    } finally {
      controllerRef.current = null
    }
  }, [api, discardBytes, item.id, receive, token, update])

  const complete = useCallback(
    async (leaseId: string, method: SaveMethod) => {
      update({ phase: 'completing', saveMethod: method })
      try {
        await api.completeLease(leaseId, token, item.size)
      } catch (error) {
        if (!(error instanceof ApiError && error.code === 'lease_closed')) {
          update({ phase: 'completion_failed', error })
          return
        }
      }
      leaseRef.current = null
      discardBytes(method === 'handed_to_browser')
      update({ phase: 'finished', saveMethod: method, preview: undefined })
    },
    [api, discardBytes, item.size, token, update],
  )

  const save = useCallback(async () => {
    const blob = blobRef.current
    const lease = leaseRef.current
    if (!blob || !lease) return

    update({ phase: 'saving', error: undefined, notice: undefined })
    let method: SaveMethod
    const suggestedName = decryptedNameRef.current ?? item.name
    try {
      const picker = (window as Window & { showSaveFilePicker?: SaveFilePicker }).showSaveFilePicker
      if (picker) {
        const handle = await picker({ suggestedName })
        const writable = await handle.createWritable()
        await writable.write(blob)
        await writable.close()
        method = 'confirmed'
      } else {
        const url = URL.createObjectURL(blob)
        const anchor = document.createElement('a')
        anchor.href = url
        anchor.download = suggestedName
        anchor.click()
        window.setTimeout(() => URL.revokeObjectURL(url), 60_000)
        method = 'handed_to_browser'
      }
    } catch (error) {
      const cancelled = isAbortError(error)
      update({
        phase: 'received',
        error: cancelled ? undefined : error,
        notice: cancelled
          ? 'Save was cancelled. The file is still ready to save.'
          : 'The file could not be saved. Try again or choose another location.',
      })
      return
    }

    await complete(lease.id, method)
  }, [complete, item.name, update])

  const cancel = useCallback(async () => {
    controllerRef.current?.abort()
    const lease = leaseRef.current
    leaseRef.current = null
    discardBytes(false)
    update({ phase: 'cancelled', received: 0, preview: undefined, notice: 'Download cancelled. Nothing was recorded.' })
    if (lease) await api.releaseLease(lease.id, token).catch(() => undefined)
  }, [api, discardBytes, token, update])

  const retryCompletion = useCallback(() => {
    const lease = leaseRef.current
    if (lease) void complete(lease.id, state.saveMethod ?? 'handed_to_browser')
  }, [complete, state.saveMethod])

  return { state, start, save, cancel, retryCompletion }
}
