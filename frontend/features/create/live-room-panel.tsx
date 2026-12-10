'use client'

import { useEffect, useRef, useState } from 'react'
import { Check, Download, FileUp, Link2, LogOut, RotateCcw, X } from 'lucide-react'
import { Alert } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { CopyableValue } from '@/components/ui/copyable-value'
import { ConfirmDialog } from '@/components/ui/confirm-dialog'
import { TextField } from '@/components/ui/field'
import { QrCode } from '@/components/ui/qr-code'
import type { ApiClient } from '@/lib/api/client'
import { formatBytes } from '@/lib/format'
import { appPath } from '@/lib/config/runtime-config'
import { LIFETIME_OPTIONS, MAX_DIRECT_BYTES, MAX_DIRECT_FILES, MAX_FILE_BYTES, PIN_PATTERN } from '@/lib/validation'
import {
  clearRoomFiles,
  saveOutgoingRoomFiles,
} from '@/lib/session/room-file-storage'
import { useSessionUi } from '@/lib/session/session-ui-context'
import { useLiveRoom, type ReceivedLiveFile } from './use-live-room'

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
  onFilesAdded: (files: File[]) => void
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
  onFilesAdded,
}: LiveRoomPanelProps) {
  const { clearRoomStorageError, roomStorageError } = useSessionUi()
  const { state, decideJoin, retryFile, disconnect } = useLiveRoom({
    roomID,
    participantToken,
    files,
    initialReceivedFiles,
    api,
  })
  const [qrValue, setQrValue] = useState('')
  const [fileError, setFileError] = useState('')
  const [leaveError, setLeaveError] = useState('')
  const [leaving, setLeaving] = useState(false)
  const [savingFiles, setSavingFiles] = useState(false)
  const [convertDialogOpen, setConvertDialogOpen] = useState(false)
  const [convertingToLink, setConvertingToLink] = useState(false)
  const [conversionError, setConversionError] = useState('')
  const [conversionLifetime, setConversionLifetime] = useState<number>(LIFETIME_OPTIONS[1].seconds)
  const [protectLink, setProtectLink] = useState(pinRequired)
  const [conversionPin, setConversionPin] = useState('')
  const roomClosed = useRef(false)
  const filesInput = useRef<HTMLInputElement>(null)
  const hasSentFiles = state.sentFiles.some((file) => file.status === 'sent')

  useEffect(() => {
    const url = new URL(appPath('/receive'), window.location.origin)
    url.hash = `code=${roomCode}`
    setQrValue(url.toString())
  }, [roomCode])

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
    setLeaveError('')
    try {
      if (isHost && !roomClosed.current) {
        await api.closeRoom(roomID, participantToken)
        roomClosed.current = true
      }
      disconnect()
      await clearRoomFiles(roomID)
      clearRoomStorageError()
    } catch (error) {
      setLeaveError(error instanceof Error ? error.message : 'Could not end the session or clear its local files. Try again.')
      setLeaving(false)
      return
    }
    onLeave()
  }

  async function addFiles(fileList: FileList | null) {
    if (!fileList?.length) return
    const selected = Array.from(fileList)
    if (selected.some((file) => file.size > MAX_FILE_BYTES)) {
      setFileError('A file is over 50 MB and cannot be sent directly.')
      return
    }
    if (files.length + selected.length > MAX_DIRECT_FILES) {
      setFileError(`Direct rooms support up to ${MAX_DIRECT_FILES} files.`)
      return
    }
    if ([...files, ...selected].reduce((total, file) => total + file.size, 0) > MAX_DIRECT_BYTES) {
      setFileError('Direct rooms support up to 250 MB in total.')
      return
    }
    setSavingFiles(true)
    setFileError('')
    try {
      await saveOutgoingRoomFiles(roomID, selected)
      clearRoomStorageError()
      onFilesAdded(selected)
    } catch (error) {
      setFileError(error instanceof Error ? error.message : 'Could not save these files for the session.')
    } finally {
      setSavingFiles(false)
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
      setConversionError(error instanceof Error ? error.message : 'Could not convert this room to a share link.')
    } finally {
      setConvertingToLink(false)
    }
  }

  return (
    <section className="relative flex min-h-0 flex-1 flex-col gap-5 overflow-y-auto pb-16 md:grid md:grid-cols-2 md:items-center md:gap-10">
      <div className="flex flex-col items-center gap-4">
        <h2 className="text-center text-lg font-semibold">Live room</h2>
        <div className="rounded-3xl bg-surface p-4">
          {qrValue ? <QrCode value={qrValue} alt={`QR code to join room ${roomCode}`} size={160} /> : null}
        </div>
        <div className="w-full max-w-sm">
          <CopyableValue label="6-digit room code" value={roomCode} copyLabel="Copy room code" />
        </div>
        <p className="max-w-sm text-center text-xs text-muted-foreground">
          Rooms expire after 20 minutes. Direct sending supports 20 files and 250 MB total. Files are stored in this browser without app-level encryption; End session clears them.
        </p>
      </div>

      <div className="flex min-h-0 flex-col gap-4">
        <p role="status" aria-live="polite" className="text-sm text-muted-foreground">
          {state.connection === 'connected'
            ? state.participants.length > 0
              ? `${state.participants.length} participant${state.participants.length === 1 ? '' : 's'} connected`
              : state.pendingJoins.length > 0
                ? 'A receiver is waiting for your approval.'
                : 'Waiting for a receiver to pair.'
            : state.connection === 'waiting-approval'
              ? 'Waiting for a participant to approve your rejoin.'
              : state.connection === 'connecting'
                ? 'Connecting to the room…'
                : 'Disconnected. Reconnecting…'}
        </p>
        {sessionPersistenceError ? (
          <Alert tone="danger" role="alert">
            This session could not be saved for refresh: {sessionPersistenceError}.
          </Alert>
        ) : null}
        {roomStorageError ? <Alert tone="danger" role="alert">{roomStorageError}</Alert> : null}
        {state.error ? <Alert tone="danger" role="alert">{state.error}</Alert> : null}
        {fileError ? <Alert tone="danger" role="alert">{fileError}</Alert> : null}
        {leaveError ? <Alert tone="danger" role="alert">{leaveError}</Alert> : null}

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
        {state.pendingJoins.length > 0 ? (
          <div className="flex flex-col gap-2 rounded-2xl bg-surface p-4">
            <h3 className="text-sm font-semibold">Join requests</h3>
            {state.pendingJoins.map((request, index) => (
              <div key={request.id} className="flex items-center justify-between gap-3">
                <span className="text-sm">Participant {index + 1} is asking to join.</span>
                <div className="flex gap-2">
                  <Button
                    type="button"
                    size="sm"
                    aria-label={`Approve participant ${index + 1}`}
                    onClick={() => void decideJoin(request.id, true)}
                  >
                    <Check className="size-4" aria-hidden />
                    Approve
                  </Button>
                  <Button
                    type="button"
                    size="icon-sm"
                    variant="outline"
                    aria-label={`Reject participant ${index + 1}`}
                    onClick={() => void decideJoin(request.id, false)}
                  >
                    <X className="size-4" aria-hidden />
                  </Button>
                </div>
              </div>
            ))}
          </div>
        ) : null}

        {state.sentFiles.length > 0 ? (
          <div className="flex max-h-40 flex-col gap-2 overflow-y-auto rounded-2xl bg-surface p-4">
            <h3 className="text-sm font-semibold">Sending</h3>
            {state.sentFiles.map((file) => (
              <div key={file.id} className="text-xs">
                <div className="flex items-center justify-between gap-3">
                  <span className="min-w-0 truncate">{file.name}</span>
                  <span className="shrink-0">{file.status}</span>
                  {file.status === 'failed' ? (
                    <Button
                      type="button"
                      size="icon-xs"
                      variant="outline"
                      aria-label={`Retry sending ${file.name}`}
                      onClick={() => retryFile(file.id, file.peerID)}
                    >
                      <RotateCcw className="size-3" aria-hidden />
                    </Button>
                  ) : null}
                </div>
                <progress
                  className="mt-1 h-1 w-full accent-primary"
                  value={file.status === 'sent' ? file.size : file.sentBytes}
                  max={Math.max(file.size, 1)}
                  aria-label={`${file.name} to participant ${file.peerID}`}
                />
              </div>
            ))}
          </div>
        ) : files.length > 0 ? (
          <p className="text-sm text-muted-foreground">Files will send directly after a receiver pairs and is approved.</p>
        ) : null}
        {hasSentFiles && !state.sentFiles.some((file) => file.status === 'sending' || file.status === 'verifying') ? (
          <p className="text-sm text-muted-foreground">
            Paired and ready. Add more files to send directly, or create a share link.
          </p>
        ) : null}

        {state.receivedFiles.length > 0 ? (
          <div className="flex max-h-40 flex-col gap-2 overflow-y-auto rounded-2xl bg-surface p-4">
            <h3 className="text-sm font-semibold">Received</h3>
            {state.receivedFiles.map((file) => (
              <div key={file.id} className="flex items-center gap-2 text-sm">
                <span className="min-w-0 flex-1 truncate" title={file.name}>
                  {file.name} · {formatBytes(file.blob.size)}
                </span>
                <Button
                  type="button"
                  size="icon-sm"
                  variant="outline"
                  aria-label={`Download ${file.name}`}
                  onClick={() => downloadFile(file.name, file.blob)}
                >
                  <Download className="size-4" aria-hidden />
                </Button>
              </div>
            ))}
          </div>
        ) : null}

        <div className="flex flex-wrap items-center gap-2">
          {isHost && onConvertToLink && hasSentFiles ? (
            <Button
              type="button"
              variant="outline"
              onClick={() => {
                setConversionError('')
                setConvertDialogOpen(true)
              }}
              disabled={leaving || savingFiles || convertingToLink}
            >
              <Link2 className="size-4" aria-hidden />
              Create share link
            </Button>
          ) : null}
          <Button
            type="button"
            variant="outline"
            onClick={() => void leave()}
            disabled={leaving || savingFiles || convertingToLink}
            aria-label={isHost ? 'End session' : 'Leave session'}
          >
            <LogOut className="size-4" aria-hidden />
            {isHost ? 'End session' : 'Leave session'}
          </Button>
        </div>
      </div>
      <Button
        type="button"
        variant="outline"
        size="icon-lg"
        className="absolute right-1 bottom-1 z-10 size-14 rounded-full shadow-xl"
        aria-label={state.participants.length > 0 ? 'Send more files' : 'Add files to send when paired'}
        title={state.participants.length > 0 ? 'Send more files' : 'Add files to send when paired'}
        disabled={savingFiles || leaving}
        onClick={() => filesInput.current?.click()}
      >
        <FileUp aria-hidden />
      </Button>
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
            {conversionError ? <Alert tone="danger" role="alert">{conversionError}</Alert> : null}
          </div>
        </ConfirmDialog>
      ) : null}
    </section>
  )
}
