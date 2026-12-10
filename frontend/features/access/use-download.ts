'use client'

import { useCallback, useRef, useState } from 'react'
import { useApi } from '@/lib/api/api-context'
import { ApiError, isAbortError } from '@/lib/api/client'
import type { Item } from '@/lib/api/types'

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

export function useDownload(item: Item, token: string) {
  const { api } = useApi()
  const [state, setState] = useState<DownloadState>({ phase: 'idle', received: 0, total: item.size })
  const leaseRef = useRef<{ id: string; downloadUrl: string } | null>(null)
  const partsRef = useRef<Uint8Array[]>([])
  const receivedRef = useRef(0)
  const blobRef = useRef<Blob | null>(null)
  const controllerRef = useRef<AbortController | null>(null)

  const update = useCallback((changes: Partial<DownloadState>) => {
    setState((previous) => ({ ...previous, ...changes }))
  }, [])

  const discardBytes = useCallback(() => {
    partsRef.current = []
    receivedRef.current = 0
    blobRef.current = null
  }, [])

  const receive = useCallback(
    async (lease: { id: string; downloadUrl: string }, signal: AbortSignal) => {
      const resumeFrom = receivedRef.current
      update({ phase: 'receiving', received: resumeFrom })

      const response = await api.openDownload(lease.downloadUrl, token, resumeFrom > 0 ? resumeFrom : undefined, signal)
      if (resumeFrom > 0 && response.status !== 206) discardBytes()

      const reader = response.body?.getReader()
      if (reader) {
        for (;;) {
          const { done, value } = await reader.read()
          if (done) break
          partsRef.current.push(value)
          receivedRef.current += value.byteLength
          update({ received: receivedRef.current })
        }
      } else {
        const bytes = new Uint8Array(await response.arrayBuffer())
        partsRef.current.push(bytes)
        receivedRef.current += bytes.byteLength
      }

      if (receivedRef.current !== item.size) {
        update({ phase: 'interrupted', received: receivedRef.current, notice: 'The connection ended before the file finished.' })
        return
      }

      const blob = new Blob(partsRef.current as BlobPart[], { type: item.content_type })
      blobRef.current = blob
      const preview = item.kind === 'text' ? await blob.text() : undefined
      update({ phase: 'received', received: item.size, preview })
    },
    [api, discardBytes, item.content_type, item.kind, item.size, token, update],
  )

  const start = useCallback(async () => {
    const controller = new AbortController()
    controllerRef.current = controller
    update({ phase: 'claiming', error: undefined, notice: undefined })
    try {
      const claim = await api.claimDownload(item.id, token)
      if (leaseRef.current?.id !== claim.lease.id) discardBytes()
      leaseRef.current = { id: claim.lease.id, downloadUrl: claim.download_url }
      await receive(leaseRef.current, controller.signal)
    } catch (error) {
      if (isAbortError(error)) return
      if (error instanceof ApiError && LEASE_TERMINAL_CODES.has(error.code)) {
        leaseRef.current = null
        discardBytes()
        update({ phase: 'failed', received: 0, error })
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
      discardBytes()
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
    try {
      const picker = (window as Window & { showSaveFilePicker?: SaveFilePicker }).showSaveFilePicker
      if (picker) {
        const handle = await picker({ suggestedName: item.name })
        const writable = await handle.createWritable()
        await writable.write(blob)
        await writable.close()
        method = 'confirmed'
      } else {
        const url = URL.createObjectURL(blob)
        const anchor = document.createElement('a')
        anchor.href = url
        anchor.download = item.name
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
    discardBytes()
    update({ phase: 'cancelled', received: 0, preview: undefined, notice: 'Download cancelled. Nothing was recorded.' })
    if (lease) await api.releaseLease(lease.id, token).catch(() => undefined)
  }, [api, discardBytes, token, update])

  const retryCompletion = useCallback(() => {
    const lease = leaseRef.current
    if (lease) void complete(lease.id, state.saveMethod ?? 'handed_to_browser')
  }, [complete, state.saveMethod])

  return { state, start, save, cancel, retryCompletion }
}
