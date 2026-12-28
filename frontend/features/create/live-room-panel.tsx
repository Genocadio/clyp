'use client'

import { useCallback, useEffect, useId, useRef, useState } from 'react'
import { FileText, FileUp, Link2, NotebookPen, Paperclip, X } from 'lucide-react'
import { Button } from '@/components/ui/button'
import { ApiError, type ApiClient } from '@/lib/api/client'
import { appPath } from '@/lib/config/runtime-config'
import { extractDroppedFiles } from '@/lib/dropped-files'
import { formatBytes } from '@/lib/format'
import { useNearby } from '@/lib/nearby/nearby-context'
import { clearRoomFiles, saveOutgoingRoomFiles } from '@/lib/session/room-file-storage'
import { useSessionUi } from '@/lib/session/session-ui-context'
import {
  MAX_DIRECT_BYTES,
  MAX_DIRECT_FILES,
  MAX_DIRECT_FILE_BYTES,
  MAX_IN_MEMORY_DIRECT_BYTES,
  MAX_TEXT_BYTES,
  utf8ByteLength,
} from '@/lib/validation'
import { buildRoomActivity, downloadBlobFile, getPeerVisual, getSelfVisual } from './live-room/room-activity-helpers'
import { ConvertToLinkDialog, RoomNoteOverlay, RoomQrDialog, type ConvertToLinkOptions } from './live-room/room-dialogs'
import { RoomHeader } from './live-room/room-header'
import { ReceivedRoomFile } from './received-room-file'
import { RoomFileTransferMessage } from './room-file-transfer-message'
import { RoomNoteMessage } from './room-note-message'
import { useLiveRoom, type ReceivedLiveFile } from './use-live-room'

