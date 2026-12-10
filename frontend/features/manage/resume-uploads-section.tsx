'use client'

import { useRef, useState, type ChangeEvent } from 'react'
import { Alert, ErrorAlert } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { useApi } from '@/lib/api/api-context'
import type { Upload } from '@/lib/api/types'
import { formatBytes, formatDateTime, formatPercent } from '@/lib/format'
import { sendRemainingBytes } from '@/features/uploads/upload-engine'

interface ResumeUploadsSectionProps {
  shareId: string
  managementKey: string
  uploads: Upload[]
  onChanged: () => void
}

interface ResumeState {
  offset: number
  busy: boolean
  error?: unknown
  mismatch?: string
}

export function ResumeUploadsSection({ shareId, managementKey, uploads, onChanged }: ResumeUploadsSectionProps) {
  const { api } = useApi()
  const inputRef = useRef<HTMLInputElement>(null)
  const targetRef = useRef<Upload | null>(null)
  const [states, setStates] = useState<Record<string, ResumeState>>({})

  const openUploads = uploads.filter((upload) => upload.status === 'in_progress')

  function update(uploadId: string, changes: Partial<ResumeState>) {
    setStates((current) => {
      const previous: ResumeState = current[uploadId] ?? { offset: 0, busy: false }
      return { ...current, [uploadId]: { ...previous, ...changes } }
    })
  }

  function chooseFile(upload: Upload) {
    targetRef.current = upload
    inputRef.current?.click()
  }

  async function handleFile(event: ChangeEvent<HTMLInputElement>) {
    const file = event.currentTarget.files?.[0]
    event.currentTarget.value = ''
    const upload = targetRef.current
    targetRef.current = null
    if (!file || !upload) return

    /* Name and size are preliminary checks only. The server offset decides where to resume. */
    if (file.name !== upload.name || file.size !== upload.size) {
      update(upload.id, {
        mismatch: `This file does not match. Choose ${upload.name} (${formatBytes(upload.size)}).`,
      })
      return
    }

    update(upload.id, { busy: true, error: undefined, mismatch: undefined })
    try {
      const { upload: current } = await api.getUpload(upload.id, managementKey)
      update(upload.id, { offset: current.offset })
      await sendRemainingBytes({
        api,
        token: managementKey,
        upload: current,
        file,
        onProgress: (offset) => update(upload.id, { offset }),
      })
      await api.completeUpload(upload.id, managementKey)
      update(upload.id, { busy: false })
      onChanged()
    } catch (error) {
      update(upload.id, { busy: false, error })
      onChanged()
    }
  }

  async function abort(upload: Upload) {
    update(upload.id, { busy: true, error: undefined })
    try {
      await api.abortUpload(upload.id, managementKey)
      update(upload.id, { busy: false })
      onChanged()
    } catch (error) {
      update(upload.id, { busy: false, error })
    }
  }

  return (
    <div className="flex flex-col gap-4">
      <p className="text-sm leading-relaxed text-muted-foreground">
        Choose the original file to continue from the saved position.
      </p>

      <input
        ref={inputRef}
        type="file"
        tabIndex={-1}
        aria-hidden
        className="sr-only"
        onChange={handleFile}
        data-share-id={shareId}
      />

      {openUploads.length === 0 ? (
        <p className="text-sm text-muted-foreground">No uploads are waiting to resume.</p>
      ) : (
        <ul className="flex flex-col gap-3" aria-label="Unfinished uploads">
          {openUploads.map((upload) => {
            const state = states[upload.id]
            const offset = state?.offset ?? upload.offset
            return (
              <li key={upload.id} className="flex flex-col gap-3 rounded-lg border border-border bg-surface p-4">
                <div className="min-w-0">
                  <p className="truncate font-medium text-foreground" title={upload.name}>
                    {upload.name}
                  </p>
                  <p className="text-sm text-muted-foreground">
                    {formatBytes(offset)} of {formatBytes(upload.size)} saved ({formatPercent(offset, upload.size)}%)
                    {upload.deadline ? ` · window closes ${formatDateTime(upload.deadline)}` : ''}
                  </p>
                </div>
                <progress
                  value={offset}
                  max={upload.size}
                  aria-label={`Saved progress for ${upload.name}`}
                  className="h-2 w-full accent-primary"
                />
                {state?.mismatch ? <Alert tone="danger">{state.mismatch}</Alert> : null}
                {state?.error ? <ErrorAlert error={state.error} /> : null}
                <div className="flex flex-wrap gap-2">
                  <Button
                    size="lg"
                    className="h-11 px-4"
                    onClick={() => chooseFile(upload)}
                    disabled={state?.busy}
                    aria-label={`Choose file to resume ${upload.name}`}
                  >
                    {state?.busy ? 'Working…' : 'Choose file to resume'}
                  </Button>
                  <Button
                    variant="ghost"
                    size="lg"
                    className="h-11 px-4"
                    onClick={() => void abort(upload)}
                    disabled={state?.busy}
                    aria-label={`Abort upload of ${upload.name}`}
                  >
                    Abort upload
                  </Button>
                </div>
              </li>
            )
          })}
        </ul>
      )}
    </div>
  )
}
