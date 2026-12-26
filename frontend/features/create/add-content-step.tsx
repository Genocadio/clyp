'use client'

import { useEffect, useRef, useState } from 'react'
import { createPortal } from 'react-dom'
import useSWR from 'swr'
import { Check, Copy, FilePlus2, Loader2, LogOut, QrCode as QrCodeIcon, ShieldCheck, SlidersHorizontal, Trash2, X } from 'lucide-react'
import { Alert, ErrorAlert } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { CLYP_QR_CENTER_MARK } from '@/components/ui/clyp-logo'
import { ConfirmDialog } from '@/components/ui/confirm-dialog'
import { EndShareSessionDialog } from '@/components/ui/end-share-session-dialog'
import { QrMark } from '@/components/ui/qr-mark'
import { useApi } from '@/lib/api/api-context'
import type { CodeIssue, Item, Share, Upload } from '@/lib/api/types'
import {
  buildRecoveryFile,
  RECOVERY_FILE_EXTENSION,
  RECOVERY_FILE_MIME,
} from '@/lib/auth/recovery-file'
import { formatBytes, formatDateTime, formatRemainingTime } from '@/lib/format'
import { LIFETIME_OPTIONS, MAX_FILE_BYTES, PIN_PATTERN } from '@/lib/validation'
import { useUploadQueue } from '@/features/uploads/use-upload-queue'
import { UploadRow } from '@/features/uploads/upload-row'
import { ResumeUploadsSection } from '@/features/manage/resume-uploads-section'
import { ShareOptionsSheet } from './share-options-sheet'
import { formatAccessCode } from '@/lib/damm'
import { buildShareLink, sealShareText } from '@/lib/share-e2ee'

const HOTSPOT_KNOCKOUT_RADIUS = 0.16

function formatCode(code: string): string {
  return formatAccessCode(code)
}

interface NoteDraft {
  title: string
  text: string
}

type NoteState = 'none' | 'saving' | 'saved' | 'failed'

interface AddContentStepProps {
  shareId: string
  managementKey: string
  shareKey?: string
  recoveryGenerated?: boolean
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
  onLeaveActive: (recoveryGenerated: boolean) => Promise<void>
  onEndSession: () => Promise<void>
}