export type { ConvertToLinkOptions }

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
  const [securityShown, setSecurityShown] = useState(false)
  const [removingPeer, setRemovingPeer] = useState<string | null>(null)
  const [convertDialogOpen, setConvertDialogOpen] = useState(false)
  const [convertingToLink, setConvertingToLink] = useState(false)

  const roomClosed = useRef(false)
  const filesInput = useRef<HTMLInputElement>(null)
  const roomNoteID = useId()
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
  const selfVisual = getSelfVisual(state, nearbySelf?.name ?? null)

  function peerLabel(participantID: string): string {
    const knownName = state.peerNames[participantID]
    if (knownName) return knownName
    const index = displayPeerIDs.indexOf(participantID)
    return index >= 0 ? `Peer ${index + 1}` : 'Peer'
  }

  const { notes, waitingFiles, activityItems, hasRoomActivity, hasInitialRoomContent } = buildRoomActivity(
    files,
    state,
    canSend,
    peerLabel,
    retryFile,
  )
  const activityItemIDs = activityItems.map((item) => item.id).join('|')

  const showToast = useCallback((message: string) => {
    if (!message) return
    if (toastTimer.current !== null) window.clearTimeout(toastTimer.current)
    const id = ++toastSequence.current
    setToast({ id, message })
    toastTimer.current = window.setTimeout(() => {
      setToast((current) => (current?.id === id ? null : current))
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

  useEffect(() => () => setSoloRoomCode(null), [setSoloRoomCode])

  useEffect(() => {
    if (document.activeElement instanceof HTMLElement) document.activeElement.blur()
    window.scrollTo(0, 0)
  }, [])

  useEffect(() => {
    const url = new URL(appPath('/receive'), window.location.origin)
    url.hash = `code=${roomCode}`
    setQrValue(url.toString())
  }, [roomCode])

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

  async function leave() {
    if (leaving) return
    setLeaving(true)
    setSoloRoomCode(null)
    disconnect()
    try {
      if (!roomClosed.current) {
        const endRequest =
          isHost && peerIDs.length === 0
            ? api.closeRoom(roomID, participantToken)
            : api.leaveRoom(roomID, participantToken)
        try {
          await endRequest
        } catch (error) {
          if (
            !(error instanceof ApiError) ||
            !['forbidden', 'room_expired', 'room_unavailable', 'not_found'].includes(error.code)
          ) {
            if (isHost && peerIDs.length > 0) {
              await api.closeRoom(roomID, participantToken).catch(() => undefined)
            }
          }
        }
        roomClosed.current = true
      }
    } finally {
      try {
        await Promise.race([
          clearRoomFiles(roomID),
          new Promise<void>((resolve) => window.setTimeout(resolve, 1500)),
        ])
        clearRoomStorageError()
      } catch {
        // Best-effort local storage cleanup; never block ending the session.
      }
      onLeave()
    }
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
      if (cacheable.length > 0) await saveOutgoingRoomFiles(roomID, cacheable)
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
    const handleDragEnter = (event: DragEvent) => {
      if (!containsFiles(event)) return
      event.preventDefault()
      dragDepth++
      setDragging(true)
    }
    const handleDragLeave = (event: DragEvent) => {
      if (!containsFiles(event)) return
      dragDepth = Math.max(0, dragDepth - 1)
      if (dragDepth === 0) setDragging(false)
    }
    const handleDragOver = (event: DragEvent) => {
      if (!containsFiles(event)) return
      event.preventDefault()
      if (event.dataTransfer) event.dataTransfer.dropEffect = 'copy'
    }
    const handleDrop = (event: DragEvent) => {
      if (!containsFiles(event)) return
      event.preventDefault()
      dragDepth = 0
      setDragging(false)
      void extractDroppedFiles(event.dataTransfer).then((dropped) => {
        if (dropped.length > 0) void addFilesRef.current(dropped)
      })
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

  async function handleConvertToLink(options: ConvertToLinkOptions) {
    if (!onConvertToLink) return
    setConvertingToLink(true)
    try {
      await onConvertToLink(options)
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
          <RoomHeader
            state={state}
            isHost={isHost}
            roomCode={roomCode}
            roomCodeVisible={roomCodeVisible}
            roomCodeCopied={roomCodeCopied}
            peerIDs={peerIDs}
            displayPeerIDs={displayPeerIDs}
            selfVisual={selfVisual}
            peerLabel={peerLabel}
            peerVisual={(id) => getPeerVisual(state, peerIDs, id, peerLabel(id))}
            peersExpanded={peersExpanded}
            setPeersExpanded={setPeersExpanded}
            securityShown={securityShown}
            setSecurityShown={setSecurityShown}
            removingPeer={removingPeer}
            busy={leaving || savingFiles || convertingToLink}
            leaving={leaving}
            onLeave={() => void leave()}
            onDisconnectPeer={(id) => void disconnectPeer(id)}
            onConfirmPeerKey={confirmPeerKey}
            onDecideJoin={(id, approve) => void decideJoin(id, approve)}
            onStartAddMemberPress={startAddMemberPress}
            onEndAddMemberPress={endAddMemberPress}
            onAddMemberClick={handleAddMemberClick}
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
            <RoomNoteOverlay
              formId={roomNoteID}
              noteText={noteText}
              setNoteText={setNoteText}
              noteFileName={noteFileName}
              noteReadOnly={noteReadOnly}
              noteMaximized={noteMaximized}
              setNoteMaximized={setNoteMaximized}
              canSend={canSend}
              disabled={savingFiles || leaving}
              onClose={() => {
                setNoteOpen(false)
                if (noteReadOnly) {
                  setNoteText('')
                  setNoteFileName(null)
                  setNoteReadOnly(false)
                }
              }}
              onSend={() => void sendNote()}
              onToast={showToast}
            />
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
                        onDownload={downloadBlobFile}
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
                      onDownload={downloadBlobFile}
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
                    onClick={() => setConvertDialogOpen(true)}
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
                            onDownload={downloadBlobFile}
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

      <RoomQrDialog open={showRoomQr} roomCode={roomCode} qrValue={qrValue} onClose={() => setShowRoomQr(false)} />

      {onConvertToLink ? (
        <ConvertToLinkDialog
          open={convertDialogOpen}
          pinRequired={pinRequired}
          busy={convertingToLink}
          onConfirm={handleConvertToLink}
          onClose={() => setConvertDialogOpen(false)}
        />
      ) : null}
    </>
  )
}
