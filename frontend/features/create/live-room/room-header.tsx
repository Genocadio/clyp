'use client'

import { Check, ChevronUp, UserPlus, UserRound, X } from 'lucide-react'
import { Button } from '@/components/ui/button'
import type { LiveRoomState } from '../use-live-room'
import { PeerSecurityStrip } from './peer-security'

interface RoomHeaderProps {
  state: LiveRoomState
  isHost: boolean
  roomCode: string
  roomCodeVisible: boolean
  roomCodeCopied: boolean
  peerIDs: string[]
  displayPeerIDs: string[]
  selfVisual: { title: string; className: string }
  peerLabel: (participantID: string) => string
  peerVisual: (participantID: string) => { title: string; className: string }
  peersExpanded: boolean
  setPeersExpanded: (expanded: boolean) => void
  securityShown: boolean
  setSecurityShown: (shown: boolean | ((prev: boolean) => boolean)) => void
  removingPeer: string | null
  busy: boolean
  leaving: boolean
  onLeave: () => void
  onDisconnectPeer: (participantID: string) => void
  onConfirmPeerKey: (participantID: string) => void
  onDecideJoin: (requestID: string, approve: boolean) => void
  onStartAddMemberPress: () => void
  onEndAddMemberPress: () => void
  onAddMemberClick: () => void
}

export function RoomHeader({
  state,
  isHost,
  roomCode,
  roomCodeVisible,
  roomCodeCopied,
  peerIDs,
  displayPeerIDs,
  selfVisual,
  peerLabel,
  peerVisual,
  peersExpanded,
  setPeersExpanded,
  securityShown,
  setSecurityShown,
  removingPeer,
  busy,
  leaving,
  onLeave,
  onDisconnectPeer,
  onConfirmPeerKey,
  onDecideJoin,
  onStartAddMemberPress,
  onEndAddMemberPress,
  onAddMemberClick,
}: RoomHeaderProps) {
  const participantCount = displayPeerIDs.length + 1

  return (
    <header className="relative flex min-h-20 shrink-0 items-center justify-center rounded-full bg-surface px-14 py-3">
      <h2 className="sr-only">Live room</h2>
      <Button
        type="button"
        variant="outline"
        size="icon-lg"
        className="absolute left-3 top-1/2 size-10 -translate-y-1/2 rounded-full"
        aria-label={isHost ? 'End session' : 'Leave session'}
        title={isHost ? 'End session' : 'Leave session'}
        disabled={busy}
        onClick={onLeave}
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
              title={selfVisual.title}
              className={`grid size-11 shrink-0 place-items-center rounded-full border-4 border-background transition-all neu-raised ${selfVisual.className}`}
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
                  onClick={() => onDisconnectPeer(participantID)}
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
                  title={selfVisual.title}
                  className={`grid size-11 place-items-center rounded-full border-4 border-background transition-all neu-raised ${selfVisual.className}`}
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
                  title={selfVisual.title}
                  className={`grid size-11 place-items-center rounded-full border-4 border-background transition-all neu-raised ${selfVisual.className}`}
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
          onConfirm={onConfirmPeerKey}
          open={securityShown}
          onOpenChange={(next) => setSecurityShown(next)}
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
                    onClick={() => onDecideJoin(request.id, true)}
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
                    onClick={() => onDecideJoin(request.id, false)}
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
            <code aria-label="Room code" className="font-mono text-lg font-semibold tracking-wider">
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
        onPointerDown={onStartAddMemberPress}
        onPointerUp={onEndAddMemberPress}
        onPointerLeave={onEndAddMemberPress}
        onPointerCancel={onEndAddMemberPress}
        onContextMenu={(event) => event.preventDefault()}
        onClick={onAddMemberClick}
      >
        <UserPlus className="size-5" aria-hidden />
      </Button>
    </header>
  )
}