function ShareAccessDisclosure({
  link,
  encrypted,
  codeIssue,
  codeError,
  codeIssuing,
  onIssueCode,
}: {
  link: string
  encrypted: boolean
  codeIssue: CodeIssue | null
  codeError: unknown
  codeIssuing: boolean
  onIssueCode: () => void
}) {
  const [expanded, setExpanded] = useState(false)
  const [copyStatus, setCopyStatus] = useState<'copied' | 'blocked' | null>(null)
  const [linkCopied, setLinkCopied] = useState(false)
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

  async function copyLink() {
    try {
      await navigator.clipboard.writeText(link)
      setLinkCopied(true)
      window.setTimeout(() => setLinkCopied(false), 1800)
    } catch {
      setLinkCopied(false)
    }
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
        {codeIssue ? (
          <code ref={codeRef} className={`font-mono tracking-wider ${copyStatus === 'copied' ? 'text-success' : ''}`}>
            {formatCode(codeIssue.code)}
          </code>
        ) : null}
      </Button>
      <p role="status" aria-live="polite" className="sr-only">
        {copyStatus === 'copied' ? 'Access code copied.' : copyStatus === 'blocked' ? 'Copy blocked. The access code is selected.' : ''}
      </p>
      {expanded && typeof document !== 'undefined'
        ? createPortal(
            <div
              role="dialog"
              aria-modal="true"
              aria-label="Share QR and link"
              className="fixed inset-0 z-50 flex items-end justify-center bg-background/50 px-4 pb-20 backdrop-blur-xs"
              onClick={(event) => {
                if (event.target === event.currentTarget) setExpanded(false)
              }}
            >
              <div className="flex w-full max-w-[17rem] animate-rise flex-col items-center justify-center gap-4 rounded-3xl bg-background p-5 text-center shadow-2xl neu-raised">
                <div className="grid size-44 place-items-center">
                  <QrMark
                    value={link}
                    alt="QR code for the share link"
                    knockoutRadius={HOTSPOT_KNOCKOUT_RADIUS}
                    centerMark={CLYP_QR_CENTER_MARK}
                    centerMarkSize={8.5}
                    className="size-full text-foreground"
                  />
                </div>

                {encrypted ? (
                  <p className="inline-flex items-center gap-1 rounded-full bg-success/10 px-2.5 py-0.5 text-xs font-medium text-success">
                    <ShieldCheck className="size-3.5" aria-hidden />
                    End-to-end encrypted link
                  </p>
                ) : null}

                {codeIssue ? (
                  <button
                    type="button"
                    onClick={() => void copyCode()}
                    aria-label={copyStatus === 'copied' ? 'Code copied' : `Copy code ${codeIssue.code}`}
                    title={copyStatus === 'copied' ? 'Copied' : 'Tap to copy code'}
                    className={`inline-flex items-center justify-center rounded-full bg-background px-5 py-1.5 font-mono text-xl tabular-nums tracking-[0.2em] transition-[box-shadow,color] focus-visible:ring-2 focus-visible:ring-ring ${
                      copyStatus === 'copied' ? 'neu-pressed text-success' : 'neu-raised text-foreground active:neu-pressed'
                    }`}
                  >
                    <code>{formatCode(codeIssue.code)}</code>
                  </button>
                ) : codeError ? (
                  <div className="w-full">
                    <ErrorAlert error={codeError} onRetry={onIssueCode} />
                  </div>
                ) : (
                  <p role="status" className="text-xs text-muted-foreground">
                    {codeIssuing ? 'Preparing code…' : 'Preparing code…'}
                  </p>
                )}

                <div className="flex items-center justify-center gap-2">
                  <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    className="h-10 gap-1.5 rounded-full px-4"
                    onClick={() => void copyLink()}
                    aria-label={linkCopied ? 'Link copied' : 'Copy share link'}
                  >
                    {linkCopied ? <Check className="size-4 text-success" aria-hidden /> : <Copy className="size-4" aria-hidden />}
                    <span>{linkCopied ? 'Copied' : 'Copy link'}</span>
                  </Button>
                  <Button
                    type="button"
                    variant="outline"
                    size="icon"
                    className="size-10 shrink-0 rounded-full"
                    aria-label="Close share popup"
                    title="Close"
                    onClick={() => setExpanded(false)}
                  >
                    <X className="size-4" aria-hidden />
                  </Button>
                </div>
              </div>
            </div>,
            document.body,
          )
        : null}
    </div>
  )
}

