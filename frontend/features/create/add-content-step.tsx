'use client'

import { useEffect, useRef, useState } from 'react'
import useSWR from 'swr'
import { Check, ChevronDown, ChevronUp, Download, FilePlus2, Loader2, LogOut, QrCode as QrCodeIcon, Trash2 } from 'lucide-react'
import { Alert, ErrorAlert } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { ConfirmDialog } from '@/components/ui/confirm-dialog'
import { CopyableValue } from '@/components/ui/copyable-value'
import { QrCode } from '@/components/ui/qr-code'
import { useApi } from '@/lib/api/api-context'
import type { CodeIssue, Item, Share, Upload } from '@/lib/api/types'
import {
  buildRecoveryFile,
  RECOVERY_FILE_EXTENSION,
  RECOVERY_FILE_MIME,
} from '@/lib/auth/recovery-file'
import { formatBytes, formatDateTime, formatRemainingTime } from '@/lib/format'
import { MAX_FILE_BYTES } from '@/lib/validation'
import { useUploadQueue } from '@/features/uploads/use-upload-queue'
import { UploadRow } from '@/features/uploads/upload-row'
import { ResumeUploadsSection } from '@/features/manage/resume-uploads-section'

interface NoteDraft {
  title: string
  text: string
}

type NoteState = 'none' | 'saving' | 'saved' | 'failed'

interface AddContentStepProps {
  shareId: string
  managementKey: string
  managementExpiresAt: string
  recoveryHash: string
  share: Share
  files: File[]
  note: NoteDraft | null
  sessionPersistenceError: string | null
  sessionWarning?: string | null
  onConvertedFilesUploaded?: () => Promise<void>
  codeIssue: CodeIssue | null
  codeError: unknown
  codeIssuing: boolean
  onIssueCode: () => void
  onShareChange: (share: Share) => void
  onEndSession: () => Promise<void>
}

function ShareAccessDisclosure({
  link,
  codeIssue,
  codeError,
  codeIssuing,
  onIssueCode,
}: {
  link: string
  codeIssue: CodeIssue | null
  codeError: unknown
  codeIssuing: boolean
  onIssueCode: () => void
}) {
  const [expanded, setExpanded] = useState(false)
  const [copyStatus, setCopyStatus] = useState<'copied' | 'blocked' | null>(null)
  const codeRef = useRef<HTMLElement>(null)
  const longPressTimer = useRef<number | null>(null)
  const longPressTriggered = useRef(false)
  const contextMenuHandled = useRef(false)

  function clearLongPressTimer() {
    if (longPressTimer.current !== null) {
      window.clearTimeout(longPressTimer.current)
      longPressTimer.current = null
    }
  }

  async function copyCode() {
    if (!codeIssue) return
    try {
      await navigator.clipboard.writeText(codeIssue.code)
      setCopyStatus('copied')
    } catch {
      if (codeRef.current) {
        const range = document.createRange()
        range.selectNodeContents(codeRef.current)
        const selection = window.getSelection()
        selection?.removeAllRanges()
        selection?.addRange(range)
      }
      setCopyStatus('blocked')
    }
    window.setTimeout(() => setCopyStatus(null), 1800)
  }

  useEffect(
    () => () => {
      if (longPressTimer.current !== null) window.clearTimeout(longPressTimer.current)
    },
    [],
  )

  return (
    <div className="min-w-0 flex-1">
      <Button
        type="button"
        variant="outline"
        size="lg"
        className="h-10 max-w-full gap-2 rounded-full px-4"
        aria-expanded={expanded}
        aria-label={codeIssue ? 'Share details; hold to copy access code' : 'Share details'}
        title={codeIssue ? 'Tap to show share details · Hold to copy code' : 'Show share details'}
        onPointerDown={() => {
          if (!codeIssue) return
          longPressTriggered.current = false
          contextMenuHandled.current = false
          clearLongPressTimer()
          longPressTimer.current = window.setTimeout(() => {
            longPressTriggered.current = true
          }, 600)
        }}
        onPointerUp={clearLongPressTimer}
        onPointerLeave={clearLongPressTimer}
        onPointerCancel={clearLongPressTimer}
        onContextMenu={(event) => {
          if (!codeIssue) return
          event.preventDefault()
          clearLongPressTimer()
          longPressTriggered.current = true
          contextMenuHandled.current = true
          void copyCode()
        }}
        onClick={() => {
          if (contextMenuHandled.current) {
            contextMenuHandled.current = false
            longPressTriggered.current = false
            return
          }
          if (longPressTriggered.current) {
            longPressTriggered.current = false
            void copyCode()
            return
          }
          setExpanded((current) => !current)
        }}
      >
        <QrCodeIcon aria-hidden />
        {expanded ? <ChevronDown aria-hidden /> : <ChevronUp aria-hidden />}
        <span>{copyStatus === 'copied' ? 'Copied' : copyStatus === 'blocked' ? 'Select code' : 'Share'}</span>
        {codeIssue ? <code ref={codeRef} className="font-mono">{codeIssue.code}</code> : null}
      </Button>
      <p role="status" aria-live="polite" className="sr-only">
        {copyStatus === 'copied' ? 'Access code copied.' : copyStatus === 'blocked' ? 'Copy blocked. The access code is selected.' : ''}
      </p>
      {expanded ? (
        <div className="absolute right-4 bottom-16 left-4 z-20 mx-auto flex max-w-xl flex-col items-center gap-4 rounded-3xl bg-background p-5 shadow-xl neu-raised sm:right-6 sm:left-6">
          <div className="rounded-2xl bg-qr p-3">
            <QrCode value={link} alt="QR code for the share link" size={144} />
          </div>
          <div className="w-full">
            <CopyableValue label="Link" value={link} mono={false} copyLabel="Copy link" />
          </div>
          {codeIssue ? (
            <div className="w-full">
              <CopyableValue label="Code" value={codeIssue.code} large copyLabel="Copy code" />
            </div>
          ) : null}
          {codeError ? (
            <div className="w-full">
              <ErrorAlert error={codeError} onRetry={onIssueCode} />
            </div>
          ) : null}
          {!codeIssue && !codeError ? (
            <p role="status" className="text-sm text-muted-foreground">
              {codeIssuing ? 'Preparing your code…' : 'Your code is being prepared.'}
            </p>
          ) : null}
        </div>
      ) : null}
    </div>
  )
}

