'use client'

import { useEffect, useRef, useState, type FormEvent, type ReactNode } from 'react'
import { Check, ClipboardPaste, FileUp, Files, Link2, Send, SlidersHorizontal, StickyNote, Video, X } from 'lucide-react'
import { Button } from '@/components/ui/button'
import { SegmentedTabs } from '@/components/ui/segmented-tabs'
import { formatBytes } from '@/lib/format'
import { appPath } from '@/lib/config/runtime-config'
import type { RoomJoinRequest } from '@/lib/api/types'
import { LIFETIME_OPTIONS, MAX_FILE_BYTES, MAX_TEXT_BYTES, PIN_PATTERN, utf8ByteLength } from '@/lib/validation'
import { PairingStage } from './pairing-stage'
import { RecordStage } from './record-stage'
import { ShareOptionsSheet } from './share-options-sheet'

export interface ComposeDraft {
  files: File[]
  noteTitle: string
  noteText: string
  lifetimeSeconds: number
  pin: string
}

type SendMode = 'files' | 'record' | 'note'

const NOTE_TITLE = 'Note'
const TYPING_IDLE_MS = 2000

interface RoomReservation {
  roomID: string
  roomCode: string
  participantToken: string
  pinSet?: boolean
}

const MODE_OPTIONS = [
  { value: 'files', label: 'Files', icon: <Files className="size-5" aria-hidden /> },
  { value: 'record', label: 'Record', icon: <Video className="size-5" aria-hidden /> },
  { value: 'note', label: 'Note', icon: <StickyNote className="size-5" aria-hidden /> },
] as const

type FieldErrors = Partial<Record<'content' | 'files' | 'noteText' | 'pin', string>>

function validateDraft(files: File[], noteText: string, pin: string): FieldErrors {
  const errors: FieldErrors = {}
  if (files.length === 0 && noteText.trim().length === 0) errors.content = 'Add a file or note.'
  if (files.some((file) => file.size > MAX_FILE_BYTES)) errors.files = 'A file is over 50 MB.'
  if (utf8ByteLength(noteText) > MAX_TEXT_BYTES) errors.noteText = 'Note is too long.'
  if (pin && !PIN_PATTERN.test(pin)) errors.pin = '4 to 8 digits.'
  return errors
}

interface ComposeFormProps {
  busy: boolean
  error?: ReactNode
  reservation: RoomReservation | null
  pendingRoomRequests: RoomJoinRequest[]
  onSetRoomPIN: (pin: string) => Promise<void>
  onSubmit: (draft: ComposeDraft) => void
  onCreateLink: (draft: ComposeDraft) => void
  onApproveRoomJoin: (requestID: string, draft: ComposeDraft) => void
  onRejectRoomJoin: (requestID: string) => void
}

