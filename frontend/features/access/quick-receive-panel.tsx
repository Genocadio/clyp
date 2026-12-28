'use client'

import { useEffect, useRef, useState } from 'react'
import { Check, Download, Radio, X } from 'lucide-react'
import { Button } from '@/components/ui/button'
import { ApiError, type ApiClient } from '@/lib/api/client'
import { formatBytes } from '@/lib/format'
import { clearRoomFiles } from '@/lib/session/room-file-storage'
import { useSessionUi } from '@/lib/session/session-ui-context'
import { useLiveRoom, type ReceivedLiveFile } from '@/features/create/use-live-room'
import { PeerSecurityStrip } from '@/features/create/live-room/peer-security'

interface QuickReceivePanelProps {
  roomID: string
  participantToken: string
  api: ApiClient
  onUpgradeToSession: (receivedFiles: ReceivedLiveFile[]) => void
  onDone: () => void
}

function triggerDownload(name: string, blob: Blob) {
  const url = URL.createObjectURL(blob)
  const anchor = document.createElement('a')
  anchor.href = url
  anchor.download = name
  anchor.click()
  window.setTimeout(() => URL.revokeObjectURL(url), 60_000)
}

export function QuickReceivePanel({
  roomID,
  participantToken,
  api,
  onUpgradeToSession,
  onDone,
}: QuickReceivePanelProps) {
  const { clearRoomStorageError } = useSessionUi()
  const { state, disconnect, confirmPeerKey } = useLiveRoom({
    roomID,
    participantToken,
    files: [],
    api,
  })
  const [transferFinished, setTransferFinished] = useState(false)
  const [canceling, setCanceling] = useState(false)
  const [upgrading, setUpgrading] = useState(false)
  const [upgradeRequestedBySelf, setUpgradeRequestedBySelf] = useState(false)
  const [decidingUpgrade, setDecidingUpgrade] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const downloadedIDs = useRef(new Set<string>())
  const upgradedHandled = useRef(false)
  const exitHandled = useRef(false)
  const receivedFilesRef = useRef(state.receivedFiles)
  receivedFilesRef.current = state.receivedFiles
  const onUpgradeRef = useRef(onUpgradeToSession)
  onUpgradeRef.current = onUpgradeToSession
  const onDoneRef = useRef(onDone)
  onDoneRef.current = onDone

  useEffect(() => {
    if (document.activeElement instanceof HTMLElement) {
      document.activeElement.blur()
    }
    window.scrollTo(0, 0)
  }, [])

  useEffect(() => {
    if (state.upgradeDeclined) {
      setUpgradeRequestedBySelf(false)
      setUpgrading(false)
    }
  }, [state.upgradeDeclined])

  // Auto-download each received file once when it arrives.
  useEffect(() => {
    for (const file of state.receivedFiles) {
      if (downloadedIDs.current.has(file.id)) continue
      downloadedIDs.current.add(file.id)
      triggerDownload(file.name, file.blob)
    }
  }, [state.receivedFiles])

  // When mutual upgrade completes, upscale seamlessly into LiveRoomPanel.
  useEffect(() => {
    if (!state.upgradedToSession || upgradedHandled.current) return
    upgradedHandled.current = true
    disconnect()
    onUpgradeRef.current(receivedFilesRef.current)
  }, [disconnect, state.upgradedToSession])

  // When the sender disconnects after delivering files, mark complete immediately.
  useEffect(() => {
    if (transferFinished || upgradedHandled.current) return
    if (state.receivedFiles.length > 0 && state.incomingFiles.length === 0 && state.dataPeers.length === 0) {
      setTransferFinished(true)
    }
  }, [state.dataPeers.length, state.incomingFiles.length, state.receivedFiles.length, transferFinished])

  // When the sender ends the one-shot session after sending, show completion state.
  useEffect(() => {
    if (!state.shouldExitRoom || upgradedHandled.current || exitHandled.current) return
    exitHandled.current = true
    disconnect()
    if (receivedFilesRef.current.length > 0) {
      setTransferFinished(true)
      return
    }
    void clearRoomFiles(roomID).finally(() => {
      clearRoomStorageError()
      onDoneRef.current()
    })
  }, [clearRoomStorageError, disconnect, roomID, state.shouldExitRoom])

  async function handleRequestUpgrade() {
    if (upgrading || upgradeRequestedBySelf || transferFinished || upgradedHandled.current) return
    setUpgrading(true)
    setError(null)
    try {
      const result = await api.upgradeRoomToSession(roomID, participantToken, 'request')
      if (result.upgraded) {
        upgradedHandled.current = true
        disconnect()
        onUpgradeRef.current(receivedFilesRef.current)
        return
      }
      setUpgradeRequestedBySelf(true)
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Could not request a live session.')
    } finally {
      setUpgrading(false)
    }
  }

  async function handleDecideUpgrade(approve: boolean) {
    if (decidingUpgrade || upgradedHandled.current) return
    setDecidingUpgrade(true)
    setError(null)
    try {
      const result = await api.upgradeRoomToSession(roomID, participantToken, approve ? 'approve' : 'reject')
      if (result.upgraded) {
        upgradedHandled.current = true
        disconnect()
        onUpgradeRef.current(receivedFilesRef.current)
      }
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Could not respond to the session request.')
    } finally {
      setDecidingUpgrade(false)
    }
  }

  async function handleDoneOrCancel() {
    if (canceling) return
    setCanceling(true)
    if (!transferFinished && !state.shouldExitRoom) {
      try {
        await api.leaveRoom(roomID, participantToken)
      } catch (err) {
        if (!(err instanceof ApiError) || !['forbidden', 'room_expired', 'room_unavailable'].includes(err.code)) {
          // Best-effort leave on cancel.
        }
      }
    }
    disconnect()
    try {
      await clearRoomFiles(roomID)
      clearRoomStorageError()
    } catch {
      // Ignore cleanup errors.
    }
    onDone()
  }

  const hasActivity = state.incomingFiles.length > 0 || state.receivedFiles.length > 0
  const statusText = transferFinished
    ? 'Transfer complete'
    : upgradeRequestedBySelf
      ? 'Waiting for sender to accept live session…'
      : state.upgradeDeclined
        ? 'Sender declined live session.'
        : state.incomingFiles.length > 0
          ? 'Receiving files…'
          : state.receivedFiles.length > 0
            ? 'Received — finishing up…'
            : state.dataPeers.length > 0
              ? 'Connected — waiting for file…'
              : 'Connecting to sender…'

  return (
    <section className="mx-auto flex min-h-0 w-full max-w-md flex-1 flex-col justify-center gap-6 py-4">
      <div className="flex flex-col items-center gap-3 text-center">
        <div className="grid size-16 place-items-center rounded-full bg-primary/10 text-primary">
          {transferFinished ? (
            <Check className="size-8 text-success" aria-hidden />
          ) : (
            <Download className="size-7 animate-pulse" aria-hidden />
          )}
        </div>
        <h2 role="status" aria-live="polite" className="text-lg font-semibold text-foreground">
          {statusText}
        </h2>
      </div>

      <PeerSecurityStrip
        peerIDs={state.participants.filter((id) => id !== state.participantID)}
        security={state.peerSecurity}
        onConfirm={confirmPeerKey}
        label={(id) => state.peerNames[id] ?? 'the other device'}
      />

      {state.upgradeRequestFrom && !transferFinished ? (
        <div
          role="alert"
          className="flex flex-wrap items-center justify-between gap-3 rounded-2xl border border-primary/30 bg-surface px-4 py-3"
        >
          <p className="text-sm font-medium text-foreground">
            Sender wants to keep a live session.
          </p>
          <div className="flex items-center gap-2">
            <Button
              type="button"
              size="sm"
              disabled={decidingUpgrade}
              onClick={() => void handleDecideUpgrade(true)}
            >
              <Check className="mr-1 size-4" aria-hidden />
              Accept
            </Button>
            <Button
              type="button"
              size="sm"
              variant="outline"
              disabled={decidingUpgrade}
              onClick={() => void handleDecideUpgrade(false)}
            >
              <X className="mr-1 size-4" aria-hidden />
              Decline
            </Button>
          </div>
        </div>
      ) : null}

      {hasActivity ? (
        <ul aria-label="Received items" className="flex min-h-0 flex-col gap-2 overflow-y-auto">
          {state.incomingFiles.map((file) => {
            const ratio =
              file.size > 0
                ? file.receivedBytes >= file.size
                  ? 100
                  : Math.min(99, Math.floor((file.receivedBytes / file.size) * 100))
                : 0
            return (
              <li key={file.id} className="flex flex-col gap-1.5 rounded-2xl bg-surface p-3">
                <div className="flex items-center gap-3">
                  <span className="min-w-0 flex-1 truncate text-sm text-foreground" title={file.name}>
                    {file.name}
                  </span>
                  <span className="shrink-0 text-xs tabular-nums text-muted-foreground">
                    {file.status === 'verifying' ? 'Verifying…' : `${ratio}%`}
                  </span>
                </div>
                <div className="h-1.5 w-full overflow-hidden rounded-full bg-muted">
                  <div
                    className="h-full rounded-full bg-primary transition-[width] duration-150 ease-out"
                    style={{ width: `${file.status === 'verifying' ? 100 : ratio}%` }}
                  />
                </div>
              </li>
            )
          })}
          {state.receivedFiles.map((file) => (
            <li key={file.id} className="flex items-center gap-3 rounded-2xl bg-surface p-3">
              <div className="min-w-0 flex-1">
                <p className="truncate text-sm font-medium text-foreground" title={file.name}>
                  {file.name}
                </p>
                <p className="text-xs text-muted-foreground">{formatBytes(file.blob.size)}</p>
              </div>
              <Button
                type="button"
                variant="outline"
                size="sm"
                onClick={() => triggerDownload(file.name, file.blob)}
              >
                <Download className="mr-1.5 size-4" aria-hidden />
                Download
              </Button>
            </li>
          ))}
        </ul>
      ) : null}

      {error ? (
        <p role="alert" className="text-center text-sm text-destructive">
          {error}
        </p>
      ) : null}

      <div className="flex shrink-0 flex-col items-center gap-2 self-center">
        <div className="mb-1 flex items-center gap-2 rounded-full bg-background p-2 neu-raised">
        {transferFinished ? (
          <Button
            type="button"
            size="icon-lg"
            aria-label="Done"
            title="Done"
            onClick={() => void handleDoneOrCancel()}
            disabled={canceling}
            className="size-12 rounded-full"
          >
            <Check className="size-5" aria-hidden />
          </Button>
        ) : (
          <>
            <Button
              type="button"
              variant="outline"
              size="icon-lg"
              aria-label="Cancel receiving"
              title="Cancel"
              onClick={() => void handleDoneOrCancel()}
              disabled={canceling}
              className="size-12 rounded-full"
            >
              <X className="size-5" aria-hidden />
            </Button>
            <Button
              type="button"
              variant="default"
              size="icon-lg"
              aria-label={upgradeRequestedBySelf ? 'Waiting for sender to accept' : 'Create live session'}
              title={upgradeRequestedBySelf ? 'Waiting for sender to accept…' : 'Request a persistent live session'}
              disabled={upgrading || upgradeRequestedBySelf || state.connection !== 'connected'}
              onClick={() => void handleRequestUpgrade()}
              className="size-12 rounded-full"
            >
              <Radio className={`size-5 ${upgradeRequestedBySelf ? 'animate-pulse' : ''}`} aria-hidden />
            </Button>
          </>
        )}
        </div>
        <p className="text-xs text-muted-foreground">
          {transferFinished ? 'Done' : 'Cancel · Create live session'}
        </p>
      </div>
    </section>
  )
}