export function AddContentStep({
  shareId,
  managementKey,
  shareKey,
  recoveryGenerated = false,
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
  onLeaveActive,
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
  const [selectedIds, setSelectedIds] = useState<Set<string>>(() => new Set())
  const [bulkDeleteOpen, setBulkDeleteOpen] = useState(false)
  const [deleteBusy, setDeleteBusy] = useState(false)
  const [deleteError, setDeleteError] = useState<unknown>(null)
  const [optionsOpen, setOptionsOpen] = useState(false)
  const [lifetimeSeconds, setLifetimeSeconds] = useState<number>(LIFETIME_OPTIONS[1].seconds)
  const [usePin, setUsePin] = useState(false)
  const [pin, setPin] = useState('')
  const [lifetimeDirty, setLifetimeDirty] = useState(false)
  const [pinDirty, setPinDirty] = useState(false)
  const [optionsSaving, setOptionsSaving] = useState(false)
  const [optionsError, setOptionsError] = useState<string | null>(null)
  const [pinError, setPinError] = useState<string | undefined>(undefined)
  const [recoverySaved, setRecoverySaved] = useState(recoveryGenerated)
  const [endDialogOpen, setEndDialogOpen] = useState(false)
  const [endBusy, setEndBusy] = useState(false)
  const [endError, setEndError] = useState<unknown>(null)
  const [sessionRemaining, setSessionRemaining] = useState('')
  const canAdd = share.status === 'pending' || share.status === 'active'
  const expiresAt = share.expires_at ?? share.upload_deadline
  const validExpiresAt = expiresAt && Number.isFinite(Date.parse(expiresAt)) ? expiresAt : undefined

  const items = useSWR(
    share.status === 'active' ? (['upload-session-items', shareId, managementKey] as const) : null,
    ([, id, key]) => api.listItems(id, key),
  )
  const uploads = useSWR(['upload-session-uploads', shareId, managementKey] as const, ([, id, key]) =>
    api.listUploads(id, key),
  )

  const queue = useUploadQueue(files, {
    api,
    shareId,
    managementKey,
    shareKey,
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
      const payload = shareKey
        ? { name: 'Encrypted note', text: await sealShareText(shareKey, { name: note.title, text: note.text }) }
        : { name: note.title, text: note.text }
      const result = await api.addTextItem(shareId, managementKey, payload)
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
      setAddError(new Error(`${tooLarge.name} is over 1 GB.`))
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
      setSelectedIds((current) => {
        if (!current.has(selectedItem.id)) return current
        const next = new Set(current)
        next.delete(selectedItem.id)
        return next
      })
      await Promise.all([items.mutate(), uploads.mutate()])
    } catch (error) {
      setDeleteError(error)
    } finally {
      setDeleteBusy(false)
    }
  }

  async function deleteSelectedItems() {
    if (selectedIds.size === 0) return
    setDeleteBusy(true)
    setDeleteError(null)
    try {
      for (const id of Array.from(selectedIds)) {
        await api.deleteItem(shareId, id, managementKey)
      }
      setSelectedIds(new Set())
      setBulkDeleteOpen(false)
      await Promise.all([items.mutate(), uploads.mutate()])
    } catch (error) {
      setDeleteError(error)
      await Promise.all([items.mutate(), uploads.mutate()])
    } finally {
      setDeleteBusy(false)
    }
  }

  function toggleSelectItem(id: string) {
    setSelectedIds((current) => {
      const next = new Set(current)
      if (next.has(id)) next.delete(id)
      else next.add(id)
      return next
    })
  }

  async function closeOptions() {
    if (optionsSaving) return
    if (!lifetimeDirty && !pinDirty) {
      setOptionsOpen(false)
      return
    }
    const trimmedPin = usePin ? pin.trim() : ''
    if (usePin && !PIN_PATTERN.test(trimmedPin)) {
      setPinError('4 to 8 digits.')
      return
    }
    setPinError(undefined)
    setOptionsSaving(true)
    setOptionsError(null)
    try {
      let updatedShare = share
      if (share.status === 'pending') {
        const payload: { lifetime_seconds?: number; pin?: string } = {}
        if (lifetimeDirty) payload.lifetime_seconds = lifetimeSeconds
        if (pinDirty) payload.pin = usePin ? trimmedPin : ''
        updatedShare = (await api.updateShare(shareId, managementKey, payload)).share
      } else {
        if (pinDirty) {
          updatedShare = (await api.updateShare(shareId, managementKey, { pin: usePin ? trimmedPin : '' })).share
        }
        if (lifetimeDirty) {
          updatedShare = (await api.extendShare(shareId, managementKey, lifetimeSeconds)).share
        }
      }
      onShareChange(updatedShare)
      setLifetimeDirty(false)
      setPinDirty(false)
      setOptionsOpen(false)
    } catch (error) {
      setOptionsError(error instanceof Error ? error.message : 'Could not update share options.')
    } finally {
      setOptionsSaving(false)
    }
  }

  async function downloadRecoveryAndEnd() {
    setEndBusy(true)
    setEndError(null)
    try {
      const bundle = await api.issueShareRecovery(shareId, managementKey)
      const contents = buildRecoveryFile(
        bundle.share_id,
        managementKey,
        bundle.management_token_expires_at,
        bundle.recovery_hash,
      )
      const url = URL.createObjectURL(new Blob([contents], { type: RECOVERY_FILE_MIME }))
      const anchor = document.createElement('a')
      anchor.href = url
      anchor.download = `clyp-${shareId}${RECOVERY_FILE_EXTENSION}`
      anchor.click()
      window.setTimeout(() => URL.revokeObjectURL(url), 60_000)
      setRecoverySaved(true)
      await onLeaveActive(true)
      setEndDialogOpen(false)
    } catch (error) {
      setEndError(error)
    } finally {
      setEndBusy(false)
    }
  }

  async function leaveLinkActive() {
    setEndBusy(true)
    setEndError(null)
    try {
      await onLeaveActive(recoverySaved)
      setEndDialogOpen(false)
    } catch (error) {
      setEndError(error)
    } finally {
      setEndBusy(false)
    }
  }

  async function deleteShareAndEnd() {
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
  }

  const link = buildShareLink(typeof window === 'undefined' ? '' : window.location.origin, shareId, shareKey)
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
    <div className="relative mx-auto flex min-h-0 w-full max-w-3xl flex-1 flex-col gap-3 overflow-hidden">
      <div className="flex shrink-0 flex-wrap items-center justify-center gap-2">
        <h2 className="text-lg font-semibold">Your files</h2>
        {shareKey ? (
          <span className="inline-flex items-center gap-1 rounded-full bg-success/10 px-2.5 py-0.5 text-xs font-medium text-success">
            <ShieldCheck className="size-3.5" aria-hidden />
            End-to-end encrypted
          </span>
        ) : null}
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

      <div className="min-h-0 w-full flex-1 space-y-2 overflow-y-auto pb-16">
        {files.length === 0 && !note && (items.data?.items.length ?? 0) === 0 ? (
          <p className="mx-auto max-w-2xl rounded-2xl bg-surface p-4 text-center text-sm text-muted-foreground">
            Add files whenever you’re ready.
          </p>
        ) : null}

        {selectedIds.size > 0 ? (
          <div className="mx-auto flex w-full max-w-2xl items-center justify-between gap-2 rounded-2xl bg-surface px-3 py-2 text-sm">
            <span className="font-medium text-foreground">{selectedIds.size} selected</span>
            <div className="flex items-center gap-2">
              <Button
                type="button"
                variant="ghost"
                size="sm"
                onClick={() => {
                  const allIds = (items.data?.items ?? []).map((entry) => entry.id)
                  setSelectedIds(selectedIds.size === allIds.length ? new Set() : new Set(allIds))
                }}
              >
                {selectedIds.size === (items.data?.items.length ?? 0) ? 'Clear' : 'Select all'}
              </Button>
              <Button
                type="button"
                variant="destructive"
                size="sm"
                disabled={deleteBusy}
                onClick={() => {
                  setDeleteError(null)
                  setBulkDeleteOpen(true)
                }}
              >
                <Trash2 className="mr-1.5 size-4" aria-hidden />
                Delete ({selectedIds.size})
              </Button>
            </div>
          </div>
        ) : null}

        <ul className="mx-auto flex w-full max-w-2xl flex-col gap-1.5" aria-label="Files and uploads">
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
            <li className="flex items-center gap-2.5 rounded-xl bg-surface px-3 py-2 text-sm text-muted-foreground">
              <Loader2 className="size-4 animate-spin" aria-hidden />
              Saving note…
            </li>
          ) : null}
          {items.data?.items.map((item, index) => {
            const isSelected = selectedIds.has(item.id)
            const selecting = selectedIds.size > 0
            return (
              <li
                key={item.id}
                className={`flex items-center gap-2.5 rounded-xl bg-surface px-3 py-2 transition-colors ${
                  isSelected ? 'ring-2 ring-primary/60' : ''
                }`}
              >
                <button
                  type="button"
                  onClick={() => toggleSelectItem(item.id)}
                  aria-pressed={isSelected}
                  aria-label={isSelected ? `Deselect ${item.name}` : `Select ${item.name}`}
                  title={isSelected ? 'Deselect' : 'Select'}
                  className={`grid size-7 shrink-0 place-items-center rounded-full font-mono text-xs tabular-nums transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring ${
                    isSelected
                      ? 'bg-primary text-primary-foreground'
                      : 'bg-background text-muted-foreground hover:text-foreground neu-raised'
                  }`}
                >
                  {isSelected ? <Check className="size-3.5" aria-hidden /> : index + 1}
                </button>
                <div
                  className="min-w-0 flex-1"
                  onClick={selecting ? () => toggleSelectItem(item.id) : undefined}
                >
                  <p className="truncate text-sm font-medium leading-tight text-foreground" title={item.name}>{item.name}</p>
                  <p className="text-xs leading-tight text-muted-foreground">
                    {formatBytes(item.size)} · {formatDateTime(item.created_at)}
                  </p>
                </div>
                {!selecting ? (
                  <Button
                    type="button"
                    variant="ghost"
                    size="icon"
                    className="size-8 rounded-full text-muted-foreground hover:text-destructive"
                    aria-label={`Delete ${item.name}`}
                    title={`Delete ${item.name}`}
                    disabled={deleteBusy}
                    onClick={() => {
                      setSelectedItem(item)
                      setDeleteError(null)
                    }}
                  >
                    <Trash2 className="size-4" aria-hidden />
                  </Button>
                ) : null}
              </li>
            )
          })}
        </ul>

        {noteState === 'failed' ? <ErrorAlert error={noteError} onRetry={saveNote} /> : null}
        {addError ? <ErrorAlert error={addError} /> : null}
        {items.error ? <ErrorAlert error={items.error} onRetry={() => void items.mutate()} /> : null}
        {share.status === 'active' && !items.error && !items.data ? <p role="status" className="text-sm text-muted-foreground">Loading saved files…</p> : null}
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
        className="absolute right-1 bottom-14 z-10 size-12 rounded-full shadow-xl"
        aria-label="Add files"
        title="Add files"
        disabled={!canAdd}
        onClick={() => inputRef.current?.click()}
      >
        <FilePlus2 aria-hidden />
      </Button>
      <div className="flex shrink-0 items-center gap-3 bg-background/95 px-2 pb-2 pt-2">
        <ShareAccessDisclosure
          link={link}
          encrypted={Boolean(shareKey)}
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
          aria-label="Options"
          title="Share options"
          onClick={() => {
            setOptionsError(null)
            setPinError(undefined)
            setOptionsOpen(true)
          }}
        >
          <SlidersHorizontal aria-hidden />
        </Button>
        <Button
          type="button"
          variant="ghost"
          size="icon"
          className="size-9 shrink-0 rounded-full text-muted-foreground hover:text-destructive"
          aria-label="End session"
          title="End session"
          onClick={() => {
            setEndError(null)
            setEndDialogOpen(true)
          }}
        >
          <LogOut aria-hidden />
        </Button>
      </div>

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
        open={bulkDeleteOpen}
        title={`Delete ${selectedIds.size} ${selectedIds.size === 1 ? 'file' : 'files'}?`}
        confirmLabel={`Delete ${selectedIds.size} ${selectedIds.size === 1 ? 'file' : 'files'}`}
        destructive
        busy={deleteBusy}
        onConfirm={() => void deleteSelectedItems()}
        onClose={() => {
          if (!deleteBusy) setBulkDeleteOpen(false)
        }}
      >
        <p>The selected {selectedIds.size === 1 ? 'file' : 'files'} will be permanently removed from this share.</p>
        {deleteError ? <ErrorAlert error={deleteError} /> : null}
      </ConfirmDialog>
      <ShareOptionsSheet
        open={optionsOpen}
        lifetimeSeconds={lifetimeSeconds}
        onLifetimeChange={(next) => {
          setLifetimeSeconds(next)
          setLifetimeDirty(true)
        }}
        usePin={usePin}
        onUsePinChange={(next) => {
          setUsePin(next)
          setPinDirty(true)
          setPinError(undefined)
        }}
        pin={pin}
        onPinChange={(next) => {
          setPin(next)
          setPinDirty(true)
          setPinError(undefined)
        }}
        pinError={pinError}
        saveError={optionsError}
        saving={optionsSaving}
        onClose={() => void closeOptions()}
      />
      <EndShareSessionDialog
        open={endDialogOpen}
        recoveryGenerated={recoverySaved}
        busy={endBusy}
        error={endError}
        onDownloadRecoveryAndEnd={() => void downloadRecoveryAndEnd()}
        onLeaveActive={() => void leaveLinkActive()}
        onDeleteShare={() => void deleteShareAndEnd()}
        onClose={() => {
          if (!endBusy) setEndDialogOpen(false)
        }}
      />
    </div>
  )
}