export function ComposeForm({
  busy,
  error,
  reservation,
  pendingRoomRequests,
  onSetRoomPIN,
  onSubmit,
  onCreateLink,
  onApproveRoomJoin,
  onRejectRoomJoin,
}: ComposeFormProps) {
  const filesInput = useRef<HTMLInputElement>(null)
  const linkPressTimer = useRef<number | null>(null)
  const suppressSubmitTimer = useRef<number | null>(null)
  const linkTriggeredByHold = useRef(false)
  const [mode, setMode] = useState<SendMode>('files')
  const [files, setFiles] = useState<File[]>([])
  const [noteText, setNoteText] = useState('')
  const [pasteBlocked, setPasteBlocked] = useState(false)
  const [typing, setTyping] = useState(false)
  const [dragging, setDragging] = useState(false)
  const [lifetimeSeconds, setLifetimeSeconds] = useState<number>(LIFETIME_OPTIONS[1].seconds)
  const [usePin, setUsePin] = useState(false)
  const [pin, setPin] = useState('')
  const [pinSettingDirty, setPinSettingDirty] = useState(false)
  const [pinSaving, setPinSaving] = useState(false)
  const [pinSaveError, setPinSaveError] = useState<string | null>(null)
  const [optionsOpen, setOptionsOpen] = useState(false)
  const [errors, setErrors] = useState<FieldErrors>({})
  const [qrValue, setQrValue] = useState('')

  const hasNote = noteText.trim().length > 0
  const hasContent = files.length > 0 || hasNote
  const canSendNow = hasContent
  const errorMessage = Object.values(errors).find(Boolean)

  useEffect(() => () => {
    if (linkPressTimer.current !== null) window.clearTimeout(linkPressTimer.current)
    if (suppressSubmitTimer.current !== null) window.clearTimeout(suppressSubmitTimer.current)
  }, [])

  useEffect(() => {
    if (!reservation) return
    if (!pinSettingDirty) setUsePin(Boolean(reservation.pinSet))
    setPinSaveError(null)
  }, [reservation?.roomID, reservation?.pinSet, pinSettingDirty])

  useEffect(() => {
    if (!reservation) {
      setQrValue('')
      return
    }
    const url = new URL(appPath('/receive'), window.location.origin)
    url.hash = `code=${reservation.roomCode}`
    setQrValue(url.toString())
  }, [reservation])

  useEffect(() => {
    if (!typing) return
    const timer = window.setTimeout(() => setTyping(false), TYPING_IDLE_MS)
    return () => window.clearTimeout(timer)
  }, [typing, noteText])

  useEffect(() => {
    let dragDepth = 0
    const carriesFiles = (event: DragEvent) => Boolean(event.dataTransfer?.types.includes('Files'))

    const handleEnter = (event: DragEvent) => {
      if (!carriesFiles(event)) return
      dragDepth += 1
      setDragging(true)
    }
    const handleLeave = (event: DragEvent) => {
      if (!carriesFiles(event)) return
      dragDepth = Math.max(0, dragDepth - 1)
      if (dragDepth === 0) setDragging(false)
    }
    const handleOver = (event: DragEvent) => {
      if (carriesFiles(event)) event.preventDefault()
    }
    const handleDrop = (event: DragEvent) => {
      if (!carriesFiles(event)) return
      event.preventDefault()
      dragDepth = 0
      setDragging(false)
      const dropped = Array.from(event.dataTransfer?.files ?? [])
      if (dropped.length > 0) setFiles((current) => [...current, ...dropped])
    }

    window.addEventListener('dragenter', handleEnter)
    window.addEventListener('dragleave', handleLeave)
    window.addEventListener('dragover', handleOver)
    window.addEventListener('drop', handleDrop)
    return () => {
      window.removeEventListener('dragenter', handleEnter)
      window.removeEventListener('dragleave', handleLeave)
      window.removeEventListener('dragover', handleOver)
      window.removeEventListener('drop', handleDrop)
    }
  }, [])

  function openFilePicker() {
    filesInput.current?.click()
  }

  function addFiles(list: FileList | null) {
    if (!list || list.length === 0) return
    setFiles((current) => [...current, ...Array.from(list)])
  }

  function addRecording(file: File) {
    setFiles((current) => [...current, file])
  }

  function clearNote() {
    setNoteText('')
    setTyping(false)
  }

  async function pasteIntoNote() {
    try {
      const text = await navigator.clipboard.readText()
      setNoteText((current) => (current && !current.endsWith('\n') ? `${current}\n${text}` : `${current}${text}`))
      setPasteBlocked(false)
    } catch {
      setPasteBlocked(true)
    }
  }

  function getDraft(requirePin = false): ComposeDraft | null {
    const pinValue = usePin ? pin : ''
    const nextErrors = validateDraft(files, noteText, pinValue)
    if (requirePin && usePin && !PIN_PATTERN.test(pinValue)) nextErrors.pin = 'Enter 4 to 8 digits.'
    setErrors(nextErrors)
    if (Object.keys(nextErrors).length > 0) return null
    return { files, noteTitle: NOTE_TITLE, noteText, lifetimeSeconds, pin: pinValue }
  }

  function handleSubmit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (linkTriggeredByHold.current) {
      linkTriggeredByHold.current = false
      if (suppressSubmitTimer.current !== null) window.clearTimeout(suppressSubmitTimer.current)
      suppressSubmitTimer.current = null
      return
    }
    const draft = getDraft()
    if (draft) onSubmit(draft)
  }

  function createLink() {
    const draft = getDraft(true)
    if (draft && (draft.files.length > 0 || draft.noteText.trim().length > 0)) onCreateLink(draft)
  }

  function updateUsePin(next: boolean) {
    setUsePin(next)
    setPinSettingDirty(true)
    setPinSaveError(null)
    setErrors((current) => ({ ...current, pin: undefined }))
  }

  function updatePin(next: string) {
    setPin(next)
    setPinSettingDirty(true)
    setPinSaveError(null)
    setErrors((current) => ({ ...current, pin: undefined }))
  }

  function closeOptions() {
    if (pinSaving) return
    if (!pinSettingDirty) {
      setOptionsOpen(false)
      return
    }

    const pinValue = usePin ? pin : ''
    if (pinValue && !PIN_PATTERN.test(pinValue)) {
      setErrors((current) => ({ ...current, pin: '4 to 8 digits.' }))
      return
    }
    if (usePin && !pinValue) {
      setErrors((current) => ({ ...current, pin: 'Enter 4 to 8 digits.' }))
      return
    }

    setPinSaving(true)
    setPinSaveError(null)
    void onSetRoomPIN(pinValue)
      .then(() => {
        setPinSettingDirty(false)
        setOptionsOpen(false)
      })
      .catch((caught: unknown) => {
        setPinSaveError(caught instanceof Error ? caught.message : 'Could not save the room PIN.')
      })
      .finally(() => setPinSaving(false))
  }

  function startLinkHold() {
    linkTriggeredByHold.current = false
    if (linkPressTimer.current !== null) window.clearTimeout(linkPressTimer.current)
    if (suppressSubmitTimer.current !== null) window.clearTimeout(suppressSubmitTimer.current)
    linkPressTimer.current = window.setTimeout(() => {
      linkPressTimer.current = null
      linkTriggeredByHold.current = true
      suppressSubmitTimer.current = window.setTimeout(() => {
        linkTriggeredByHold.current = false
        suppressSubmitTimer.current = null
      }, 2000)
      createLink()
    }, 650)
  }

  function endLinkHold() {
    if (linkPressTimer.current !== null) window.clearTimeout(linkPressTimer.current)
    linkPressTimer.current = null
  }

  return (
    <form
      onSubmit={handleSubmit}
      noValidate
      className="flex min-h-0 flex-1 flex-col gap-6 md:grid md:grid-cols-2 md:items-center md:gap-12"
    >
      <section className="flex flex-col items-center gap-6">
        {mode === 'files' ? (
          <PairingStage
            onChoose={openFilePicker}
            qrValue={qrValue}
            roomCode={reservation?.roomCode}
          />
        ) : null}

        {mode === 'note' ? (
          <div className="relative w-full">
            <textarea
              aria-label="Note"
              value={noteText}
              onChange={(event) => {
                setNoteText(event.currentTarget.value)
                setTyping(true)
              }}
              className="h-56 w-full rounded-3xl border border-input bg-surface p-4 pr-14 pb-14 text-base text-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring md:h-80"
            />
            {noteText ? (
              <button
                type="button"
                onClick={clearNote}
                aria-label="Clear note"
                title="Clear note"
                className="absolute top-3 right-3 inline-flex size-10 items-center justify-center rounded-full bg-muted text-foreground transition-colors hover:bg-input"
              >
                <X className="size-4" aria-hidden />
              </button>
            ) : null}
            {!typing ? (
              <button
                type="button"
                onClick={() => void pasteIntoNote()}
                aria-label="Paste"
                title="Paste"
                className="absolute bottom-3 right-3 inline-flex size-10 items-center justify-center rounded-full bg-muted text-foreground transition-colors hover:bg-input animate-rise"
              >
                <ClipboardPaste className="size-4" aria-hidden />
              </button>
            ) : null}
          </div>
        ) : null}

        {mode === 'record' ? <RecordStage onRecorded={addRecording} /> : null}

        <input
          ref={filesInput}
          type="file"
          multiple
          tabIndex={-1}
          aria-hidden
          className="hidden"
          onChange={(event) => {
            addFiles(event.currentTarget.files)
            event.currentTarget.value = ''
          }}
        />

        {pendingRoomRequests.length > 0 ? (
          <div className="flex w-full max-w-sm flex-col gap-3 rounded-2xl bg-surface p-4">
            <h2 className="text-sm font-semibold">Connection request</h2>
            {pendingRoomRequests.map((request, index) => (
              <div key={request.id} className="flex items-center justify-between gap-3">
                <span className="text-sm">Receiver {index + 1} wants to connect.</span>
                <div className="flex gap-2">
                  <Button
                    type="button"
                    size="sm"
                    onClick={() => onApproveRoomJoin(request.id, {
                      files,
                      noteTitle: NOTE_TITLE,
                      noteText,
                      lifetimeSeconds,
                      pin: usePin ? pin : '',
                    })}
                  >
                    <Check className="size-4" aria-hidden />
                    Accept &amp; start
                  </Button>
                  <Button
                    type="button"
                    size="icon-sm"
                    variant="outline"
                    aria-label={`Reject receiver ${index + 1}`}
                    onClick={() => onRejectRoomJoin(request.id)}
                  >
                    <X className="size-4" aria-hidden />
                  </Button>
                </div>
              </div>
            ))}
          </div>
        ) : null}

        <SegmentedTabs idPrefix="send-mode" label="Send mode" options={MODE_OPTIONS} value={mode} onChange={setMode} />
      </section>

      <section className="flex min-h-0 flex-col gap-4">
        <ul aria-label="Items" className="flex min-h-0 flex-1 flex-col gap-2 overflow-y-auto">
          {files.map((file, index) => (
            <li key={`${file.name}-${index}`} className="flex items-center gap-3 rounded-2xl bg-surface p-3">
              <span className="min-w-0 flex-1 truncate text-sm text-foreground" title={file.name}>
                {file.name}
              </span>
              <span className="shrink-0 text-xs text-muted-foreground">{formatBytes(file.size)}</span>
              <button
                type="button"
                onClick={() => setFiles((current) => current.filter((_, position) => position !== index))}
                aria-label={`Remove ${file.name}`}
                className="inline-flex size-9 shrink-0 items-center justify-center rounded-full text-muted-foreground hover:bg-muted hover:text-foreground"
              >
                <X className="size-4" aria-hidden />
              </button>
            </li>
          ))}
          {hasNote ? (
            <li className="flex items-center gap-3 rounded-2xl bg-surface p-3">
              <StickyNote className="size-4 shrink-0 text-muted-foreground" aria-hidden />
              <span className="min-w-0 flex-1 truncate text-sm text-foreground">{NOTE_TITLE}</span>
              <button
                type="button"
                onClick={() => setNoteText('')}
                aria-label="Remove note"
                className="inline-flex size-9 shrink-0 items-center justify-center rounded-full text-muted-foreground hover:bg-muted hover:text-foreground"
              >
                <X className="size-4" aria-hidden />
              </button>
            </li>
          ) : null}
        </ul>

        {errorMessage ? (
          <p role="alert" className="text-sm text-destructive">
            {errorMessage}
          </p>
        ) : null}
        {pasteBlocked ? (
          <p role="alert" className="text-sm text-destructive">
            Clipboard blocked.
          </p>
        ) : null}
        {error}

        <div className="flex items-center gap-2 self-center rounded-full bg-background p-2 neu-raised">
          <button
            type="button"
            onClick={() => setOptionsOpen(true)}
            aria-label="Options"
            title="Options"
            className="grid size-14 place-items-center rounded-full bg-background text-foreground neu-raised transition-colors active:neu-pressed hover:text-primary"
          >
            <SlidersHorizontal className="size-5" aria-hidden />
          </button>
          <Button
            type="submit"
            size="icon-lg"
            disabled={!canSendNow || busy || !reservation}
            aria-label="Send directly"
            title="Send directly. Hold to upload files and create a share link."
            onPointerDown={startLinkHold}
            onPointerUp={endLinkHold}
            onPointerLeave={endLinkHold}
            onPointerCancel={endLinkHold}
            onContextMenu={(event) => event.preventDefault()}
            onClick={(event) => {
              if (!linkTriggeredByHold.current) return
              event.preventDefault()
              linkTriggeredByHold.current = false
              if (suppressSubmitTimer.current !== null) window.clearTimeout(suppressSubmitTimer.current)
              suppressSubmitTimer.current = null
            }}
            className="size-14 rounded-full disabled:bg-muted disabled:text-muted-foreground disabled:opacity-100 disabled:shadow-none"
          >
            {busy ? <Link2 className="size-6 animate-pulse" aria-hidden /> : <Send className="size-6" aria-hidden />}
          </Button>
        </div>
        <button
          type="button"
          disabled={!canSendNow || busy || !reservation}
          onPointerDown={startLinkHold}
          onPointerUp={endLinkHold}
          onPointerLeave={endLinkHold}
          onPointerCancel={endLinkHold}
          onContextMenu={(event) => event.preventDefault()}
          onClick={() => {
            if (linkTriggeredByHold.current) {
              linkTriggeredByHold.current = false
              if (suppressSubmitTimer.current !== null) window.clearTimeout(suppressSubmitTimer.current)
              suppressSubmitTimer.current = null
              return
            }
            createLink()
          }}
          className="self-center text-sm text-muted-foreground underline-offset-4 hover:text-foreground hover:underline disabled:pointer-events-none disabled:opacity-50"
          aria-label="Create a short-lived link instead of sending directly. Hold to activate."
        >
          <Link2 className="mr-1 inline size-3.5" aria-hidden />
          Create a link instead (hold)
        </button>
      </section>

      {dragging ? (
        <div className="pointer-events-none fixed inset-0 z-40 grid place-items-center bg-background/80 backdrop-blur-sm">
          <p role="status" className="sr-only">
            Drop files to add them
          </p>
          <span aria-hidden className="grid size-40 place-items-center rounded-full border-2 border-dashed border-primary text-primary">
            <FileUp className="size-14" />
          </span>
        </div>
      ) : null}

      <ShareOptionsSheet
        open={optionsOpen}
        lifetimeSeconds={lifetimeSeconds}
        onLifetimeChange={setLifetimeSeconds}
        usePin={usePin}
        onUsePinChange={updateUsePin}
        pin={pin}
        onPinChange={updatePin}
        pinError={errors.pin}
        saveError={pinSaveError}
        saving={pinSaving}
        onClose={closeOptions}
      />
    </form>
  )
}
