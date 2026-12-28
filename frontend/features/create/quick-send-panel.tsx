'use client'

import { useEffect, useRef, useState } from 'react'
import { Check, Link2, Radio, X } from 'lucide-react'
import { Button } from '@/components/ui/button'
import { ConfirmDialog } from '@/components/ui/confirm-dialog'
import { TextField } from '@/components/ui/field'
import { ApiError, type ApiClient } from '@/lib/api/client'
import { appPath } from '@/lib/config/runtime-config'
import { formatBytes } from '@/lib/format'
import { clearRoomFiles } from '@/lib/session/room-file-storage'
import { useNearby, type NearbyDevice } from '@/lib/nearby/nearby-context'
import { useSessionUi } from '@/lib/session/session-ui-context'
import { LIFETIME_OPTIONS, PIN_PATTERN } from '@/lib/validation'
import { PairingStage } from './pairing-stage'
import { useLiveRoom } from './use-live-room'
import type { ConvertToLinkOptions } from './live-room-panel'
import { PeerSecurityStrip } from './live-room/peer-security'

interface QuickSendPanelProps {
  roomID: string
  roomCode: string
  participantToken: string
  files: File[]
  api: ApiClient
  pinRequired?: boolean
  onConvertToLink: (options: ConvertToLinkOptions) => Promise<void>
  onUpgradeToSession: () => void
  onCancel: () => void
  onComplete: () => void
}