export function AddContentStep({
  shareId,
  managementKey,
  managementExpiresAt,
  recoveryHash,
  share,
  files,
  note,
  sessionPersistenceError,
  sessionWarning = null,
  onConvertedFilesUploaded,
  codeIssue,
  codeError,
  codeIssuing,
  onIssueCode,
  onShareChange,
  onEndSession,
}: AddContentStepProps) {
  const { api } = useApi()
  const inputRef = useRef<HTMLInputElement>(null)
  const initialUploadsStarted = useRef(false)
  const convertedFilesCleanupStarted = useRef(false)
  const noteStarted = useRef(false)
  const [noteState, setNoteState] = useState<NoteState>(note ? 'saving' : 'none')
  const [noteError, setNoteError] = useState<unknown>(null)
  const [addError, setAddError] = useState<unknown>(null)
  const [selectedItem, setSelectedItem] = useState<Item | null>(null)
  const [deleteBusy, setDeleteBusy] = useState(false)
  const [deleteError, setDeleteError] = useState<unknown>(null)
  const [recoverySaved, setRecoverySaved] = useState(false)
  const [recoveryError, setRecoveryError] = useState<unknown>(null)
  const [endDialogOpen, setEndDialogOpen] = useState(false)
  const [endBusy, setEndBusy] = useState(false)
  const [endError, setEndError] = useState<unknown>(null)
  const [sessionRemaining, setSessionRemaining] = useState('')
  const canAdd = share.status === 'pending' || share.status === 'active'
  const expiresAt = share.expires_at ?? share.upload_deadline
  const validExpiresAt = expiresAt && Number.isFinite(Date.parse(expiresAt)) ? expiresAt : undefined

  const items = useSWR(['upload-session-items', shareId, managementKey] as const, ([, id, key]) =>
    api.listItems(id, key),
  )
  const uploads = useSWR(['upload-session-uploads', shareId, managementKey] as const, ([, id, key]) =>
    api.listUploads(id, key),
  )

  const queue = useUploadQueue(files, {
    api,
    shareId,
    managementKey,
    onShareChange: (updated) => {
      onShareChange(updated)
      void items.mutate()
    },
  })

  async function saveNote() {
    if (!note) return
    setNoteState('saving')
    setNoteError(null)
    try {
      const result = await api.addTextItem(shareId, managementKey, { name: note.title, text: note.text })
      setNoteState('saved')
      onShareChange(result.share)
      await items.mutate()
    } catch (error) {
      setNoteError(error)
      setNoteState('failed')
    }
  }

  useEffect(() => {
    if (initialUploadsStarted.current) return
    initialUploadsStarted.current = true
    if (files.length > 0) void queue.start()
    if (note && !noteStarted.current) {
      noteStarted.current = true
      void saveNote()
    }
  }, [files.length, note, queue.start])

  useEffect(() => {
    if (
      !onConvertedFilesUploaded ||
      convertedFilesCleanupStarted.current ||
      !initialUploadsStarted.current ||
      queue.entries.length === 0 ||
      queue.entries.some((entry) => entry.state !== 'completed')
    ) {
      return
    }
    convertedFilesCleanupStarted.current = true
    void onConvertedFilesUploaded()
  }, [onConvertedFilesUploaded, queue.entries])

  async function addFiles(newFiles: File[]) {
    if (newFiles.length === 0) return
    const tooLarge = newFiles.find((file) => file.size > MAX_FILE_BYTES)
    if (tooLarge) {
      setAddError(new Error(`${tooLarge.name} is over 50 MB.`))
      return
    }
    setAddError(null)
    await queue.addFiles(newFiles)
    await items.mutate()
  }

  async function deleteItem() {
    if (!selectedItem) return
    setDeleteBusy(true)
    setDeleteError(null)
    try {
      await api.deleteItem(shareId, selectedItem.id, managementKey)
      setSelectedItem(null)
      await Promise.all([items.mutate(), uploads.mutate()])
    } catch (error) {
      setDeleteError(error)
    } finally {
      setDeleteBusy(false)
    }
  }

  function saveRecoveryFile() {
    setRecoveryError(null)
    try {
      const contents = buildRecoveryFile(shareId, managementKey, managementExpiresAt, recoveryHash)
      const url = URL.createObjectURL(new Blob([contents], { type: RECOVERY_FILE_MIME }))
      const anchor = document.createElement('a')
      anchor.href = url
      anchor.download = `clyp-${shareId}${RECOVERY_FILE_EXTENSION}`
      anchor.click()
      window.setTimeout(() => URL.revokeObjectURL(url), 60_000)
      setRecoverySaved(true)
    } catch (error) {
      setRecoveryError(error)
    }
  }

  const link = typeof window === 'undefined' ? `/s/${shareId}` : new URL(`/s/${shareId}`, window.location.origin).href
  const pendingUploads: Upload[] = (uploads.data?.uploads ?? []).filter((upload) => upload.status === 'in_progress')

  useEffect(() => {
    if (!expiresAt) {
      setSessionRemaining('')
      return
    }
    const updateRemaining = () => setSessionRemaining(formatRemainingTime(expiresAt, Date.now()))
    updateRemaining()
    const timer = window.setInterval(updateRemaining, 60_000)
    return () => window.clearInterval(timer)
  }, [expiresAt])

  return (
    <div className="relative mx-auto flex min-h-0 w-full max-w-3xl flex-1 flex-col gap-4 pb-14">
      <div className="flex items-center justify-center gap-2">
        <h2 className="text-lg font-semibold">Your files</h2>
        {sessionRemaining ? (
          <time
            dateTime={validExpiresAt}
            title={validExpiresAt ? `Expires ${formatDateTime(validExpiresAt)}` : undefined}
            className="text-sm text-muted-foreground"
            aria-label={`Session ${sessionRemaining}`}
          >
            · {sessionRemaining}
          </time>
        ) : null}
        <input
          ref={inputRef}
          type="file"
          multiple
          className="sr-only"
          tabIndex={-1}
          aria-hidden
          disabled={!canAdd}
          onChange={(event) => {
            const selected = Array.from(event.currentTarget.files ?? [])
            event.currentTarget.value = ''
            void addFiles(selected)
          }}
        />
      </div>

      {sessionWarning ? (
        <Alert tone="danger" role="alert">{sessionWarning}</Alert>
      ) : sessionPersistenceError ? (
        <Alert tone="danger" role="alert">
          This session could not be saved for refresh: {sessionPersistenceError}. Download the recovery file before leaving this tab.
        </Alert>
      ) : null}

      <div className="min-h-0 w-full flex-1 space-y-3 overflow-y-auto">
        {files.length === 0 && !note && (items.data?.items.length ?? 0) === 0 ? (
          <p className="mx-auto max-w-2xl rounded-2xl bg-surface p-5 text-center text-sm text-muted-foreground">
            Add files whenever you’re ready.
          </p>
        ) : null}

        <ul className="mx-auto flex w-full max-w-2xl flex-col gap-3" aria-label="Files and uploads">
          {queue.entries.filter((entry) => entry.state !== 'completed' && entry.state !== 'aborted').map((entry) => (
            <UploadRow
              key={entry.key}
              name={entry.name}
              size={entry.size}
              offset={entry.offset}
              state={entry.state}
              error={entry.error}
              onRetry={queue.running ? undefined : () => void queue.retry(entry.key)}
              onAbort={() => void queue.abort(entry.key)}
            />
          ))}
          {noteState === 'saving' ? (
            <li className="flex items-center gap-3 rounded-2xl bg-surface p-4 text-sm text-muted-foreground">
              <Loader2 className="size-4 animate-spin" aria-hidden />
              Saving note…
            </li>
          ) : null}
          {items.data?.items.map((item) => (
            <li key={item.id} className="flex items-center gap-3 rounded-2xl bg-surface p-4">
              <div className="min-w-0 flex-1">
                <p className="truncate text-sm font-medium text-foreground" title={item.name}>{item.name}</p>
                <p className="text-xs text-muted-foreground">
                  {formatBytes(item.size)} · {formatDateTime(item.created_at)}
                </p>
              </div>
              <Button
                type="button"
                variant="ghost"
                size="icon"
                className="rounded-full text-muted-foreground hover:text-destructive"
                aria-label={`Delete ${item.name}`}
                title={`Delete ${item.name}`}
                disabled={deleteBusy}
                onClick={() => {
                  setSelectedItem(item)
                  setDeleteError(null)
                }}
              >
                <Trash2 aria-hidden />
              </Button>
            </li>
          ))}
        </ul>

        {noteState === 'failed' ? <ErrorAlert error={noteError} onRetry={saveNote} /> : null}
        {addError ? <ErrorAlert error={addError} /> : null}
        {items.error ? <ErrorAlert error={items.error} onRetry={() => void items.mutate()} /> : null}
        {!items.error && !items.data ? <p role="status" className="text-sm text-muted-foreground">Loading saved files…</p> : null}
        {uploads.error ? <ErrorAlert error={uploads.error} onRetry={() => void uploads.mutate()} /> : null}
        {pendingUploads.length > 0 ? (
          <div className="rounded-2xl bg-surface p-4">
            <ResumeUploadsSection
              shareId={shareId}
              managementKey={managementKey}
              uploads={pendingUploads}
              onChanged={() => {
                void Promise.all([items.mutate(), uploads.mutate()])
              }}
            />
          </div>
        ) : null}
      </div>

      {share.status !== 'pending' && share.status !== 'active' ? (
        <Alert tone="danger">This share can no longer accept new files.</Alert>
      ) : null}

      <Button
        type="button"
        variant="outline"
        size="icon-lg"
        className="absolute right-1 bottom-16 z-10 size-14 rounded-full shadow-xl"
        aria-label="Add files"
        title="Add files"
        disabled={!canAdd}
        onClick={() => inputRef.current?.click()}
      >
        <FilePlus2 aria-hidden />
      </Button>
      <div className="absolute right-0 bottom-0 left-0 flex items-center gap-3 bg-background/95 py-2 backdrop-blur">
        <ShareAccessDisclosure
          link={link}
          codeIssue={codeIssue}
          codeError={codeError}
          codeIssuing={codeIssuing}
          onIssueCode={onIssueCode}
        />
        <Button
          type="button"
          variant="ghost"
          size="icon"
          className="size-9 shrink-0 rounded-full"
          aria-label={recoverySaved ? 'Save recovery file again' : 'Save recovery file'}
          title={recoverySaved ? 'Save recovery file again' : 'Save recovery file'}
          onClick={saveRecoveryFile}
        >
          {recoverySaved ? <Check aria-hidden /> : <Download aria-hidden />}
        </Button>
        <Button
          type="button"
          variant="ghost"
          size="icon"
          className="size-9 shrink-0 rounded-full text-muted-foreground hover:text-destructive"
          aria-label="End session and delete share"
          title="End session and delete share"
          onClick={() => {
            setEndError(null)
            setEndDialogOpen(true)
          }}
        >
          <LogOut aria-hidden />
        </Button>
      </div>
      {recoveryError ? <div className="pb-2"><ErrorAlert error={recoveryError} /></div> : null}

      <ConfirmDialog
        open={selectedItem !== null}
        title="Delete this file?"
        confirmLabel="Delete file"
        destructive
        busy={deleteBusy}
        onConfirm={() => void deleteItem()}
        onClose={() => {
          if (!deleteBusy) setSelectedItem(null)
        }}
      >
        {selectedItem ? (
          <>
            <p>“{selectedItem.name}” will be permanently removed from this share.</p>
            {deleteError ? <ErrorAlert error={deleteError} /> : null}
          </>
        ) : ''}
      </ConfirmDialog>
      <ConfirmDialog
        open={endDialogOpen}
        title="End and delete this session?"
        confirmLabel="Delete share"
        destructive
        busy={endBusy}
        onConfirm={async () => {
          setEndBusy(true)
          setEndError(null)
          try {
            await onEndSession()
            setEndDialogOpen(false)
          } catch (error) {
            setEndError(error)
          } finally {
            setEndBusy(false)
          }
        }}
        onClose={() => {
          if (!endBusy) setEndDialogOpen(false)
        }}
      >
        <p>This permanently deletes the share and all uploaded files.</p>
        {endError ? <ErrorAlert error={endError} /> : null}
      </ConfirmDialog>
    </div>
  )
}
