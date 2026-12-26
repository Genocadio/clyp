'use client'

import { useEffect, useRef, useState, type FormEvent, type ReactNode } from 'react'
import { Check, FileUp, Files, Link2, Send, SlidersHorizontal, StickyNote, UserRound, X } from 'lucide-react'
import { Button } from '@/components/ui/button'
import { NoteEditor } from '@/components/ui/note-editor'
import { SegmentedTabs } from '@/components/ui/segmented-tabs'
import { Sheet } from '@/components/ui/sheet'
import { Switch } from '@/components/ui/switch'
import { TextField } from '@/components/ui/field'
import { formatBytes } from '@/lib/format'
import { appPath } from '@/lib/config/runtime-config'
import { extractDroppedFiles } from '@/lib/dropped-files'
import { canUseShareE2ee } from '@/lib/share-e2ee'
import { takeSharedContent } from '@/lib/share-target'
import type { RoomJoinRequest } from '@/lib/api/types'
import { useNearby, type NearbyDevice } from '@/lib/nearby/nearby-context'
import { useSessionUi } from '@/lib/session/session-ui-context'
import {
  LIFETIME_OPTIONS,
  MAX_DIRECT_BYTES,
  MAX_DIRECT_FILE_BYTES,
  MAX_FILE_BYTES,
  MAX_SHARE_BYTES,
  MAX_TEXT_BYTES,
  PIN_PATTERN,
  utf8ByteLength,
} from '@/lib/validation'
import { PairingStage } from './pairing-stage'

export interface ComposeDraft {
  files: File[]
  noteTitle: string
  noteText: string
  lifetimeSeconds: number
  pin: string
  encryptLink?: boolean
}

type SendMode = 'files' | 'note'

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
  { value: 'note', label: 'Note', icon: <StickyNote className="size-5" aria-hidden /> },
] as const

type FieldErrors = Partial<Record<'content' | 'files' | 'noteText' | 'pin', string>>