export function QuickSendPanel({
  roomID,
  roomCode,
  participantToken,
  files,
  api,
  pinRequired = false,
  onConvertToLink,
  onUpgradeToSession,
  onCancel,
  onComplete,
}: QuickSendPanelProps) {
  const { clearRoomStorageError } = useSessionUi()
  const { self: nearbySelf, peers: nearbyPeers, sendInvite } = useNearby()
  const { state, disconnect, confirmPeerKey } = useLiveRoom({
    roomID,
    participantToken,
    files,
    selfName: nearbySelf?.name,
    api,
  })
  const [invitedPeerName, setInvitedPeerName] = useState<string | null>(null)
  const [qrValue, setQrValue] = useState('')
  const [busy, setBusy] = useState(false)
  const [upgrading, setUpgrading] = useState(false)
  const [upgradeRequestedBySelf, setUpgradeRequestedBySelf] = useState(false)
  const [decidingUpgrade, setDecidingUpgrade] = useState(false)
  const [completed, setCompleted] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const [convertDialogOpen, setConvertDialogOpen] = useState(false)
  const [conversionLifetime, setConversionLifetime] = useState<number>(LIFETIME_OPTIONS[1].seconds)
  const [conversionPin, setConversionPin] = useState('')
  const [conversionError, setConversionError] = useState('')
  const [convertingToLink, setConvertingToLink] = useState(false)
  const finishing = useRef(false)
  const onCompleteRef = useRef(onComplete)
  onCompleteRef.current = onComplete
  const onCancelRef = useRef(onCancel)
  onCancelRef.current = onCancel
  const onUpgradeRef = useRef(onUpgradeToSession)
  onUpgradeRef.current = onUpgradeToSession

  useEffect(() => {
    const url = new URL(appPath('/receive'), window.location.origin)
    url.hash = `code=${roomCode}`
    setQrValue(url.toString())
  }, [roomCode])

  useEffect(() => {
    if (state.upgradeDeclined) {
      setUpgradeRequestedBySelf(false)
      setUpgrading(false)
    }
  }, [state.upgradeDeclined])

  useEffect(() => {
    if (!state.upgradedToSession || finishing.current) return
    finishing.current = true
    disconnect()
    onUpgradeRef.current()
  }, [disconnect, state.upgradedToSession])

  const upgradePending = upgradeRequestedBySelf || Boolean(state.upgradeRequestFrom)

  const allFilesSent =
    files.length > 0 &&
    state.dataPeers.length > 0 &&
    state.sentFiles.length >= files.length &&
    state.sentFiles.every((entry) => entry.status === 'sent')

  useEffect(() => {
    if (!allFilesSent || finishing.current || upgrading || upgradePending || convertingToLink) return
    finishing.current = true
    setCompleted(true)
    window.setTimeout(() => {
      void (async () => {
        try {
          await api.leaveRoom(roomID, participantToken)
        } catch (err) {
          if (!(err instanceof ApiError) || !['forbidden', 'room_expired', 'room_unavailable'].includes(err.code)) {
            // Best-effort cleanup on auto-complete.
          }
        }
        disconnect()
        try {
          await clearRoomFiles(roomID)
          clearRoomStorageError()
        } catch {
          // Ignore storage cleanup failure after transfer completion.
        }
        onCompleteRef.current()
      })()
    }, 900)
  }, [allFilesSent, api, clearRoomStorageError, convertingToLink, disconnect, participantToken, roomID, upgradePending, upgrading])

  useEffect(() => {
    if (!state.shouldExitRoom || finishing.current || upgrading || convertingToLink) return
    finishing.current = true
    disconnect()
    void clearRoomFiles(roomID).finally(() => {
      clearRoomStorageError()
      onCancelRef.current()
    })
  }, [clearRoomStorageError, convertingToLink, disconnect, roomID, state.shouldExitRoom, upgrading])

  async function handleCancel() {
    if (busy || finishing.current) return
    finishing.current = true
    setBusy(true)
    setError(null)
    disconnect()
    try {
      await api.leaveRoom(roomID, participantToken)
    } catch {
      // Best-effort cleanup on cancel; never trap the user in a canceled quick send.
    }
    try {
      await Promise.race([
        clearRoomFiles(roomID),
        new Promise<void>((resolve) => window.setTimeout(resolve, 1500)),
      ])
      clearRoomStorageError()
    } catch {
      // Ignore cleanup error on cancel.
    }
    onCancel()
  }

  async function handleRequestUpgrade() {
    if (busy || upgrading || upgradeRequestedBySelf || finishing.current) return
    setUpgrading(true)
    setError(null)
    try {
      const result = await api.upgradeRoomToSession(roomID, participantToken, 'request')
      if (result.upgraded) {
        finishing.current = true
        disconnect()
        onUpgradeToSession()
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
    if (decidingUpgrade || finishing.current) return
    setDecidingUpgrade(true)
    setError(null)
    try {
      const result = await api.upgradeRoomToSession(roomID, participantToken, approve ? 'approve' : 'reject')
      if (result.upgraded) {
        finishing.current = true
        disconnect()
        onUpgradeToSession()
      }
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Could not respond to the session request.')
    } finally {
      setDecidingUpgrade(false)
    }
  }

  async function handleConvertToLink() {
    const trimmedPin = conversionPin.trim()
    if (pinRequired && !PIN_PATTERN.test(trimmedPin)) {
      setConversionError('Re-enter the room PIN (4 to 8 digits).')
      return
    }
    if (trimmedPin && !PIN_PATTERN.test(trimmedPin)) {
      setConversionError('PIN must be 4 to 8 digits.')
      return
    }
    finishing.current = true
    setConvertingToLink(true)
    setConversionError('')
    try {
      disconnect()
      await onConvertToLink({
        lifetimeSeconds: conversionLifetime,
        pin: trimmedPin,
      })
      setConvertDialogOpen(false)
    } catch (err) {
      finishing.current = false
      setConversionError(err instanceof Error ? err.message : 'Could not create a share link.')
    } finally {
      setConvertingToLink(false)
    }
  }

  function handleSelectNearbyPeer(peer: NearbyDevice) {
    if (peer.status !== 'available' || completed || state.dataPeers.length > 0 || finishing.current) return
    sendInvite(peer.id, 'quick_send', roomCode, files.length)
    setInvitedPeerName(peer.name)
  }

  const statusText = completed
    ? 'Sent! Finishing up…'
    : upgradeRequestedBySelf
      ? 'Waiting for receiver to accept live session…'
      : state.upgradeDeclined
        ? 'Receiver declined live session.'
        : state.dataPeers.length > 0
          ? 'Sending directly…'
          : state.participants.length > 1
            ? 'Connecting to receiver…'
            : invitedPeerName
              ? `Sent invite to ${invitedPeerName} — waiting for acceptance…`
              : ''

  return (
    <div className="flex min-h-0 flex-1 flex-col gap-3 md:grid md:grid-cols-2 md:items-center md:gap-12">
      <section className="flex shrink-0 flex-col items-center gap-2 md:gap-4">
        <PairingStage
          onChoose={() => {}}
          qrValue={qrValue}
          roomCode={roomCode}
          nearbyPeers={nearbyPeers}
          selfDeviceName={nearbySelf?.name}
          onSelectNearbyPeer={handleSelectNearbyPeer}
        />
      </section>

      <section className="flex min-h-0 flex-1 flex-col justify-between gap-3 md:flex-initial md:justify-start md:gap-4">
        {statusText ? (
          <p role="status" aria-live="polite" className="text-center text-sm font-medium text-muted-foreground md:text-left">
            {statusText}
          </p>
        ) : null}

        <PeerSecurityStrip
          peerIDs={state.participants.filter((id) => id !== state.participantID)}
          security={state.peerSecurity}
          onConfirm={confirmPeerKey}
          label={(id) => state.peerNames[id] ?? 'the other device'}
        />

        {state.upgradeRequestFrom ? (
          <div
            role="alert"
            className="flex flex-wrap items-center justify-between gap-3 rounded-2xl border border-primary/30 bg-surface px-4 py-3"
          >
            <p className="text-sm font-medium text-foreground">
              Receiver wants to keep a live session.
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

        <ul aria-label="Sending items" className="flex min-h-0 flex-1 flex-col gap-2 overflow-y-auto">
          {files.map((file, index) => {
            const progress =
              state.sentFiles[index]?.name === file.name && state.sentFiles[index]?.size === file.size
                ? state.sentFiles[index]
                : state.sentFiles.find((entry) => entry.name === file.name && entry.size === file.size)
            const ratio =
              progress && progress.size > 0
                ? progress.sentBytes >= progress.size
                  ? 100
                  : Math.min(99, Math.floor((progress.sentBytes / progress.size) * 100))
                : 0
            return (
              <li key={`${file.name}-${index}`} className="flex flex-col gap-1.5 rounded-2xl bg-surface p-3">
                <div className="flex items-center gap-3">
                  <span className="min-w-0 flex-1 truncate text-sm text-foreground" title={file.name}>
                    {file.name}
                  </span>
                  <span className="shrink-0 text-xs tabular-nums text-muted-foreground">
                    {progress?.status === 'sent' ? (
                      <span className="inline-flex items-center gap-1 font-medium text-success">
                        <Check className="size-3.5" aria-hidden /> Sent
                      </span>
                    ) : progress?.status === 'verifying' ? (
                      'Verifying…'
                    ) : progress?.status === 'sending' ? (
                      `${ratio}%`
                    ) : progress?.status === 'failed' ? (
                      <span className="text-destructive">Failed</span>
                    ) : (
                      formatBytes(file.size)
                    )}
                  </span>
                </div>
                {progress && (progress.status === 'sending' || progress.status === 'verifying') ? (
                  <div className="h-1.5 w-full overflow-hidden rounded-full bg-muted">
                    <div
                      className="h-full rounded-full bg-primary transition-[width] duration-150 ease-out"
                      style={{ width: `${progress.status === 'verifying' ? 100 : ratio}%` }}
                    />
                  </div>
                ) : null}
              </li>
            )
          })}
        </ul>

        {error || state.error ? (
          <p role="alert" className="text-center text-sm text-destructive md:text-left">
            {error ?? state.error}
          </p>
        ) : null}

        <div className="mb-1 flex shrink-0 items-center gap-2 self-center rounded-full bg-background p-2 neu-raised">
          <Button
            type="button"
            variant="outline"
            size="icon-lg"
            aria-label="Cancel send"
            title="Cancel"
            disabled={busy || upgrading || convertingToLink || completed}
            onClick={() => void handleCancel()}
            className="size-12 rounded-full"
          >
            <X className="size-5" aria-hidden />
          </Button>
          <Button
            type="button"
            variant="outline"
            size="icon-lg"
            aria-label="Create share link"
            title="Switch to share link (same code)"
            disabled={busy || upgrading || convertingToLink || completed}
            onClick={() => {
              setConversionError('')
              setConvertDialogOpen(true)
            }}
            className="size-12 rounded-full"
          >
            <Link2 className="size-5" aria-hidden />
          </Button>
          <Button
            type="button"
            variant="default"
            size="icon-lg"
            aria-label="Connect live session"
            title={upgradeRequestedBySelf ? 'Waiting for receiver to accept…' : 'Request a persistent live session'}
            disabled={busy || upgrading || upgradeRequestedBySelf || convertingToLink || completed}
            onClick={() => void handleRequestUpgrade()}
            className="size-12 rounded-full"
          >
            <Radio className={`size-5 ${upgradeRequestedBySelf ? 'animate-pulse' : ''}`} aria-hidden />
          </Button>
        </div>
        <p className="self-center text-xs text-muted-foreground">
          Cancel · Share link · Connect live session
        </p>
      </section>

      <ConfirmDialog
        open={convertDialogOpen}
        title="Create a share link?"
        confirmLabel="Create share link"
        busy={convertingToLink}
        onConfirm={() => void handleConvertToLink()}
        onClose={() => {
          if (!convertingToLink) setConvertDialogOpen(false)
        }}
      >
        <div className="flex flex-col gap-4">
          <p>
            Quick send ends and your files upload to a share link using the same pairing code.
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
          {pinRequired ? (
            <TextField
              label="PIN"
              type="password"
              inputMode="numeric"
              value={conversionPin}
              onChange={(event) => setConversionPin(event.target.value)}
              placeholder="4 to 8 digits"
            />
          ) : null}
          {conversionError ? <p role="alert" className="text-sm text-destructive">{conversionError}</p> : null}
        </div>
      </ConfirmDialog>
    </div>
  )
}
