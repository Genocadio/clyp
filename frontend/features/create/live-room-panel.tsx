'use client'

import { useCallback, useEffect, useId, useRef, useState } from 'react'
import { Check, ChevronUp, Copy, Download, FileText, FileUp, Link2, Maximize2, Minimize2, NotebookPen, Paperclip, Send, UserPlus, UserRound, X } from 'lucide-react'
import { Button } from '@/components/ui/button'
import { ConfirmDialog } from '@/components/ui/confirm-dialog'
import { TextField } from '@/components/ui/field'
import { NoteEditor } from '@/components/ui/note-editor'
import { QrCode } from '@/components/ui/qr-code'
import { ApiError, type ApiClient } from '@/lib/api/client'
import { formatBytes } from '@/lib/format'
import { appPath } from '@/lib/config/runtime-config'
import {
  LIFETIME_OPTIONS,
  MAX_DIRECT_BYTES,
  MAX_DIRECT_FILES,
  MAX_DIRECT_FILE_BYTES,
  MAX_IN_MEMORY_DIRECT_BYTES,
  MAX_TEXT_BYTES,
  PIN_PATTERN,
  utf8ByteLength,
} from '@/lib/validation'
import {
  clearRoomFiles,
  saveOutgoingRoomFiles,
} from '@/lib/session/room-file-storage'
import { useNearby } from '@/lib/nearby/nearby-context'
import { useSessionUi } from '@/lib/session/session-ui-context'
import { useLiveRoom, type IncomingFileProgress, type LiveFileProgress, type ReceivedLiveFile } from './use-live-room'
import { PeerSecurityStrip } from './live-room/peer-security'
import { ReceivedRoomFile } from './received-room-file'
import { RoomNoteMessage, type RoomNoteMessageData } from './room-note-message'
import { RoomFileTransferMessage, type RoomFileTransferMessageData } from './room-file-transfer-message'

export interface ConvertToLinkOptions {
  lifetimeSeconds: number
  pin: string
}

interface LiveRoomPanelProps {
  roomID: string
  roomCode: string
  participantToken: string
  isHost?: boolean
  files: File[]
  initialReceivedFiles?: ReceivedLiveFile[]
  api: ApiClient
  sessionPersistenceError?: string | null
  pinRequired?: boolean
  onConvertToLink?: (options: ConvertToLinkOptions) => Promise<void>
  onLeave: () => void
  onExitRoom: () => void
  onFilesAdded: (files: File[]) => void
}

interface RoomToast {
  id: number
  message: string
}

type RoomActivityItem =
  | { id: string; createdAt: number; kind: 'note'; note: RoomNoteMessageData }
  | { id: string; createdAt: number; kind: 'transfer'; transfer: RoomFileTransferMessageData }
  | { id: string; createdAt: number; kind: 'received'; file: ReceivedLiveFile; peerLabel: string }

function isRoomNote(name: string): boolean {
  return /^Note(?:-\d+)?\.txt$/i.test(name)
}

function noteTimestamp(name: string): number {
  const timestamp = /^Note-(\d+)\.txt$/i.exec(name)?.[1]
  return timestamp ? Number(timestamp) : 0
}

