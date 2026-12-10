'use client'

import { useRef, useState, type ChangeEvent, type DragEvent } from 'react'
import { FileUp } from 'lucide-react'
import { Alert } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import {
  MAX_RECOVERY_FILE_BYTES,
  type ManagementRecoveryFile,
  parseRecoveryFile,
  RECOVERY_FILE_EXTENSION,
  RecoveryFileError,
} from '@/lib/auth/recovery-file'

interface KeyEntryFormProps {
  lockedShareId?: string
  onSubmit: (recovery: ManagementRecoveryFile) => void
}

export function KeyEntryForm({ lockedShareId, onSubmit }: KeyEntryFormProps) {
  const [importError, setImportError] = useState<string | null>(null)
  const [importing, setImporting] = useState(false)
  const [dragging, setDragging] = useState(false)
  const fileInputRef = useRef<HTMLInputElement>(null)

  async function importRecoveryFile(file: File) {
    setImportError(null)
    if (!file.name.toLowerCase().endsWith(RECOVERY_FILE_EXTENSION)) {
      setImportError(`Choose a ${RECOVERY_FILE_EXTENSION} recovery file.`)
      return
    }
    if (file.size > MAX_RECOVERY_FILE_BYTES) {
      setImportError('This recovery file is too large.')
      return
    }

    setImporting(true)
    try {
      const recovery = await parseRecoveryFile(await file.text())
      if (lockedShareId && recovery.share_id !== lockedShareId) {
        setImportError('This recovery file belongs to a different share.')
        return
      }
      onSubmit(recovery)
    } catch (error) {
      setImportError(
        error instanceof RecoveryFileError ? error.message : 'The recovery file could not be read.',
      )
    } finally {
      setImporting(false)
    }
  }

  function handleFileChange(event: ChangeEvent<HTMLInputElement>) {
    const file = event.currentTarget.files?.[0]
    event.currentTarget.value = ''
    if (file) void importRecoveryFile(file)
  }

  function handleDrop(event: DragEvent<HTMLDivElement>) {
    event.preventDefault()
    setDragging(false)
    const files = Array.from(event.dataTransfer.files)
    if (files.length !== 1) {
      setImportError('Drop one recovery file at a time.')
      return
    }
    void importRecoveryFile(files[0])
  }

  return (
    <div className="mx-auto w-full max-w-sm">
      <div
        className={`flex min-h-64 flex-col items-center justify-center gap-4 rounded-3xl bg-background p-6 neu-raised ${dragging ? 'ring-2 ring-ring' : ''}`}
        onDragOver={(event) => {
          event.preventDefault()
          setDragging(true)
        }}
        onDragLeave={(event) => {
          if (!event.currentTarget.contains(event.relatedTarget as Node | null)) setDragging(false)
        }}
        onDrop={handleDrop}
      >
        <input
          ref={fileInputRef}
          id="manage-recovery-file"
          type="file"
          accept={RECOVERY_FILE_EXTENSION}
          onChange={handleFileChange}
          disabled={importing}
          className="hidden"
          tabIndex={-1}
          aria-hidden="true"
        />
        <Button
          type="button"
          variant="ghost"
          size="icon-lg"
          className="size-20 rounded-full bg-background neu-raised active:neu-pressed"
          onClick={() => fileInputRef.current?.click()}
          aria-controls="manage-recovery-file"
          aria-label="Choose recovery file"
          title="Choose recovery file"
          disabled={importing}
        >
          <FileUp className="size-8" aria-hidden />
        </Button>
        <p className="text-sm text-muted-foreground" aria-live="polite">
          {importing ? 'Checking recovery file…' : dragging ? 'Drop to open share' : 'Drop a recovery file'}
        </p>
        {importError ? (
          <Alert tone="danger" role="alert">
            {importError}
          </Alert>
        ) : null}
      </div>
    </div>
  )
}
