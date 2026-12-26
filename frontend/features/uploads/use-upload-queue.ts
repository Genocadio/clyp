'use client'

import { useCallback, useRef, useState } from 'react'
import type { ApiClient } from '@/lib/api/client'
import type { Share } from '@/lib/api/types'
import { sha256File } from '@/lib/session/sha256'
import { createShareEncryptor, obfuscatedUploadName, type ChunkSource, type ShareEncryptor } from '@/lib/share-e2ee'
import { useWakeLock } from '@/lib/use-wake-lock'
import { MAX_PARALLEL_UPLOADS, sendRemainingBytes } from './upload-engine'

export type UploadState = 'queued' | 'creating' | 'uploading' | 'completed' | 'failed' | 'aborted'

export interface UploadEntry {
  key: string
  name: string
  size: number
  contentType: string
  file: File
  state: UploadState
  uploadId?: string
  offset: number
  error?: unknown
}

interface UseUploadQueueOptions {
  api: ApiClient
  shareId: string
  managementKey: string
  /** Optional zero-knowledge E2EE key (kept in URL #k=); seals files before upload. */
  shareKey?: string
  onShareChange: (share: Share) => void
}

function toEntry(file: File, index: number): UploadEntry {
  return {
    key: `file-${index}`,
    name: file.name,
    size: file.size,
    contentType: file.type || 'application/octet-stream',
    file,
    state: 'queued',
    offset: 0,
  }
}

/**
 * Each file is an independent upload. One failure does not roll back completed
 * files, and a failed upload resumes from the server's offset when retried.
 */
export function useUploadQueue(
  files: File[],
  { api, shareId, managementKey, shareKey, onShareChange }: UseUploadQueueOptions,
) {
  const [entries, setEntries] = useState<UploadEntry[]>(() => files.map(toEntry))
  const entriesRef = useRef(entries)
  const nextEntryIndexRef = useRef(files.length)
  const controllersRef = useRef(new Map<string, AbortController>())
  const sealedSourcesRef = useRef(new Map<string, { encryptor: ShareEncryptor; uploadName: string }>())
  const pendingKeysRef = useRef<string[]>([])
  const workersRunningRef = useRef(false)
  const queueWaitersRef = useRef<Array<() => void>>([])
  const [running, setRunning] = useState(false)

  useWakeLock(running)

  const patch = useCallback((key: string, changes: Partial<UploadEntry>) => {
    entriesRef.current = entriesRef.current.map((entry) => (entry.key === key ? { ...entry, ...changes } : entry))
    setEntries(entriesRef.current)
  }, [])

  const findEntry = useCallback((key: string) => entriesRef.current.find((entry) => entry.key === key), [])

  const transfer = useCallback(
    async (key: string) => {
      const entry = findEntry(key)
      if (!entry || entry.state === 'aborted' || entry.state === 'completed') return

      const controller = new AbortController()
      controllersRef.current.set(key, controller)
      try {
        let payload: Blob | ChunkSource = entry.file
        let encryptor: ShareEncryptor | undefined
        let uploadName = entry.name
        let uploadContentType = entry.contentType
        if (shareKey) {
          let cached = sealedSourcesRef.current.get(key)
          if (!cached) {
            patch(key, { state: 'creating', error: undefined })
            const index = Number(key.replace('file-', '')) || 0
            cached = {
              encryptor: await createShareEncryptor(entry.file, shareKey),
              uploadName: obfuscatedUploadName(index),
            }
            sealedSourcesRef.current.set(key, cached)
          }
          encryptor = cached.encryptor
          payload = cached.encryptor
          uploadName = cached.uploadName
          uploadContentType = 'application/octet-stream'
        }

        let uploadId = entry.uploadId
        if (!uploadId) {
          patch(key, { state: 'creating', error: undefined })
          const created = await api.createUpload(shareId, managementKey, {
            name: uploadName,
            size: payload.size,
            content_type: uploadContentType,
          })
          uploadId = created.upload.id
          patch(key, { uploadId })
        }

        patch(key, { state: 'uploading', error: undefined })
        const { upload } = await api.getUpload(uploadId, managementKey)
        patch(key, { offset: upload.offset })

        await sendRemainingBytes({
          api,
          token: managementKey,
          upload,
          file: payload,
          signal: controller.signal,
          onProgress: (offset) => patch(key, { offset: Math.min(offset, entry.size) }),
        })

        // The hash lets the server keep one stored copy when this share holds
        // the same file twice. A failed hash only drops dedupe for this file.
        const sha256 = encryptor
          ? await encryptor.sha256Hex().catch(() => '')
          : await sha256File(entry.file).catch(() => '')
        const completed = await api.completeUpload(uploadId, managementKey, sha256)
        sealedSourcesRef.current.delete(key)
        patch(key, { state: 'completed', offset: entry.size })
        onShareChange(completed.share)
      } catch (error) {
        if (findEntry(key)?.state === 'aborted') return
        patch(key, { state: 'failed', error })
      } finally {
        controllersRef.current.delete(key)
      }
    },
    [api, findEntry, managementKey, onShareChange, patch, shareId, shareKey],
  )

  const pumpQueue = useCallback(async () => {
    if (workersRunningRef.current) return
    workersRunningRef.current = true
    setRunning(true)
    while (pendingKeysRef.current.length > 0) {
      const batch = pendingKeysRef.current.splice(0, MAX_PARALLEL_UPLOADS)
      await Promise.all(batch.map(transfer))
    }
    workersRunningRef.current = false
    setRunning(false)
    const waiters = queueWaitersRef.current.splice(0)
    waiters.forEach((resolve) => resolve())
  }, [transfer])

  const runQueue = useCallback(
    (keys: string[]) => {
      if (keys.length === 0) return Promise.resolve()
      pendingKeysRef.current.push(...keys)
      const completed = new Promise<void>((resolve) => queueWaitersRef.current.push(resolve))
      void pumpQueue()
      return completed
    },
    [pumpQueue],
  )

  const start = useCallback(() => {
    const keys = entriesRef.current.filter((entry) => entry.state === 'queued').map((entry) => entry.key)
    return runQueue(keys)
  }, [runQueue])

  const retry = useCallback((key: string) => runQueue([key]), [runQueue])

  const addFiles = useCallback(
    (filesToAdd: File[]) => {
      const added = filesToAdd.map((file) => toEntry(file, nextEntryIndexRef.current++))
      if (added.length === 0) return Promise.resolve()
      entriesRef.current = [...entriesRef.current, ...added]
      setEntries(entriesRef.current)
      return runQueue(added.map((entry) => entry.key))
    },
    [runQueue],
  )

  const abort = useCallback(
    async (key: string) => {
      const entry = findEntry(key)
      if (!entry || entry.state === 'completed' || entry.state === 'aborted') return
      patch(key, { state: 'aborted' })
      controllersRef.current.get(key)?.abort()
      if (entry.uploadId) {
        try {
          await api.abortUpload(entry.uploadId, managementKey)
        } catch (error) {
          patch(key, { state: 'failed', error })
        }
      }
    },
    [api, findEntry, managementKey, patch],
  )

  return { entries, running, start, retry, abort, addFiles }
}