export function LiveRoomPanel({
  roomID,
  roomCode,
  participantToken,
  isHost = false,
  files,
  initialReceivedFiles = [],
  api,
  sessionPersistenceError = null,
  pinRequired = false,
  onConvertToLink,
  onLeave,
  onExitRoom,
  onFilesAdded,
}: LiveRoomPanelProps) {
  const { clearRoomStorageError, roomStorageError } = useSessionUi()
  const { self: nearbySelf, setSoloRoomCode } = useNearby()
  const { state, decideJoin, retryFile, disconnect, confirmPeerKey } = useLiveRoom({
    roomID,
    participantToken,
    files,
    initialReceivedFiles,
    selfName: nearbySelf?.name,
    api,
  })
  const [qrValue, setQrValue] = useState('')
  const [noteText, setNoteText] = useState('')
  const [noteFileName, setNoteFileName] = useState<string | null>(null)
  const [noteReadOnly, setNoteReadOnly] = useState(false)
  const [noteCopied, setNoteCopied] = useState(false)
  const [noteOpen, setNoteOpen] = useState(false)
  const [noteMaximized, setNoteMaximized] = useState(false)
  const [toast, setToast] = useState<RoomToast | null>(null)
  const [dragging, setDragging] = useState(false)
  const [leaving, setLeaving] = useState(false)
  const [savingFiles, setSavingFiles] = useState(false)
  const [roomCodeVisible, setRoomCodeVisible] = useState(false)
  const [roomCodeCopied, setRoomCodeCopied] = useState(false)
  const [showRoomQr, setShowRoomQr] = useState(false)
  const [peersExpanded, setPeersExpanded] = useState(false)
  // Security emoji stay hidden until the members (or the strip) are tapped.
  const [securityShown, setSecurityShown] = useState(false)
  const [removingPeer, setRemovingPeer] = useState<string | null>(null)
  const [convertDialogOpen, setConvertDialogOpen] = useState(false)
  const [convertingToLink, setConvertingToLink] = useState(false)
  const [conversionError, setConversionError] = useState('')
  const [conversionLifetime, setConversionLifetime] = useState<number>(LIFETIME_OPTIONS[1].seconds)
  const [protectLink, setProtectLink] = useState(pinRequired)
  const [conversionPin, setConversionPin] = useState('')
  const roomClosed = useRef(false)
  const filesInput = useRef<HTMLInputElement>(null)
  const roomQrDialog = useRef<HTMLDialogElement>(null)
  const roomQrTitleID = useId()
  const roomNoteID = useId()
  const noteLineNumbers = useRef<HTMLDivElement>(null)
  const activityList = useRef<HTMLOListElement>(null)
  const addMemberTimer = useRef<number | null>(null)
  const roomExitHandled = useRef(false)
  const toastTimer = useRef<number | null>(null)
  const toastSequence = useRef(0)
  const longPressTriggered = useRef(false)
  const addFilesRef = useRef<(fileList: FileList | File[] | null) => Promise<boolean>>(async () => false)
  const hasSentFiles = state.sentFiles.some((file) => file.status === 'sent')
  const peerIDs = state.participants.filter((participantID) => participantID !== state.participantID)
  const displayPeerIDs = Array.from(new Set([...peerIDs, ...state.disconnectedPeers]))
  const canSend = state.dataPeers.length > 0
  const participantCount = displayPeerIDs.length + 1
  const selfName = nearbySelf?.name ?? null
  const selfSending = state.sentFiles.some((file) => file.status === 'sending' || file.status === 'verifying')
  const selfReceiving = state.incomingFiles.length > 0
  const selfDisconnected = state.connection !== 'connected'
  const selfStateLabel = selfDisconnected
    ? 'Disconnected'
    : selfSending
      ? 'Sending'
      : selfReceiving
        ? 'Receiving'
        : 'Connected'
  const selfAvatarTitle = `${selfName ? `You (${selfName})` : 'You'} · ${selfStateLabel}`
  const selfAvatarClass = selfDisconnected
    ? 'bg-muted text-muted-foreground opacity-45 grayscale'
    : selfSending
      ? 'bg-blue-500 text-white ring-2 ring-blue-400/50'
      : selfReceiving
        ? 'bg-emerald-500 text-white ring-2 ring-emerald-400/50'
        : 'bg-primary text-primary-foreground'

  function peerLabel(participantID: string): string {
    const knownName = state.peerNames[participantID]
    if (knownName) return knownName
    const index = displayPeerIDs.indexOf(participantID)
    return index >= 0 ? `Peer ${index + 1}` : 'Peer'
  }

  function peerVisual(participantID: string): { title: string; className: string } {
    const name = peerLabel(participantID)
    const isConnected = peerIDs.includes(participantID) && state.dataPeers.includes(participantID)
    const isSending = state.incomingFiles.some((file) => file.fromID === participantID)
    const isReceiving = state.sentFiles.some(
      (file) => file.peerID === participantID && (file.status === 'sending' || file.status === 'verifying'),
    )
    if (!isConnected) {
      return {
        title: `${name} · Disconnected`,
        className: 'bg-muted text-muted-foreground opacity-45 grayscale',
      }
    }
    if (isSending) {
      return {
        title: `${name} · Sending`,
        className: 'bg-blue-500 text-white ring-2 ring-blue-400/50',
      }
    }
    if (isReceiving) {
      return {
        title: `${name} · Receiving`,
        className: 'bg-emerald-500 text-white ring-2 ring-emerald-400/50',
      }
    }
    return {
      title: `${name} · Connected`,
      className: 'bg-accent text-accent-foreground',
    }
  }
  const sentNotes: RoomNoteMessageData[] = files
    .filter((file) => isRoomNote(file.name))
    .map((file, index) => {
      const delivery = state.sentFiles
        .filter((progress) => progress.name === file.name && progress.size === file.size)
        .map((progress) => ({
          id: progress.id,
          size: progress.size,
          bytes: progress.sentBytes,
          status: progress.status,
          onRetry: progress.status === 'failed' && canSend
            ? () => retryFile(progress.id, progress.peerID)
            : undefined,
        }))
      return {
        id: `sent:${file.name}:${file.lastModified}:${index}`,
        name: file.name,
        blob: file,
        direction: 'sent',
        createdAt: file.lastModified || noteTimestamp(file.name),
        delivery,
      }
    })
  const receivedNotes: RoomNoteMessageData[] = state.receivedFiles
    .filter((file) => isRoomNote(file.name))
    .map((file) => ({
      id: `received:${file.id}`,
      name: file.name,
      blob: file.blob,
      direction: 'received',
      createdAt: file.receivedAt ?? noteTimestamp(file.name),
    }))
  const notes = [...sentNotes, ...receivedNotes].sort(
    (left, right) => left.createdAt - right.createdAt || left.id.localeCompare(right.id),
  )
  const sentProgress: LiveFileProgress[] = state.sentFiles.filter((file) => !isRoomNote(file.name))
  const receivedFiles = state.receivedFiles.filter((file) => !isRoomNote(file.name))
  const hasRoomActivity = state.sentFiles.length > 0 || state.incomingFiles.length > 0 || state.receivedFiles.length > 0
  const waitingFiles = files.filter((file) =>
    !isRoomNote(file.name) &&
    !sentProgress.some((progress) => progress.name === file.name && progress.size === file.size),
  )
  const hasInitialRoomContent = notes.length > 0 || waitingFiles.length > 0
  const activityItems: RoomActivityItem[] = [
    ...notes.map((note) => ({ id: note.id, createdAt: note.createdAt, kind: 'note' as const, note })),
    ...sentProgress.map((file) => ({
      id: `sent:${file.id}`,
      createdAt: file.startedAt,
      kind: 'transfer' as const,
      transfer: {
        id: file.id,
        name: file.name,
        direction: 'sent' as const,
        peerLabel: peerLabel(file.peerID),
        startedAt: file.startedAt,
        size: file.size,
        bytes: file.sentBytes,
        status: file.status,
        route: file.route,
        fallbackReason: file.fallbackReason,
        onRetry: file.status === 'failed' && canSend ? () => retryFile(file.id, file.peerID) : undefined,
      },
    })),
    ...state.incomingFiles.map((file: IncomingFileProgress) => ({
      id: `incoming:${file.id}`,
      createdAt: file.startedAt,
      kind: 'transfer' as const,
      transfer: {
        id: file.id,
        name: isRoomNote(file.name) ? 'Note' : file.name,
        direction: 'received' as const,
        peerLabel: peerLabel(file.fromID),
        startedAt: file.startedAt,
        size: file.size,
        bytes: file.receivedBytes,
        status: file.status,
        route: file.route,
      },
    })),
    ...receivedFiles.map((file) => ({
      id: `received:${file.id}`,
      createdAt: file.receivedAt ?? 0,
      kind: 'received' as const,
      file,
      peerLabel: peerLabel(file.fromID),
    })),
    ...waitingFiles.map((file, index) => ({
      id: `queued:${file.name}:${file.lastModified}:${index}`,
      createdAt: file.lastModified,
      kind: 'transfer' as const,
      transfer: {
        id: `queued:${file.name}:${file.lastModified}:${index}`,
        name: file.name,
        direction: 'sent' as const,
        peerLabel: 'room',
        size: file.size,
        bytes: 0,
        status: 'queued' as const,
      },
    })),
  ].sort((left, right) => left.createdAt - right.createdAt || left.id.localeCompare(right.id))
  const activityItemIDs = activityItems.map((item) => item.id).join('|')

  const showToast = useCallback((message: string) => {
    if (!message) return
    if (toastTimer.current !== null) window.clearTimeout(toastTimer.current)
    const id = ++toastSequence.current
    setToast({ id, message })
    toastTimer.current = window.setTimeout(() => {
      setToast((current) => current?.id === id ? null : current)
      toastTimer.current = null
    }, 5000)
  }, [])

  useEffect(() => {
    if (state.connection === 'connected' && peerIDs.length === 0 && roomCode) {
      setSoloRoomCode(roomCode)
    } else {
      setSoloRoomCode(null)
    }
  }, [peerIDs.length, roomCode, setSoloRoomCode, state.connection])

  useEffect(() => () => {
    setSoloRoomCode(null)
  }, [setSoloRoomCode])

  useEffect(() => {
    if (document.activeElement instanceof HTMLElement) {
      document.activeElement.blur()
    }
    window.scrollTo(0, 0)
  }, [])

  useEffect(() => {
    const url = new URL(appPath('/receive'), window.location.origin)
    url.hash = `code=${roomCode}`
    setQrValue(url.toString())
  }, [roomCode])

  useEffect(() => {
    const dialog = roomQrDialog.current
    if (!dialog) return
    if (showRoomQr && !dialog.open) dialog.showModal()
    if (!showRoomQr && dialog.open) dialog.close()
  }, [showRoomQr])

  useEffect(() => () => {
    if (addMemberTimer.current !== null) window.clearTimeout(addMemberTimer.current)
    if (toastTimer.current !== null) window.clearTimeout(toastTimer.current)
  }, [])

  useEffect(() => {
    if (state.error) showToast(state.error)
  }, [showToast, state.error])

  useEffect(() => {
    if (!state.shouldExitRoom || roomExitHandled.current) return
    roomExitHandled.current = true
    onExitRoom()
  }, [onExitRoom, state.shouldExitRoom])

  useEffect(() => {
    if (roomStorageError) showToast(roomStorageError)
  }, [roomStorageError, showToast])

  useEffect(() => {
    if (sessionPersistenceError) showToast(sessionPersistenceError)
  }, [sessionPersistenceError, showToast])

  useEffect(() => {
    if (activityItems.length === 0) return
    const list = activityList.current
    if (list) list.scrollTo({ top: list.scrollHeight, behavior: 'smooth' })
  }, [activityItemIDs, activityItems.length])

  function downloadFile(name: string, blob: Blob) {
    const url = URL.createObjectURL(blob)
    const anchor = document.createElement('a')
    anchor.href = url
    anchor.download = name
    anchor.click()
    window.setTimeout(() => URL.revokeObjectURL(url), 60_000)
  }

  async function leave() {
    setLeaving(true)
    try {
      if (!roomClosed.current) {
        try {
          await api.leaveRoom(roomID, participantToken)
        } catch (error) {
          if (!(error instanceof ApiError) || !['forbidden', 'room_expired', 'room_unavailable'].includes(error.code)) {
            throw error
          }
        }
        roomClosed.current = true
      }
      disconnect()
      await clearRoomFiles(roomID)
      clearRoomStorageError()
    } catch (error) {
      showToast(error instanceof Error ? error.message : 'Could not leave the session or clear its local files. Try again.')
      setLeaving(false)
      return
    }
    onLeave()
  }

  async function disconnectPeer(participantID: string) {
    setRemovingPeer(participantID)
    try {
      await api.disconnectRoomParticipant(roomID, participantToken, participantID)
      if (state.participants.length <= 2) {
        onExitRoom()
        return
      }
      setPeersExpanded(false)
    } catch (error) {
      showToast(error instanceof Error ? error.message : 'Could not disconnect this participant.')
    } finally {
      setRemovingPeer(null)
    }
  }

  async function addFiles(fileList: FileList | File[] | null): Promise<boolean> {
    if (!fileList?.length) return false
    if (!canSend) {
      showToast('Connect to another device before sending.')
      return false
    }
    const selected = Array.from(fileList)
    if (selected.some((file) => file.size > MAX_DIRECT_FILE_BYTES)) {
      showToast('A file is over 10 GB and cannot be sent directly.')
      return false
    }
    if (files.length + selected.length > MAX_DIRECT_FILES) {
      showToast(`Direct rooms support up to ${MAX_DIRECT_FILES} files.`)
      return false
    }
    if ([...files, ...selected].reduce((total, file) => total + file.size, 0) > MAX_DIRECT_BYTES) {
      showToast('Direct rooms support up to 20 GB in total.')
      return false
    }
    setSavingFiles(true)
    try {
      const cacheable = selected.filter((file) => file.size <= MAX_IN_MEMORY_DIRECT_BYTES)
      if (cacheable.length > 0) {
        await saveOutgoingRoomFiles(roomID, cacheable)
      }
      clearRoomStorageError()
      onFilesAdded(selected)
      return true
    } catch (error) {
      showToast(error instanceof Error ? error.message : 'Could not save these files for the session.')
      return false
    } finally {
      setSavingFiles(false)
    }
  }

  addFilesRef.current = addFiles

  useEffect(() => {
    let dragDepth = 0
    const containsFiles = (event: DragEvent) => Boolean(event.dataTransfer?.types.includes('Files'))

    function handleDragEnter(event: DragEvent) {
      if (!containsFiles(event)) return
      event.preventDefault()
      dragDepth++
      setDragging(true)
    }

    function handleDragLeave(event: DragEvent) {
      if (!containsFiles(event)) return
      dragDepth = Math.max(0, dragDepth - 1)
      if (dragDepth === 0) setDragging(false)
    }

    function handleDragOver(event: DragEvent) {
      if (!containsFiles(event)) return
      event.preventDefault()
      if (event.dataTransfer) event.dataTransfer.dropEffect = 'copy'
    }

    function handleDrop(event: DragEvent) {
      if (!containsFiles(event)) return
      event.preventDefault()
      dragDepth = 0
      setDragging(false)
      void addFilesRef.current(event.dataTransfer?.files ?? null)
    }

    window.addEventListener('dragenter', handleDragEnter)
    window.addEventListener('dragleave', handleDragLeave)
    window.addEventListener('dragover', handleDragOver)
    window.addEventListener('drop', handleDrop)
    return () => {
      window.removeEventListener('dragenter', handleDragEnter)
      window.removeEventListener('dragleave', handleDragLeave)
      window.removeEventListener('dragover', handleDragOver)
      window.removeEventListener('drop', handleDrop)
    }
  }, [])

  function startAddMemberPress() {
    longPressTriggered.current = false
    if (addMemberTimer.current !== null) window.clearTimeout(addMemberTimer.current)
    addMemberTimer.current = window.setTimeout(() => {
      addMemberTimer.current = null
      longPressTriggered.current = true
      setRoomCodeVisible(false)
      setShowRoomQr(true)
    }, 650)
  }

  function endAddMemberPress() {
    if (addMemberTimer.current !== null) window.clearTimeout(addMemberTimer.current)
    addMemberTimer.current = null
  }

  async function copyRoomCode() {
    setShowRoomQr(false)
    setRoomCodeVisible(true)
    setRoomCodeCopied(false)
    try {
      await navigator.clipboard.writeText(roomCode)
      setRoomCodeCopied(true)
    } catch {
      showToast('Clipboard access failed. Select and copy the revealed room code.')
    }
  }

  function handleAddMemberClick() {
    if (longPressTriggered.current) {
      longPressTriggered.current = false
      return
    }
    void copyRoomCode()
  }

  async function pasteNote() {
    try {
      const pastedText = await navigator.clipboard.readText()
      setNoteText((current) => current && !current.endsWith('\n') ? `${current}\n${pastedText}` : `${current}${pastedText}`)
    } catch {
      showToast('Clipboard access failed. Paste the note with your keyboard shortcut instead.')
    }
  }

  function openNoteEditor() {
    if (noteReadOnly) setNoteText('')
    setNoteReadOnly(false)
    setNoteFileName(null)
    setNoteOpen(true)
    setNoteMaximized(true)
  }

  async function sendNote() {
    if (!canSend) {
      showToast('Connect to another device before sending.')
      return
    }
    if (!noteText.trim()) {
      showToast('Write or paste a note before sending.')
      return
    }
    if (utf8ByteLength(noteText) > MAX_TEXT_BYTES) {
      showToast(`Notes must be ${formatBytes(MAX_TEXT_BYTES)} or smaller.`)
      return
    }
    const now = Date.now()
    const note = new File([noteText], `Note-${now}.txt`, { type: 'text/plain', lastModified: now })
    if (await addFiles([note])) {
      setNoteText('')
      setNoteOpen(false)
    }
  }

  async function convertToLink() {
    if (!onConvertToLink) return
    if (protectLink && !PIN_PATTERN.test(conversionPin)) {
      setConversionError('Enter a 4 to 8 digit PIN for the share link.')
      return
    }
    setConvertingToLink(true)
    setConversionError('')
    try {
      await onConvertToLink({
        lifetimeSeconds: conversionLifetime,
        pin: protectLink ? conversionPin : '',
      })
      setConvertDialogOpen(false)
    } catch (error) {
      showToast(error instanceof Error ? error.message : 'Could not convert this room to a share link.')
    } finally {
      setConvertingToLink(false)
    }
  }

  return (
    <>
      {toast ? (
        <div className="pointer-events-none fixed inset-x-0 top-4 z-[100] flex justify-center px-4">
          <div
            role="alert"
            aria-live="assertive"
            className="pointer-events-auto flex max-w-lg items-center gap-3 rounded-2xl border border-destructive/30 bg-surface px-4 py-3 text-sm text-foreground shadow-xl"
          >
            <span className="min-w-0 flex-1">{toast.message}</span>
            <button
              type="button"
              aria-label="Dismiss notification"
              className="grid size-8 shrink-0 place-items-center rounded-full hover:bg-muted focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
              onClick={() => {
                if (toastTimer.current !== null) window.clearTimeout(toastTimer.current)
                toastTimer.current = null
                setToast(null)
              }}
            >
              <X className="size-4" aria-hidden />
            </button>
          </div>
        </div>
      ) : null}
      <section className="relative flex min-h-0 flex-1 flex-col gap-3 overflow-hidden pb-2">
        {!(noteOpen && noteMaximized) ? (
          <header className="relative flex min-h-20 shrink-0 items-center justify-center rounded-full bg-surface px-14 py-3">
          <h2 className="sr-only">Live room</h2>
          <Button
            type="button"
            variant="outline"
            size="icon-lg"
            className="absolute left-3 top-1/2 size-10 -translate-y-1/2 rounded-full"
            aria-label={isHost ? 'End session' : 'Leave session'}
            title={isHost ? 'End session' : 'Leave session'}
            disabled={leaving || savingFiles || convertingToLink}
            onClick={() => void leave()}
          >
            <X className="size-5" aria-hidden />
          </Button>

          <div className="flex min-w-0 flex-col items-center gap-2">
            <p role="status" aria-live="polite" className="sr-only">
              {state.connection === 'connected'
                ? state.dataPeers.length > 0
                  ? `${state.dataPeers.length + 1} participants connected${state.dataPeers.length < peerIDs.length ? ' · Reconnecting…' : ''}`
                  : state.pendingJoins.length > 0
                    ? 'A receiver is waiting for approval.'
                    : peerIDs.length > 0
                      ? 'Reconnecting to devices…'
                      : 'Waiting for a receiver to pair.'
                : state.connection === 'waiting-approval'
                  ? 'Waiting for rejoin approval.'
                  : state.connection === 'connecting'
                    ? 'Connecting…'
                    : 'Disconnected. Reconnecting…'}
            </p>

            {peersExpanded && displayPeerIDs.length > 1 ? (
              <div role="group" aria-label="Room participants" className="flex max-w-full flex-wrap items-center justify-center gap-2">
                <span
                  title={selfAvatarTitle}
                  className={`grid size-11 shrink-0 place-items-center rounded-full border-4 border-background transition-all neu-raised ${selfAvatarClass}`}
                >
                  <UserRound className="size-5" aria-hidden />
                </span>
                {displayPeerIDs.map((participantID) => {
                  const visual = peerVisual(participantID)
                  const name = peerLabel(participantID)
                  const connected = peerIDs.includes(participantID)
                  return isHost && connected ? (
                    <Button
                      key={participantID}
                      type="button"
                      variant="outline"
                      size="icon-lg"
                      className={`relative size-11 rounded-full border-2 border-destructive/30 transition-all ${visual.className}`}
                      aria-label={`Disconnect ${name}`}
                      title={visual.title}
                      disabled={removingPeer !== null}
                      onClick={() => void disconnectPeer(participantID)}
                    >
                      {removingPeer === participantID ? (
                        <span className="size-4 animate-spin rounded-full border-2 border-current border-t-transparent" aria-hidden />
                      ) : (
                        <UserRound className="size-5" aria-hidden />
                      )}
                      <span className="absolute -right-1 -bottom-1 grid size-5 place-items-center rounded-full bg-destructive text-destructive-foreground">
                        <X className="size-3" aria-hidden />
                      </span>
                    </Button>
                  ) : (
                    <span
                      key={participantID}
                      title={visual.title}
                      className={`grid size-11 shrink-0 place-items-center rounded-full border-4 border-background transition-all ${visual.className}`}
                    >
                      <UserRound className="size-5" aria-hidden />
                    </span>
                  )
                })}
                <Button
                  type="button"
                  variant="ghost"
                  size="icon-sm"
                  aria-label="Collapse participant avatars"
                  title="Collapse"
                  className="rounded-full"
                  onClick={() => {
                    setPeersExpanded(false)
                    setSecurityShown(false)
                  }}
                >
                  <ChevronUp className="size-4" aria-hidden />
                </Button>
              </div>
            ) : (
              <div className="flex items-center -space-x-3">
                {displayPeerIDs.length > 1 ? (
                  <button
                    type="button"
                    aria-label={`Expand avatars for ${participantCount} participants`}
                    aria-expanded="false"
                    className="flex items-center -space-x-3 rounded-full focus-visible:ring-2 focus-visible:ring-ring"
                    onClick={() => {
                      setPeersExpanded(true)
                      setSecurityShown(true)
                    }}
                  >
                    <span
                      title={selfAvatarTitle}
                      className={`grid size-11 place-items-center rounded-full border-4 border-background transition-all neu-raised ${selfAvatarClass}`}
                    >
                      <UserRound className="size-5" aria-hidden />
                    </span>
                    {displayPeerIDs.slice(0, 3).map((participantID) => {
                      const visual = peerVisual(participantID)
                      return (
                        <span
                          key={participantID}
                          title={visual.title}
                          className={`grid size-11 place-items-center rounded-full border-4 border-background transition-all neu-raised ${visual.className}`}
                        >
                          <UserRound className="size-5" aria-hidden />
                        </span>
                      )
                    })}
                    {participantCount > 4 ? (
                      <span className="grid size-11 place-items-center rounded-full border-4 border-background bg-muted text-xs font-semibold neu-raised">
                        +{participantCount - 4}
                      </span>
                    ) : null}
                  </button>
                ) : (
                  <button
                    type="button"
                    aria-label={securityShown ? 'Hide security emoji' : 'Show security emoji'}
                    aria-expanded={securityShown}
                    disabled={peerIDs.length === 0}
                    className="flex items-center -space-x-3 rounded-full focus-visible:ring-2 focus-visible:ring-ring disabled:cursor-default"
                    onClick={() => setSecurityShown((shown) => !shown)}
                  >
                    <span
                      title={selfAvatarTitle}
                      className={`grid size-11 place-items-center rounded-full border-4 border-background transition-all neu-raised ${selfAvatarClass}`}
                    >
                      <UserRound className="size-5" aria-hidden />
                    </span>
                    {displayPeerIDs.map((participantID) => {
                      const visual = peerVisual(participantID)
                      return (
                        <span
                          key={participantID}
                          title={visual.title}
                          className={`grid size-11 place-items-center rounded-full border-4 border-background transition-all neu-raised ${visual.className}`}
                        >
                          <UserRound className="size-5" aria-hidden />
                        </span>
                      )
                    })}
                    {displayPeerIDs.length === 0 ? (
                      <span
                        title="Waiting for peer"
                        className="grid size-11 place-items-center rounded-full border-4 border-background bg-muted text-muted-foreground opacity-50"
                      >
                        <UserRound className="size-5" aria-hidden />
                      </span>
                    ) : null}
                  </button>
                )}
              </div>
            )}

            <PeerSecurityStrip
              peerIDs={peerIDs}
              security={state.peerSecurity}
              label={peerLabel}
              onConfirm={confirmPeerKey}
              open={securityShown}
              onOpenChange={setSecurityShown}
            />

            {state.pendingJoins.length > 0 ? (
              <div className="flex flex-wrap items-center justify-center gap-2">
                {state.pendingJoins.map((request, index) => {
                  const requesterLabel = request.requester_name || `Participant ${index + 1}`
                  return (
                    <div
                      key={request.id}
                      role="group"
                      aria-label={`${requesterLabel} is requesting to join`}
                      className="flex items-center gap-1.5 rounded-full bg-background p-1 neu-raised animate-pop"
                    >
                      <span className="relative grid size-8 place-items-center rounded-full bg-warning/15 text-warning" aria-hidden="true">
                        <span className="absolute inset-0 rounded-full border border-warning/30 animate-ping" />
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
                        aria-label={`Approve ${requesterLabel}`}
                        title={`Approve ${requesterLabel}`}
                        className="rounded-full"
                        onClick={() => void decideJoin(request.id, true)}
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
                        onClick={() => void decideJoin(request.id, false)}
                      >
                        <X className="size-4" aria-hidden />
                      </Button>
                    </div>
                  )
                })}
              </div>
            ) : null}

            {roomCodeVisible ? (
              <div className="flex flex-col items-center rounded-2xl bg-background px-4 py-2 neu-pressed">
                <code aria-label="Six-digit room code" className="font-mono text-lg font-semibold tracking-wider">
                  {roomCode}
                </code>
                <span role="status" aria-live="polite" className="text-xs text-muted-foreground">
                  {roomCodeCopied ? 'Copied to clipboard' : 'Share this code to connect'}
                </span>
              </div>
            ) : null}
          </div>

          <Button
            type="button"
            variant="default"
            size="icon-lg"
            aria-label="Add member"
            title="Tap to copy the room code; press and hold to show the QR code"
            className="absolute right-3 top-1/2 size-11 -translate-y-1/2 rounded-full"
            disabled={!roomCode || leaving}
            onPointerDown={startAddMemberPress}
            onPointerUp={endAddMemberPress}
            onPointerLeave={endAddMemberPress}
            onPointerCancel={endAddMemberPress}
            onContextMenu={(event) => event.preventDefault()}
            onClick={handleAddMemberClick}
          >
            <UserPlus className="size-5" aria-hidden />
          </Button>
          </header>
        ) : null}

        <input
          ref={filesInput}
          type="file"
          multiple
          tabIndex={-1}
          aria-hidden
          className="hidden"
          onChange={(event) => {
            void addFiles(event.currentTarget.files)
            event.currentTarget.value = ''
          }}
        />

        <div
          className={`grid min-h-0 flex-1 gap-2 ${
            !noteOpen && !hasRoomActivity && hasInitialRoomContent
              ? 'grid-cols-1 grid-rows-[minmax(10rem,1fr)_minmax(7rem,0.8fr)] lg:grid-cols-[minmax(0,1.05fr)_minmax(0,0.95fr)] lg:grid-rows-1'
              : 'grid-cols-1 grid-rows-1'
          }`}
        >
          {noteOpen ? (
            <form
              id={roomNoteID}
              className={`flex min-h-0 flex-col ${noteMaximized ? 'absolute inset-0 z-30' : ''}`}
              onSubmit={(event) => {
                event.preventDefault()
                if (!noteReadOnly) void sendNote()
              }}
            >
              <h3 className="sr-only">{noteReadOnly ? 'Shared note' : 'New note'}</h3>
              <label htmlFor={`${roomNoteID}-text`} className="sr-only">Note for connected peers</label>
              <NoteEditor
                id={`${roomNoteID}-text`}
                ariaLabel={noteReadOnly ? 'Shared note' : 'Note for connected peers'}
                value={noteText}
                onChange={setNoteText}
                readOnly={noteReadOnly}
                onPasteBlocked={() => showToast('Clipboard access was blocked. Paste into the note directly.')}
                className="flex-1 bg-background"
                windowControls={
                  <>
                    <button
                      type="button"
                      aria-label="Close note"
                      title="Close"
                      onClick={() => {
                        setNoteOpen(false)
                        if (noteReadOnly) {
                          setNoteText('')
                          setNoteFileName(null)
                          setNoteReadOnly(false)
                        }
                      }}
                      className="group grid size-3.5 place-items-center rounded-full bg-destructive/85 text-destructive-foreground transition-transform hover:scale-110 hover:bg-destructive focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
                    >
                      <X className="size-2.5 opacity-0 transition-opacity group-hover:opacity-100" aria-hidden />
                    </button>
                    <button
                      type="button"
                      aria-label={noteMaximized ? 'Minimize note editor' : 'Maximize note editor'}
                      title={noteMaximized ? 'Minimize' : 'Maximize'}
                      onClick={() => setNoteMaximized((current) => !current)}
                      className="group grid size-3.5 place-items-center rounded-full bg-emerald-500/85 text-white transition-transform hover:scale-110 hover:bg-emerald-500 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring"
                    >
                      {noteMaximized ? (
                        <Minimize2 className="size-2 opacity-0 transition-opacity group-hover:opacity-100" aria-hidden />
                      ) : (
                        <Maximize2 className="size-2 opacity-0 transition-opacity group-hover:opacity-100" aria-hidden />
                      )}
                    </button>
                  </>
                }
                bottomRightActions={
                  <>
                    {noteText.trim() ? (
                      <>
                        <button
                          type="button"
                          aria-label={noteCopied ? 'Note copied' : 'Copy note'}
                          title={noteCopied ? 'Copied' : 'Copy note'}
                          onClick={() => {
                            void navigator.clipboard.writeText(noteText).then(() => {
                              setNoteCopied(true)
                              window.setTimeout(() => setNoteCopied(false), 1800)
                            }).catch(() => {
                              showToast('Clipboard access failed.')
                            })
                          }}
                          className="inline-flex size-9 items-center justify-center rounded-full bg-muted/90 text-foreground transition-colors hover:bg-input"
                        >
                          {noteCopied ? <Check className="size-4 text-success" aria-hidden /> : <Copy className="size-4" aria-hidden />}
                        </button>
                        <button
                          type="button"
                          aria-label="Download note"
                          title="Download note"
                          onClick={() => {
                            const filename = noteFileName || `note-${new Date().toISOString().slice(0, 16).replace(/[:T]/g, '-')}.txt`
                            downloadFile(filename, new Blob([noteText], { type: 'text/plain;charset=utf-8' }))
                          }}
                          className="inline-flex size-9 items-center justify-center rounded-full bg-muted/90 text-foreground transition-colors hover:bg-input"
                        >
                          <Download className="size-4" aria-hidden />
                        </button>
                      </>
                    ) : null}
                    {!noteReadOnly ? (
                      <Button
                        type="submit"
                        size="icon"
                        aria-label="Send note"
                        title={canSend ? 'Send note' : 'Reconnect to send this note'}
                        disabled={!noteText.trim() || !canSend || savingFiles || leaving}
                        className="size-9 rounded-full shadow-md"
                      >
                        <Send className="size-4" aria-hidden />
                      </Button>
                    ) : null}
                  </>
                }
              />
            </form>
          ) : hasRoomActivity ? (
            <div className="relative min-h-0 min-w-0 overflow-hidden rounded-3xl bg-surface">
              <ol
                ref={activityList}
                aria-label="Room activity"
                className="flex h-full min-h-0 flex-col gap-2 overflow-y-auto p-2 pb-16 [scrollbar-width:none] [&::-webkit-scrollbar]:hidden"
              >
                {activityItems.map((item) => {
                  if (item.kind === 'note') {
                    return (
                      <RoomNoteMessage
                        key={item.id}
                        note={item.note}
                        onOpenInEditor={(text, name) => {
                          setNoteText(text)
                          setNoteFileName(name)
                          setNoteReadOnly(true)
                          setNoteOpen(true)
                        }}
                        onDownload={downloadFile}
                        onError={showToast}
                      />
                    )
                  }
                  if (item.kind === 'transfer') {
                    return <RoomFileTransferMessage key={item.id} transfer={item.transfer} />
                  }
                  return (
                    <ReceivedRoomFile
                      key={item.id}
                      file={item.file}
                      receivedAt={item.file.receivedAt}
                      onDownload={downloadFile}
                      onError={showToast}
                      senderLabel={item.peerLabel}
                    />
                  )
                })}
              </ol>
              <div className="absolute right-3 bottom-3 z-10 flex items-center gap-1.5">
                {isHost && onConvertToLink && hasSentFiles ? (
                  <Button
                    type="button"
                    variant="outline"
                    size="icon"
                    aria-label="Create share link"
                    title="Create share link"
                    className="size-10 rounded-full shadow-lg"
                    onClick={() => {
                      setConversionError('')
                      setConvertDialogOpen(true)
                    }}
                    disabled={leaving || savingFiles || convertingToLink}
                  >
                    <Link2 className="size-4" aria-hidden />
                  </Button>
                ) : null}
                <Button
                  type="button"
                  variant="outline"
                  size="icon"
                  aria-label="Attach files"
                  title={canSend ? 'Attach files' : 'Connect to send files'}
                  className="size-10 rounded-full shadow-lg"
                  disabled={!canSend || savingFiles || leaving}
                  onClick={() => filesInput.current?.click()}
                >
                  <Paperclip className="size-4" aria-hidden />
                </Button>
                <Button
                  type="button"
                  variant="default"
                  size="icon"
                  aria-label="Write a note"
                  aria-controls={roomNoteID}
                  title={canSend ? 'Write a note' : 'Connect to send a note'}
                  className="size-10 rounded-full shadow-lg"
                  disabled={!canSend || leaving || savingFiles}
                  onClick={openNoteEditor}
                >
                  <NotebookPen className="size-4" aria-hidden />
                </Button>
              </div>
            </div>
          ) : (
            <>
              <div className="relative grid min-h-0 min-w-0 place-items-center overflow-hidden rounded-3xl bg-surface">
                <Button
                  type="button"
                  variant="ghost"
                  aria-label="Choose files to send"
                  title={canSend ? 'Choose files to send' : 'Connect to send files'}
                  className="group relative grid size-40 place-items-center rounded-full bg-primary/10 text-primary hover:bg-primary/15 disabled:opacity-50 sm:size-48"
                  disabled={!canSend || savingFiles || leaving}
                  onClick={() => filesInput.current?.click()}
                >
                  <span className="absolute inset-2 rounded-full border border-primary/20 transition-transform group-hover:scale-105" aria-hidden />
                  <span className="grid size-28 place-items-center rounded-full bg-primary text-primary-foreground shadow-lg transition-transform group-hover:scale-105 sm:size-32" aria-hidden>
                    <FileUp className="size-12" />
                  </span>
                </Button>
                <Button
                  type="button"
                  variant="outline"
                  size="icon"
                  aria-label="Write a note"
                  aria-controls={roomNoteID}
                  title={canSend ? 'Write a note' : 'Connect to send a note'}
                  className="absolute bottom-3 right-3 size-10 rounded-full shadow-lg"
                  disabled={!canSend || leaving || savingFiles}
                  onClick={openNoteEditor}
                >
                  <NotebookPen className="size-4" aria-hidden />
                </Button>
              </div>
              {hasInitialRoomContent ? (
                <aside className="flex min-h-0 min-w-0 flex-col gap-2 overflow-hidden rounded-3xl bg-surface p-2">
                  {notes.length > 0 ? (
                    <section className="flex min-h-0 flex-1 flex-col gap-1 overflow-hidden" aria-label="Room notes">
                      <h3 className="shrink-0 px-1 text-xs font-medium text-muted-foreground">Notes</h3>
                      <ul className="flex min-h-0 flex-col gap-1 overflow-y-auto [scrollbar-width:none] [&::-webkit-scrollbar]:hidden">
                        {notes.map((note) => (
                          <RoomNoteMessage
                            key={note.id}
                            note={note}
                            onOpenInEditor={(text, name) => {
                              setNoteText(text)
                              setNoteFileName(name)
                              setNoteReadOnly(true)
                              setNoteOpen(true)
                            }}
                            onDownload={downloadFile}
                            onError={showToast}
                          />
                        ))}
                      </ul>
                    </section>
                  ) : null}
                  {waitingFiles.length > 0 ? (
                    <section className="flex min-h-0 flex-1 flex-col gap-1 overflow-hidden" aria-label="Room files">
                      <h3 className="shrink-0 px-1 text-xs font-medium text-muted-foreground">Files</h3>
                      <ul className="flex min-h-0 flex-col gap-1 overflow-y-auto [scrollbar-width:none] [&::-webkit-scrollbar]:hidden">
                        {waitingFiles.map((file) => (
                          <li key={`${file.name}:${file.size}`} className="flex min-w-0 items-center gap-2 rounded-xl bg-background px-2 py-1.5">
                            <FileText className="size-4 shrink-0 text-muted-foreground" aria-hidden />
                            <span className="min-w-0 flex-1 truncate text-xs" title={file.name}>{file.name}</span>
                            <span className="shrink-0 text-[0.65rem] text-muted-foreground">Waiting</span>
                          </li>
                        ))}
                      </ul>
                    </section>
                  ) : null}
                </aside>
              ) : null}
            </>
          )}
        </div>
      </section>

      {dragging ? (
        <div className="pointer-events-none fixed inset-0 z-50 grid place-items-center bg-background/85 p-6 text-center backdrop-blur-sm">
          <div className="flex flex-col items-center gap-4 rounded-3xl border-2 border-dashed border-primary bg-surface p-8 text-primary shadow-xl">
            <FileUp className="size-16 animate-bounce" aria-hidden />
            <p role="status" className="text-lg font-semibold">Drop files to send directly</p>
          </div>
        </div>
      ) : null}

      <dialog
        ref={roomQrDialog}
        aria-labelledby={roomQrTitleID}
        onCancel={(event) => {
          event.preventDefault()
          setShowRoomQr(false)
        }}
        onClose={() => setShowRoomQr(false)}
        onClick={(event) => {
          if (event.target === event.currentTarget) setShowRoomQr(false)
        }}
        className="m-auto w-[calc(100%-2rem)] max-w-sm rounded-3xl border border-border bg-surface p-0 text-foreground shadow-xl backdrop:bg-foreground/50"
      >
        <div className="flex flex-col items-center gap-4 p-6 text-center">
          <h2 id={roomQrTitleID} className="text-lg font-semibold">Scan to join this room</h2>
          {qrValue ? <QrCode value={qrValue} alt={`QR code to join room ${roomCode}`} size={240} /> : null}
          <p className="text-sm text-muted-foreground">Point another device’s camera at this code to connect.</p>
          <Button type="button" variant="outline" autoFocus onClick={() => setShowRoomQr(false)}>Close</Button>
        </div>
      </dialog>

      {onConvertToLink ? (
        <ConfirmDialog
          open={convertDialogOpen}
          title="Create a share link?"
          confirmLabel="Create share link"
          busy={convertingToLink}
          onConfirm={() => void convertToLink()}
          onClose={() => {
            if (!convertingToLink) setConvertDialogOpen(false)
          }}
        >
          <div className="flex flex-col gap-4">
            <p>
              The direct room ends, then the sender’s files upload to a new share link. Local copies stay available until those uploads finish.
              {pinRequired ? ' Re-enter the room PIN to keep the share protected.' : ''}
            </p>
            <div role="radiogroup" aria-label="Share link lifetime" className="grid grid-cols-3 gap-2">
              {LIFETIME_OPTIONS.map((option) => (
                <button
                  key={option.seconds}
                  type="button"
                  role="radio"
                  aria-checked={conversionLifetime === option.seconds}
                  onClick={() => setConversionLifetime(option.seconds)}
                  className={`h-10 rounded-xl bg-background text-xs font-semibold ${conversionLifetime === option.seconds ? 'neu-pressed text-primary' : 'neu-raised text-foreground'}`}
                >
                  {option.label}
                </button>
              ))}
            </div>
            <label className="flex items-center gap-2 text-sm text-foreground">
              <input
                type="checkbox"
                checked={protectLink}
                disabled={pinRequired}
                onChange={(event) => setProtectLink(event.currentTarget.checked)}
              />
              {pinRequired ? 'Keep the room PIN protection' : 'Protect link with a PIN'}
            </label>
            {protectLink ? (
              <TextField
                id="conversion-pin"
                label="Share PIN"
                inputMode="numeric"
                autoComplete="off"
                maxLength={8}
                value={conversionPin}
                onChange={(event) => setConversionPin(event.currentTarget.value.replace(/\D/g, ''))}
                error={conversionError.startsWith('Enter a 4 to 8 digit PIN') ? conversionError : undefined}
              />
            ) : null}
          </div>
        </ConfirmDialog>
      ) : null}
    </>
  )
}