function validateDraft(files: File[], noteText: string, pin: string, target: 'direct' | 'link' = 'direct'): FieldErrors {
  const errors: FieldErrors = {}
  if (files.length === 0 && noteText.trim().length === 0) errors.content = 'Add a file or note.'
  const totalBytes = files.reduce((sum, file) => sum + file.size, 0)
  if (target === 'link') {
    if (files.some((file) => file.size > MAX_FILE_BYTES)) {
      errors.files = 'Link uploads support up to 1 GB per file. Use Direct Send for larger files.'
    } else if (totalBytes > MAX_SHARE_BYTES) {
      errors.files = 'Link uploads support up to 2 GB in total. Use Direct Send for larger transfers.'
    }
  } else {
    if (files.some((file) => file.size > MAX_DIRECT_FILE_BYTES)) {
      errors.files = 'Direct transfers support up to 10 GB per file.'
    } else if (totalBytes > MAX_DIRECT_BYTES) {
      errors.files = 'Direct transfers support up to 20 GB in total.'
    }
  }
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
  onInviteNearbyPeer: (peer: NearbyDevice, draft: ComposeDraft | null) => void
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
  onInviteNearbyPeer,
}: ComposeFormProps) {
  const { self: nearbySelf, peers: nearbyPeers, joinNearbyRoom } = useNearby()
  const { setHasComposeContent } = useSessionUi()
  const filesInput = useRef<HTMLInputElement>(null)
  const linkPressTimer = useRef<number | null>(null)
  const suppressSubmitTimer = useRef<number | null>(null)
  const linkTriggeredByHold = useRef(false)
  const sharedHandled = useRef(false)
  const [mode, setMode] = useState<SendMode>('files')
  const [files, setFiles] = useState<File[]>([])
  const [noteText, setNoteText] = useState('')
  const [pasteBlocked, setPasteBlocked] = useState(false)
  const [typing, setTyping] = useState(false)
  const [dragging, setDragging] = useState(false)
  const [lifetimeSeconds] = useState<number>(LIFETIME_OPTIONS[1].seconds)
  const [errors, setErrors] = useState<FieldErrors>({})
  const [qrValue, setQrValue] = useState('')
  const [optionsOpen, setOptionsOpen] = useState(false)
  const [pinEnabled, setPinEnabled] = useState(false)
  const [encryptLink, setEncryptLink] = useState(false)
  const [pinValue, setPinValue] = useState('')
  const [pinSaving, setPinSaving] = useState(false)
  const [pinError, setPinError] = useState<string | null>(null)

  const hasNote = noteText.trim().length > 0
  const hasContent = files.length > 0 || hasNote
  const canSendNow = hasContent
  const errorMessage = Object.values(errors).find(Boolean)

  useEffect(() => {
    setHasComposeContent(hasContent)
  }, [hasContent, setHasComposeContent])

  // Files or text shared to the installed app from another app (see public/sw.js).
  useEffect(() => {
    if (sharedHandled.current) return
    sharedHandled.current = true
    const params = new URLSearchParams(window.location.search)
    const shared = params.get('shared')
    if (!shared) return
    params.delete('shared')
    const query = params.toString()
    window.history.replaceState(
      window.history.state,
      '',
      `${window.location.pathname}${query ? `?${query}` : ''}${window.location.hash}`,
    )
    if (shared === 'failed') {
      setErrors({ content: 'The shared items could not be received. Try sharing again.' })
      return
    }
    void takeSharedContent()
      .then((content) => {
        if (!content) return
        if (content.files.length > 0) {
          // Files mode hides the note, so shared text travels as a visible .txt file.
          const extra = content.text ? [new File([content.text], 'Shared text.txt', { type: 'text/plain' })] : []
          setFiles((current) => [...current, ...content.files, ...extra])
        } else if (content.text) {
          setNoteText((current) => (current ? `${current}\n${content.text}` : content.text))
          setMode('note')
        }
      })
      .catch(() => undefined)
  }, [])

  useEffect(() => () => {
    setHasComposeContent(false)
    if (linkPressTimer.current !== null) window.clearTimeout(linkPressTimer.current)
    if (suppressSubmitTimer.current !== null) window.clearTimeout(suppressSubmitTimer.current)
  }, [setHasComposeContent])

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
    if (reservation?.pinSet) setPinEnabled(true)
  }, [reservation?.pinSet])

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
      void extractDroppedFiles(event.dataTransfer).then((dropped) => {
        if (dropped.length > 0) setFiles((current) => [...current, ...dropped])
      })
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

  async function saveRoomPIN(pin: string): Promise<boolean> {
    setPinSaving(true)
    setPinError(null)
    try {
      await onSetRoomPIN(pin)
      if (!pin) setPinValue('')
      return true
    } catch (caught) {
      setPinError(caught instanceof Error ? caught.message : 'Could not set the PIN. Try again.')
      return false
    } finally {
      setPinSaving(false)
    }
  }

  async function closeOptions() {
    if (pinEnabled) {
      const alreadySet = Boolean(reservation?.pinSet)
      if (pinValue.length > 0 && !PIN_PATTERN.test(pinValue)) {
        setPinError('Enter 4 to 8 digits.')
        return
      }
      if (pinValue.length === 0 && !alreadySet) {
        setPinError('Enter a PIN of 4 to 8 digits.')
        return
      }
      if (!(await saveRoomPIN(pinValue))) return
    } else if (reservation?.pinSet) {
      if (!(await saveRoomPIN(''))) return
    }
    setOptionsOpen(false)
  }

  function togglePIN(next: boolean) {
    setPinEnabled(next)
    setPinError(null)
    if (!next && !reservation?.pinSet) setPinValue('')
  }

  function openFilePicker() {
    filesInput.current?.click()
  }

  function addFiles(list: FileList | null) {
    if (!list || list.length === 0) return
    setFiles((current) => [...current, ...Array.from(list)])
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

  function getDraft(target: 'direct' | 'link' = 'direct'): ComposeDraft | null {
    const nextErrors = validateDraft(files, noteText, '', target)
    setErrors(nextErrors)
    if (Object.keys(nextErrors).length > 0) return null
    return {
      files,
      noteTitle: NOTE_TITLE,
      noteText,
      lifetimeSeconds,
      pin: '',
      encryptLink: target === 'link' ? encryptLink : false,
    }
  }

  function handleSubmit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (linkTriggeredByHold.current) {
      linkTriggeredByHold.current = false
      if (suppressSubmitTimer.current !== null) window.clearTimeout(suppressSubmitTimer.current)
      suppressSubmitTimer.current = null
      return
    }
    const draft = getDraft('direct')
    if (draft) onSubmit(draft)
  }

  function createLink() {
    const draft = getDraft('link')
    if (draft && (draft.files.length > 0 || draft.noteText.trim().length > 0)) onCreateLink(draft)
  }

  function acceptRoomJoin(requestID: string) {
    onApproveRoomJoin(requestID, {
      files,
      noteTitle: NOTE_TITLE,
      noteText,
      lifetimeSeconds,
      pin: '',
    })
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
      <section className="relative flex flex-col items-center gap-6">
        {pendingRoomRequests.length > 0 ? (
          <>
            <p role="status" className="sr-only">
              {pendingRoomRequests.length} nearby connection {pendingRoomRequests.length === 1 ? 'request' : 'requests'}.
            </p>
            <div
              role="group"
              aria-label="Nearby connection requests"
              className={`z-20 flex max-w-[calc(100vw-2rem)] flex-wrap items-center justify-center gap-2 ${
                mode === 'files' ? 'absolute -top-2 left-1/2 -translate-x-1/2' : 'self-center'
              }`}
            >
              {pendingRoomRequests.map((request, index) => {
                const requesterLabel = request.requester_name || `Receiver ${index + 1}`
                return (
                <div
                  key={request.id}
                  role="group"
                  aria-label={`${requesterLabel} connection request`}
                  className="flex items-center gap-1.5 rounded-full bg-background p-1.5 neu-raised animate-pop"
                >
                  <span
                    aria-hidden="true"
                    className="relative grid size-9 shrink-0 place-items-center rounded-full bg-primary/10 text-primary"
                    title={requesterLabel}
                  >
                    <span className="absolute inset-0 rounded-full border border-primary/30 animate-ping" />
                    <UserRound className="relative size-4" />
                  </span>
                  {request.requester_name ? (
                    <span className="max-w-28 truncate px-1 text-xs font-medium text-foreground">
                      {request.requester_name}
                    </span>
                  ) : null}
                  <Button
                    type="button"
                    size="icon"
                    aria-label={`Accept & start for ${requesterLabel}`}
                    title={`Accept ${requesterLabel}`}
                    className="rounded-full"
                    onClick={() => acceptRoomJoin(request.id)}
                  >
                    <Check className="size-4" aria-hidden />
                  </Button>
                  <Button
                    type="button"
                    size="icon"
                    variant="destructive"
                    aria-label={`Reject ${requesterLabel}`}
                    title={`Reject ${requesterLabel}`}
                    className="rounded-full"
                    onClick={() => onRejectRoomJoin(request.id)}
                  >
                    <X className="size-4" aria-hidden />
                  </Button>
                </div>
                )
              })}
            </div>
          </>
        ) : null}

        {mode === 'files' ? (
          <PairingStage
            onChoose={openFilePicker}
            qrValue={qrValue}
            roomCode={reservation?.roomCode}
            nearbyPeers={nearbyPeers}
            selfDeviceName={nearbySelf?.name}
            onSelectNearbyPeer={(peer) => {
              if (busy) return
              if (peer.status === 'in_room' && peer.room_code) {
                joinNearbyRoom(peer.room_code)
                return
              }
              if (!reservation || peer.status !== 'available') return
              const draft = hasContent ? getDraft() : null
              if (hasContent && !draft) return
              onInviteNearbyPeer(peer, draft)
            }}
          />
        ) : null}

        {mode === 'note' ? (
          <NoteEditor
            ariaLabel="Note"
            value={noteText}
            onChange={(next) => {
              setNoteText(next)
              setPasteBlocked(false)
            }}
            onPasteBlocked={() => setPasteBlocked(true)}
            className="h-56 md:h-80"
          />
        ) : null}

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

        {files.length === 0 ? (
          <SegmentedTabs idPrefix="send-mode" label="Send mode" options={MODE_OPTIONS} value={mode} onChange={setMode} />
        ) : null}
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
          {mode === 'files' ? (
            <button
              type="button"
              onClick={() => {
                setPinError(null)
                setOptionsOpen(true)
              }}
              aria-label="Options"
              title="Room options"
              className="grid size-14 place-items-center rounded-full bg-background text-foreground neu-raised transition-colors active:neu-pressed hover:text-primary"
            >
              <SlidersHorizontal className="size-5" aria-hidden />
            </button>
          ) : null}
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
        {hasContent ? (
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
        ) : null}
      </section>

      <Sheet open={optionsOpen} onClose={() => void closeOptions()} title="Options">
        <div className="flex flex-col gap-5">
          <div>
            <Switch
              label="PIN"
              hint="Ask receivers for a PIN before they can join this room. A correct PIN approves them without your action."
              checked={pinEnabled}
              onChange={togglePIN}
            />
            {pinEnabled ? (
              <div className="mt-3">
                <TextField
                  id="compose-pin"
                  label="PIN"
                  type="password"
                  inputMode="numeric"
                  autoComplete="off"
                  maxLength={8}
                  placeholder="4 to 8 digits"
                  hint="4 to 8 digits. Receivers who type it join without waiting for approval."
                  value={pinValue}
                  disabled={pinSaving}
                  error={pinError}
                  onChange={(event) => {
                    setPinValue(event.currentTarget.value.replace(/\D/g, ''))
                    setPinError(null)
                  }}
                />
              </div>
            ) : pinError ? (
              <p role="alert" className="mt-2 text-sm text-destructive">
                {pinError}
              </p>
            ) : null}
          </div>
          {canUseShareE2ee() ? (
            <Switch
              label="Encrypt link end-to-end"
              hint="Seals link-share files and filenames in your browser before upload. Only the full link or QR (carrying #k=…) can decrypt them."
              checked={encryptLink}
              onChange={setEncryptLink}
            />
          ) : null}
        </div>
      </Sheet>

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
    </form>
  )
}
