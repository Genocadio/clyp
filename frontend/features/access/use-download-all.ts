'use client'

import { useCallback, useEffect, useRef, useState } from 'react'
import { useApi } from '@/lib/api/api-context'
import { isAbortError } from '@/lib/api/client'
import type { Item } from '@/lib/api/types'
import { isEncryptedShareBytes, openShareBlob } from '@/lib/share-e2ee'
import { useWakeLock } from '@/lib/use-wake-lock'
import { MAX_SHARE_BYTES } from '@/lib/validation'
import { buildZip } from '@/lib/zip'

/**
 * Every file is held in memory until the ZIP is saved, so bundles stop at the
 * link-share size limit. Larger sets are downloaded one file at a time.
 */
export const MAX_ZIP_BYTES = MAX_SHARE_BYTES

/**
 * "Download all" claims and downloads every file one at a time, bundles them
 * into one ZIP, and only completes the leases after the ZIP was handed to the
 * browser. Each file is still its own logical download on the server, so the
 * share's download limit and accounting are unchanged; if any claim fails, or
 * the download is cancelled or the page is left before the ZIP is handed to the
 * browser, the leases already held are released and nothing is recorded.
 */
export type DownloadAllPhase = 'idle' | 'receiving' | 'zipping' | 'saving' | 'completing' | 'finished' | 'cancelled' | 'failed'

export interface DownloadAllState {
  phase: DownloadAllPhase
  received: number
  total: number
  currentName?: string
  notice?: string
  error?: unknown
}

interface HeldLease {
  id: string
  size: number
}

export function zipFileName(now = new Date()): string {
  const pad = (value: number) => String(value).padStart(2, '0')
  return `clyp-${now.getFullYear()}-${pad(now.getMonth() + 1)}-${pad(now.getDate())}.zip`
}

export function useDownloadAll(items: Item[], token: string, shareKey?: string) {
  const { api } = useApi()
  const files = items.filter((item) => item.kind === 'file')
  const total = files.reduce((sum, item) => sum + item.size, 0)
  const [state, setState] = useState<DownloadAllState>({ phase: 'idle', received: 0, total })
  const controllerRef = useRef<AbortController | null>(null)
  const leasesRef = useRef<HeldLease[]>([])
  const mountedRef = useRef(true)
  const tooLarge = total > MAX_ZIP_BYTES

  useWakeLock(state.phase === 'receiving' || state.phase === 'zipping' || state.phase === 'saving')

  const releaseAll = useCallback(async () => {
    const leases = leasesRef.current
    leasesRef.current = []
    await Promise.all(leases.map((lease) => api.releaseLease(lease.id, token).catch(() => undefined)))
  }, [api, token])

  // Leaving the page mid-download must not keep the share's download slots reserved.
  // start() checks mountedRef before saving, so a released bundle is never saved.
  useEffect(() => {
    mountedRef.current = true
    return () => {
      mountedRef.current = false
      controllerRef.current?.abort()
      void releaseAll()
    }
  }, [releaseAll])

  const start = useCallback(async () => {
    if (files.length === 0 || tooLarge) return
    const controller = new AbortController()
    controllerRef.current = controller
    leasesRef.current = []
    setState({ phase: 'receiving', received: 0, total })
    const blobs: Array<{ name: string; data: Blob; modified: Date }> = []
    let done = 0
    try {
      for (const item of files) {
        setState((current) => ({ ...current, currentName: item.name }))
        const claim = await api.claimDownload(item.id, token)
        leasesRef.current.push({ id: claim.lease.id, size: item.size })
        const response = await api.openDownload(claim.download_url, token, undefined, controller.signal)
        const parts: Uint8Array[] = []
        let received = 0
        const reader = response.body?.getReader()
        if (reader) {
          for (;;) {
            const { done: finished, value } = await reader.read()
            if (finished) break
            parts.push(value)
            received += value.byteLength
            setState((current) => ({ ...current, received: done + received }))
          }
        } else {
          const bytes = new Uint8Array(await response.arrayBuffer())
          parts.push(bytes)
          received = bytes.byteLength
        }
        if (received !== item.size) throw new Error(`The connection ended before ${item.name} finished.`)
        done += received
        const created = Date.parse(item.created_at)
        const rawBlob = new Blob(parts as BlobPart[], { type: item.content_type })
        const head = new Uint8Array(await rawBlob.slice(0, 8).arrayBuffer())
        if (isEncryptedShareBytes(head)) {
          const opened = await openShareBlob(rawBlob, shareKey)
          blobs.push({
            name: opened.name,
            data: opened.blob,
            modified: Number.isNaN(created) ? new Date() : new Date(created),
          })
        } else {
          blobs.push({
            name: item.name,
            data: rawBlob,
            modified: Number.isNaN(created) ? new Date() : new Date(created),
          })
        }
      }

      setState((current) => ({ ...current, phase: 'zipping', received: total, currentName: undefined }))
      const zip = await buildZip(blobs)

      // The page was left or the download cancelled while the ZIP was built:
      // the leases were released, so the ZIP must not be saved.
      if (!mountedRef.current || controller.signal.aborted) throw new DOMException('Download cancelled.', 'AbortError')

      // The save picker is not used here: it needs a click from the last few
      // seconds, and the ZIP is ready long after the click that started it.
      setState((current) => ({ ...current, phase: 'saving' }))
      const leases = leasesRef.current
      leasesRef.current = []
      const url = URL.createObjectURL(zip)
      const anchor = document.createElement('a')
      anchor.href = url
      anchor.download = zipFileName()
      anchor.click()
      window.setTimeout(() => URL.revokeObjectURL(url), 60_000)

      setState((current) => ({ ...current, phase: 'completing' }))
      const results = await Promise.allSettled(leases.map((lease) => api.completeLease(lease.id, token, lease.size)))
      const failed = results.find((result) => result.status === 'rejected')
      setState((current) => ({
        ...current,
        phase: 'finished',
        notice: failed ? 'The ZIP was saved, but some downloads could not be recorded.' : undefined,
      }))
    } catch (error) {
      await releaseAll()
      if (isAbortError(error)) {
        setState({ phase: 'cancelled', received: 0, total, notice: 'Download cancelled. Nothing was recorded.' })
        return
      }
      setState({ phase: 'failed', received: 0, total, error })
    } finally {
      if (controllerRef.current === controller) controllerRef.current = null
    }
  }, [api, files, releaseAll, shareKey, token, total, tooLarge])

  const cancel = useCallback(() => {
    controllerRef.current?.abort()
  }, [])

  return { state, start, cancel, fileCount: files.length, tooLarge }
}
