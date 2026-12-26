'use client'

import { useEffect, useRef, useState } from 'react'
import { ApiError, type ApiClient } from '@/lib/api/client'
import type { RoomJoinRequest } from '@/lib/api/types'
import { sdpFingerprint as dtlsFingerprintHex } from '@/lib/offline-signal'
import {
  alignPlainOffset,
  canUseE2ee,
  cipherOffset,
  cipherSize,
  derivePeerSession,
  E2EE_FRAME_BYTES,
  frameCount,
  FrameOpener,
  generateRoomKeyPair,
  openMeta,
  sealMeta,
  signFingerprint,
  transferKey as e2eeTransferKey,
  verifyFingerprint,
  type PeerSession,
  type RoomKeyPair,
} from '@/lib/room-e2ee'
import { saveReceivedRoomFile } from '@/lib/session/room-file-storage'
import {
  isOpfsWritableSupported,
  openOpfsTransferWriter,
  removeOpfsTransfer,
  resumeOpfsTransferWriter,
  type OpfsTransferWriter,
} from '@/lib/session/opfs-stream'
import { Sha256 } from '@/lib/session/sha256'
import {
  MAX_DIRECT_BYTES,
  MAX_DIRECT_FILES,
  MAX_DIRECT_FILE_BYTES,
  MAX_IN_MEMORY_DIRECT_BYTES,
} from '@/lib/validation'
import {
  BUFFER_HIGH,
  BUFFER_LOW,
  CHUNK_BYTES,
  CHUNK_GROWTH_BYTES,
  DC_FAILURES_BEFORE_RELAY,
  ENCRYPTION_SETUP_ERROR,
  HTTP_RELAY_FALLBACK_DELAY_MS,
  HTTP_RELAY_TURN_THRESHOLD_BYTES,
  ICE_RESTART_DELAY_MS,
  INCOMING_STALE_MS,
  MAX_AUTO_RETRIES,
  MAX_CHUNK_BYTES,
  MAX_INCOMING_CHUNK_BYTES,
  MIN_CHUNK_BYTES,
  OPFS_STREAM_THRESHOLD_BYTES,
  PEER_DISCONNECT_GRACE_MS,
  POLL_INTERVAL_MS,
  RELAY_READER_RETRY_DELAY_MS,
  RELAY_READY_TIMEOUT_MS,
  RELAY_UPGRADE_MIN_REMAINING_BYTES,
  RESEND_DELAY_MS,
  RESUME_ACK_TIMEOUT_MS,
  ROOM_RECONNECT_GRACE_MS,
  ROOM_REJOIN_ATTEMPTS,
  SLAB_BYTES,
  STALL_TIMEOUT_MS,
  PEER_KEY_WAIT_MS,
} from './live-room/constants'
import { JoinWatchAborted, watchJoinRequest } from '@/lib/room-join-events'
import { RoomRejoinUnavailableError, isRoomUnavailableError } from './live-room/errors'
import {
  removeIncomingProgress,
  updateIncomingProgress,
  updateProgress,
  upsertIncomingProgress,
} from './live-room/progress'
import { plainBytesFor, uploadSealedRelay } from './live-room/e2ee-relay'
import { detectTransportPath, routeForPath, uploadViaHttpRelay, waitForBufferLow, webrtcModeLabel } from './live-room/transport'
import type {
  FallbackReason,
  IncomingTransfer,
  LiveFileProgress,
  LiveRoomState,
  PausedIncoming,
  PeerSecurity,
  PeerState,
  ReceivedLiveFile,
  RelayMeta,
  RoomSignal,
  TransferTelemetry,
} from './live-room/types'
import { digest, digestFile, makeFileKey, makeOpfsKey, randomTransferID, sdpFingerprint, wait } from './live-room/utils'

export type { IncomingFileProgress, LiveFileProgress, LiveRoomState, ReceivedLiveFile } from './live-room/types'

interface UseLiveRoomOptions {
  roomID: string
  participantToken: string
  files: File[]
  initialReceivedFiles?: ReceivedLiveFile[]
  selfName?: string | null
  api: ApiClient
}

export function useLiveRoom({ roomID, participantToken, files, initialReceivedFiles = [], selfName = null, api }: UseLiveRoomOptions): {
  state: LiveRoomState
  decideJoin: (requestID: string, approve: boolean) => Promise<void>
  retryFile: (fileID: string, peerID: string) => void
  disconnect: () => void
  /** The user compared a changed set of emoji and they match. */
  confirmPeerKey: (participantID: string) => void
} {
  const [state, setState] = useState<LiveRoomState>({
    connection: 'connecting',
    shouldExitRoom: false,
    upgradedToSession: false,
    upgradeRequestFrom: null,
    upgradeDeclined: false,
    participantID: null,
    participants: [],
    disconnectedPeers: [],
    peerNames: {},
    dataPeers: [],
    pendingJoins: [],
    sentFiles: [],
    incomingFiles: [],
    receivedFiles: initialReceivedFiles,
    peerSecurity: {},
  })
  const filesRef = useRef(files)
  filesRef.current = files
  const selfNameRef = useRef(selfName)
  selfNameRef.current = selfName
  const refreshFilesRef = useRef<() => void>(() => undefined)
  const retryFileRef = useRef<(fileID: string, peerID: string) => void>(() => undefined)
  const transferProgressRef = useRef(new Map<string, string>())
  const receivedBytesRef = useRef(initialReceivedFiles.reduce((total, file) => total + file.blob.size, 0))
  const receivedCountRef = useRef(initialReceivedFiles.length)
  const receivedFileKeysRef = useRef(new Set(initialReceivedFiles.map((file) => makeFileKey(file.name, file.blob.size, file.sha256))))
  const disconnectRef = useRef<() => void>(() => undefined)
  const confirmPeerKeyRef = useRef<(participantID: string) => void>(() => undefined)

  useEffect(() => {
    let active = true
    let socket: WebSocket | null = null
    let reconnectTimer = 0
    const lifetime = new AbortController()
    let selfID: string | null = null
    let iceServers: RTCIceServer[] = []
    let opening = false
    let intentionalClose = false
    let removedFromRoom = false
    let exitStarted = false
    let everHadTwoParticipants = false
    let soloDeviceTimer: number | null = null
    const peers = new Map<string, PeerState>()
    const connectedParticipants = new Set<string>()
    const sentToPeers = new Set<string>()
    const completedFileKeys = new Set<string>()
    const transferPeerFileKeys = new Map<string, string>()
    const pausedIncoming = new Map<string, PausedIncoming>()
    const resumeWaiters = new Map<string, (offset: number) => void>()
    const relayReadyWaiters = new Map<string, (offset: number) => void>()
    const relayCompleteWaiters = new Map<string, (ok: boolean) => void>()
    const activeRelayDownloads = new Set<string>()
    // Sender: one send loop per participant (survives PeerState restarts) and per-file retry state.
    const sendingParticipants = new Set<string>()
    const resendRequested = new Set<string>()
    const autoRetries = new Map<string, number>()
    const inFlightModes = new Map<string, 'webrtc' | 'http_relay'>()
    const activeRelayUploads = new Set<AbortController>()
    // The relay upload in flight to each participant, so it can move to a direct link mid-file.
    const relayUploadsByPeer = new Map<string, { controller: AbortController; size: number; sent: number; upgraded: boolean }>()
    // Receiver: per-file (sender:name:size) coordination so retries supersede instead of duplicating.
    const pausePromises = new Map<string, Promise<void>>()
    const relayAbortByKey = new Map<string, AbortController>()
    const relayDoneByKey = new Map<string, Promise<void>>()
    const incomingRemovalTimers = new Map<string, number>()
    // End-to-end encryption. Plain transfers are only accepted on plain-HTTP pages
    // (local mode on a LAN address, where WebCrypto is unavailable). On HTTPS both
    // devices load the same origin and can always encrypt, so a peer that does not
    // is treated as a downgrade attempt.
    const allowPlain = window.location.protocol === 'http:'
    const keyPairPromise: Promise<RoomKeyPair | null> = canUseE2ee()
      ? generateRoomKeyPair().catch(() => null)
      : Promise.resolve(null)
    // The first key from a participant is trusted on first use; a later, different
    // key (their page reloaded, or a server swapping it) waits for the user to
    // compare the new emoji before files or a direct link use it.
    const peerSessions = new Map<
      string,
      { publicKey: string; session: Promise<PeerSession | null>; confirmed: boolean; whenConfirmed: Promise<void>; confirm: () => void }
    >()
    const peerKeyWaiters = new Map<string, Set<() => void>>()
    let signalingChain = Promise.resolve()

    function cancelIncomingRemoval(uiID: string) {
      const timer = incomingRemovalTimers.get(uiID)
      if (timer !== undefined) {
        window.clearTimeout(timer)
        incomingRemovalTimers.delete(uiID)
      }
    }

    function scheduleIncomingRemoval(uiID: string) {
      cancelIncomingRemoval(uiID)
      incomingRemovalTimers.set(uiID, window.setTimeout(() => {
        incomingRemovalTimers.delete(uiID)
        removeIncomingProgress(setState, uiID)
      }, INCOMING_STALE_MS))
    }

    function finishIncoming(uiID: string) {
      cancelIncomingRemoval(uiID)
      removeIncomingProgress(setState, uiID)
    }

    /** Stops any older attempt for the same file and waits until its partial data is safely paused. */
    async function supersedeIncoming(partialKey: string) {
      relayAbortByKey.get(partialKey)?.abort()
      const relayDone = relayDoneByKey.get(partialKey)
      if (relayDone) await relayDone
      const pausing = pausePromises.get(partialKey)
      if (pausing) await pausing
    }

    function setConnection(connection: LiveRoomState['connection'], error?: string) {
      if (!active) return
      setState((current) => ({ ...current, connection, error }))
    }

    function exitLiveRoom(message: string) {
      if (!active || exitStarted) return
      exitStarted = true
      intentionalClose = true
      if (reconnectTimer) window.clearTimeout(reconnectTimer)
      if (soloDeviceTimer !== null) window.clearTimeout(soloDeviceTimer)
      soloDeviceTimer = null
      setState((current) => ({
        ...current,
        connection: 'disconnected',
        shouldExitRoom: true,
        error: message,
      }))
      socket?.close()
      for (const participantID of peers.keys()) closePeer(participantID)
    }

    function clearSoloDeviceTimer() {
      if (soloDeviceTimer === null) return
      window.clearTimeout(soloDeviceTimer)
      soloDeviceTimer = null
    }

    function waitForParticipantReconnect() {
      if (!everHadTwoParticipants || connectedParticipants.size >= 2 || soloDeviceTimer !== null) return
      soloDeviceTimer = window.setTimeout(() => {
        soloDeviceTimer = null
        if (active && connectedParticipants.size < 2) {
          exitLiveRoom('The other device did not reconnect. Returning to room setup…')
        }
      }, ROOM_RECONNECT_GRACE_MS)
    }

    async function sendOwnKey(to: string) {
      const keyPair = await keyPairPromise
      if (active) sendSignal({ type: 'key', to, key: keyPair?.publicKey ?? 'none' })
    }

    function handlePeerKey(from: string, key: string) {
      const previous = peerSessions.get(from)
      if (previous?.publicKey === key) return
      const session: Promise<PeerSession | null> =
        key === 'none'
          ? Promise.resolve(null)
          : keyPairPromise.then((own) => (own ? derivePeerSession(own, key, roomID) : null)).catch(() => null)
      const changed = previous !== undefined
      let confirm: () => void = () => undefined
      const whenConfirmed = changed ? new Promise<void>((resolve) => { confirm = resolve }) : Promise.resolve()
      const entry = { publicKey: key, session, confirmed: !changed, whenConfirmed, confirm: () => undefined }
      entry.confirm = () => {
        entry.confirmed = true
        confirm()
      }
      peerSessions.set(from, entry)
      void session.then((resolved) => {
        if (!active || peerSessions.get(from) !== entry) return
        const security: PeerSecurity = resolved
          ? { encrypted: true, sas: resolved.sas, keyChanged: changed }
          : { encrypted: false, reason: allowPlain ? 'plain-http' : 'failed' }
        setState((current) => ({ ...current, peerSecurity: { ...current.peerSecurity, [from]: security } }))
      })
      for (const notify of peerKeyWaiters.get(from) ?? []) notify()
      peerKeyWaiters.delete(from)
    }

    confirmPeerKeyRef.current = (participantID: string) => {
      const entry = peerSessions.get(participantID)
      if (!entry || entry.confirmed) return
      entry.confirm()
      setState((current) => {
        const existing = current.peerSecurity[participantID]
        if (!existing) return current
        return { ...current, peerSecurity: { ...current.peerSecurity, [participantID]: { ...existing, keyChanged: false } } }
      })
    }

    function forgetPeerKey(participantID: string) {
      peerSessions.delete(participantID)
      setState((current) => {
        if (!(participantID in current.peerSecurity)) return current
        const peerSecurity = { ...current.peerSecurity }
        delete peerSecurity[participantID]
        return { ...current, peerSecurity }
      })
    }

    /**
     * The session for sending or accepting files: also waits until a changed key
     * was confirmed by the user, so files never go to an unverified key.
     */
    async function getConfirmedSession(participantID: string): Promise<PeerSession | null> {
      const session = await getPeerSession(participantID)
      const entry = peerSessions.get(participantID)
      if (session && entry && !entry.confirmed) {
        await entry.whenConfirmed
        return peerSessions.get(participantID) === entry && active ? session : null
      }
      return session
    }

    /** The end-to-end session with a peer, waiting briefly for its key. Null: no encryption possible. */
    async function getPeerSession(participantID: string): Promise<PeerSession | null> {
      if (!peerSessions.has(participantID)) {
        await new Promise<void>((resolve) => {
          const waiters = peerKeyWaiters.get(participantID) ?? new Set<() => void>()
          peerKeyWaiters.set(participantID, waiters)
          const done = () => {
            window.clearTimeout(timer)
            waiters.delete(done)
            resolve()
          }
          const timer = window.setTimeout(done, PEER_KEY_WAIT_MS)
          waiters.add(done)
        })
      }
      return (await peerSessions.get(participantID)?.session) ?? null
    }

    /** Sends an offer or answer with an HMAC binding its DTLS fingerprint to the end-to-end key. */
    async function sendDescription(type: 'offer' | 'answer', to: string, sdp: string): Promise<boolean> {
      const session = await getPeerSession(to)
      if (!session && !allowPlain) {
        setConnection('connected', ENCRYPTION_SETUP_ERROR)
        return false
      }
      const fingerprint = dtlsFingerprintHex(sdp)
      const auth = session && fingerprint ? await signFingerprint(session, fingerprint) : undefined
      if (!active) return false
      sendSignal(auth ? { type, to, sdp, auth } : { type, to, sdp })
      return true
    }

    /** True when an offer/answer really comes from the device whose key the emoji show. */
    async function descriptionTrusted(from: string, sdp: string, auth: string | undefined): Promise<boolean> {
      const session = await getPeerSession(from)
      if (!session) return allowPlain && !(await peerSessions.get(from)?.session)
      if (peerSessions.get(from)?.confirmed === false) return false // waits for the user to compare emoji
      const fingerprint = dtlsFingerprintHex(sdp)
      return Boolean(fingerprint && auth && (await verifyFingerprint(session, fingerprint, auth)))
    }

    function sendSignal(signal: Omit<RoomSignal, 'from'>) {
      if (socket?.readyState === WebSocket.OPEN) {
        socket.send(JSON.stringify(signal))
      }
    }

    function reportTransferEvent(telemetry: TransferTelemetry) {
      sendSignal({ type: 'transfer_telemetry', telemetry })
    }

    function updateParticipantList(participantID: string, joined: boolean, waitForReconnect = true) {
      if (joined) connectedParticipants.add(participantID)
      else connectedParticipants.delete(participantID)
      setState((current) => {
        const participants = new Set(current.participants)
        if (joined) participants.add(participantID)
        else participants.delete(participantID)
        return { ...current, participants: Array.from(participants) }
      })
      if (connectedParticipants.size >= 2) {
        everHadTwoParticipants = true
        clearSoloDeviceTimer()
      } else if (waitForReconnect) {
        waitForParticipantReconnect()
      }
    }

    function updateDataPeer(participantID: string, connected: boolean) {
      if (!active) return
      setState((current) => {
        const dataPeers = new Set(current.dataPeers)
        if (connected) dataPeers.add(participantID)
        else dataPeers.delete(participantID)
        return { ...current, dataPeers: Array.from(dataPeers) }
      })
    }

    function closePeer(participantID: string) {
      const peer = peers.get(participantID)
      if (!peer) return
      peers.delete(participantID)
      if (peer.disconnectTimer !== undefined) window.clearTimeout(peer.disconnectTimer)
      if (peer.relayFallbackTimer !== undefined) window.clearTimeout(peer.relayFallbackTimer)
      updateDataPeer(participantID, false)
      peer.channel?.close()
      peer.connection.close()
    }

    function restartPeer(participantID: string, peer: PeerState, reportFailure = false) {
      if (!active || peers.get(participantID) !== peer) return
      if (reportFailure) {
        setState((current) => ({ ...current, error: 'Direct connection failed. Reconnecting…' }))
      }
      closePeer(participantID)
      if (selfID && selfID < participantID) {
        window.setTimeout(() => {
          if (!active || socket?.readyState !== WebSocket.OPEN || peers.has(participantID)) return
          ensurePeer(participantID)
        }, POLL_INTERVAL_MS)
      }
    }

    /**
     * Starts an ICE restart on the live connection. The DataChannel survives,
     * so an open transfer continues after a short pause and keeps its offset.
     */
    function tryIceRestart(participantID: string, peer: PeerState): boolean {
      if (!active || !selfID || selfID >= participantID) return false
      const connection = peer.connection
      if (connection.connectionState === 'closed' || connection.signalingState === 'closed') return false
      if (connection.signalingState !== 'stable') return false
      peer.iceRestarted = true
      try {
        connection.restartIce()
      } catch {
        return false
      }
      reportTransferEvent({
        event: 'ice_restart',
        mode: webrtcModeLabel(peer.transportPath),
        peer_id: participantID,
      })
      void connection.createOffer({ iceRestart: true })
        .then((offer) => connection.setLocalDescription(offer))
        .then(() => {
          if (peers.get(participantID) !== peer) return
          const description = connection.localDescription
          if (description?.sdp) return sendDescription('offer', participantID, description.sdp)
        })
        .catch(() => restartPeer(participantID, peer))
      return true
    }

    function waitForResumeOffset(transferID: string): Promise<number | null> {
      return new Promise((resolve) => {
        const timer = window.setTimeout(() => {
          resumeWaiters.delete(transferID)
          resolve(null)
        }, RESUME_ACK_TIMEOUT_MS)
        resumeWaiters.set(transferID, (offset) => {
          window.clearTimeout(timer)
          resumeWaiters.delete(transferID)
          resolve(offset)
        })
      })
    }

    function waitForRelayReady(transferID: string): Promise<number | null> {
      return new Promise((resolve) => {
        const timer = window.setTimeout(() => {
          relayReadyWaiters.delete(transferID)
          resolve(null)
        }, RELAY_READY_TIMEOUT_MS)
        relayReadyWaiters.set(transferID, (offset) => {
          window.clearTimeout(timer)
          relayReadyWaiters.delete(transferID)
          resolve(offset)
        })
      })
    }

    function waitForRelayComplete(transferID: string): Promise<boolean> {
      return new Promise((resolve) => {
        const timer = window.setTimeout(() => {
          relayCompleteWaiters.delete(transferID)
          resolve(true)
        }, 15_000)
        relayCompleteWaiters.set(transferID, (ok) => {
          window.clearTimeout(timer)
          relayCompleteWaiters.delete(transferID)
          resolve(ok)
        })
      })
    }

    function canSendTo(peer: PeerState | undefined): peer is PeerState {
      if (!peer) return false
      return peer.channel?.readyState === 'open' ||
        (peer.httpRelayFallback && socket?.readyState === WebSocket.OPEN)
    }

    function requestResend(participantID: string) {
      if (!active) return
      if (sendingParticipants.has(participantID)) {
        resendRequested.add(participantID)
        return
      }
      window.setTimeout(() => void sendFilesToPeer(participantID), RESEND_DELAY_MS)
    }

    /** Records a failed attempt; returns true when the file should silently auto-resume. */
    function noteAttemptFailure(peerFileKey: string, progressID: string): boolean {
      const attempts = (autoRetries.get(peerFileKey) ?? 0) + 1
      autoRetries.set(peerFileKey, attempts)
      if (active && attempts <= MAX_AUTO_RETRIES) return true
      updateProgress(setState, progressID, { status: 'failed' })
      return false
    }

    async function sendFilesToPeer(participantID: string, _peerHint?: PeerState) {
      if (!active) return
      // Single-flight per participant: PeerState objects are replaced on reconnect, so a lock on
      // the peer let several loops stream the same file at once (duplicate rows, jumping progress).
      if (sendingParticipants.has(participantID)) {
        resendRequested.add(participantID)
        return
      }
      if (!canSendTo(peers.get(participantID))) return
      sendingParticipants.add(participantID)
      let lastProgressUpdateAt = 0
      try {
        for (const [index, file] of filesRef.current.entries()) {
          const peer = peers.get(participantID)
          if (!active || !canSendTo(peer)) break
          if (peer.channel?.readyState === 'open' && peer.transportPath === 'unknown') {
            peer.transportPath = await detectTransportPath(peer.connection)
          }
          if (file.size > MAX_DIRECT_FILE_BYTES) continue
          const fileID = `${file.name}:${file.size}:${file.lastModified}:${index}`
          const peerFileKey = `${participantID}:${fileID}`
          if (sentToPeers.has(peerFileKey) || completedFileKeys.has(peerFileKey)) continue
          sentToPeers.add(peerFileKey)
          const transferID = randomTransferID()
          const progressID = peerFileKey
          transferProgressRef.current.set(transferID, progressID)
          transferPeerFileKeys.set(transferID, peerFileKey)
          setState((current) => {
            const existing = current.sentFiles.find((entry) => entry.id === progressID)
            const entry: LiveFileProgress = {
              id: progressID,
              name: file.name,
              peerID: participantID,
              size: file.size,
              sentBytes: existing && existing.status !== 'sent' ? existing.sentBytes : 0,
              status: 'sending',
              startedAt: existing?.startedAt ?? Date.now(),
            }
            return {
              ...current,
              sentFiles: existing
                ? current.sentFiles.map((item) => (item.id === progressID ? entry : item))
                : [...current.sentFiles, entry],
            }
          })
          const transferStartedAt = Date.now()
          let activeMode: TransferTelemetry['mode'] = webrtcModeLabel(peer.transportPath)
          const relayAbort = new AbortController()
          let relayUpload: { controller: AbortController; size: number; sent: number; upgraded: boolean } | null = null
          try {
            const sha256 = file.size <= MAX_IN_MEMORY_DIRECT_BYTES ? await digestFile(file) : ''
            const canUseWebRTC = peer.channel?.readyState === 'open'
            const turnSwitch = canUseWebRTC && peer.transportPath === 'turn' && file.size >= HTTP_RELAY_TURN_THRESHOLD_BYTES
            const unstableWebRTC = canUseWebRTC && (autoRetries.get(peerFileKey) ?? 0) >= DC_FAILURES_BEFORE_RELAY
            const preferHttpRelay =
              socket?.readyState === WebSocket.OPEN &&
              (!canUseWebRTC || turnSwitch || unstableWebRTC)

            if (preferHttpRelay) {
              activeMode = 'http_relay'
              const fallbackReason: FallbackReason = unstableWebRTC
                ? 'webrtc_unstable'
                : turnSwitch
                  ? 'turn_large_file'
                  : peer.fallbackReason ?? 'no_direct_link'
              updateProgress(setState, progressID, { route: 'relay', fallbackReason })
              inFlightModes.set(peerFileKey, 'http_relay')
              activeRelayUploads.add(relayAbort)
              if (turnSwitch || unstableWebRTC) {
                reportTransferEvent({
                  event: 'fallback',
                  mode: 'http_relay',
                  transfer_id: transferID,
                  peer_id: participantID,
                  size: file.size,
                  reason: unstableWebRTC ? 'webrtc_unstable' : 'turn_large_file',
                })
              }
              // Seal the relay end to end: the server then sees neither the bytes nor the name.
              const session = await getConfirmedSession(participantID)
              if (!session && !allowPlain) throw new Error(ENCRYPTION_SETUP_ERROR)
              const fileMeta = { name: file.name, content_type: file.type || 'application/octet-stream', sha256 }
              const relayMeta: RelayMeta = session
                ? { transfer_id: transferID, size: file.size, sealed: await sealMeta(session, transferID, fileMeta) }
                : { transfer_id: transferID, size: file.size, ...fileMeta }
              const readyPromise = waitForRelayReady(transferID)
              const completePromise = waitForRelayComplete(transferID)
              sendSignal({ type: 'relay_offer', to: participantID, relay: relayMeta })
              const startOffset = await readyPromise
              if (startOffset === null) {
                throw new Error('Receiver did not accept relay stream.')
              }
              let clampedOffset = Math.max(0, Math.min(startOffset, file.size))
              // Sealed streams resume only on frame boundaries (the receiver already aligns).
              if (session && clampedOffset < file.size) clampedOffset = alignPlainOffset(clampedOffset)
              reportTransferEvent({
                event: clampedOffset > 0 ? 'resumed' : 'started',
                mode: 'http_relay',
                transfer_id: transferID,
                peer_id: participantID,
                size: file.size,
                resume_offset: clampedOffset,
              })
              if (clampedOffset > 0) {
                updateProgress(setState, progressID, { sentBytes: clampedOffset })
              }
              relayUpload = { controller: relayAbort, size: file.size, sent: clampedOffset, upgraded: false }
              relayUploadsByPeer.set(participantID, relayUpload)
              const payload = clampedOffset > 0 ? file.slice(clampedOffset) : file
              const onRelayProgress = (loaded: number) => {
                const sentBytes = Math.min(clampedOffset + loaded, file.size)
                if (relayUpload) relayUpload.sent = sentBytes
                const now = Date.now()
                if (now - lastProgressUpdateAt >= 100 || sentBytes === file.size) {
                  lastProgressUpdateAt = now
                  updateProgress(setState, progressID, { sentBytes })
                }
              }
              if (session) {
                // Offsets and sizes on the server are ciphertext ones.
                const startCipher = cipherOffset(clampedOffset, file.size)
                const relayUrl = api.roomRelayUrl(roomID, transferID, {
                  to: participantID,
                  size: cipherSize(file.size) - startCipher,
                  offset: startCipher,
                })
                const key = await e2eeTransferKey(session, transferID, true)
                await uploadSealedRelay(
                  relayUrl,
                  participantToken,
                  file,
                  key,
                  clampedOffset >= file.size ? frameCount(file.size) : clampedOffset / E2EE_FRAME_BYTES,
                  (cipherLoaded) => onRelayProgress(plainBytesFor(cipherLoaded)),
                  relayAbort.signal,
                )
              } else {
                const relayUrl = api.roomRelayUrl(roomID, transferID, {
                  to: participantID,
                  size: payload.size,
                  // The server checks this offset against the receiver's resume point.
                  offset: clampedOffset,
                })
                await uploadViaHttpRelay(relayUrl, participantToken, payload, onRelayProgress, relayAbort.signal)
              }
              updateProgress(setState, progressID, { status: 'verifying', sentBytes: file.size })
              const ok = await completePromise
              if (!ok) throw new Error('Receiver could not verify relayed file.')
              reportTransferEvent({
                event: 'completed',
                mode: 'http_relay',
                transfer_id: transferID,
                peer_id: participantID,
                size: file.size,
                bytes: payload.size,
                resume_offset: clampedOffset,
                duration_ms: Math.max(1, Date.now() - transferStartedAt),
              })
              completedFileKeys.add(peerFileKey)
              autoRetries.delete(peerFileKey)
              transferPeerFileKeys.delete(transferID)
              transferProgressRef.current.delete(transferID)
              updateProgress(setState, progressID, { status: 'sent', sentBytes: file.size })
              continue
            }

            inFlightModes.set(peerFileKey, 'webrtc')
            updateProgress(setState, progressID, { route: routeForPath(peer.transportPath), fallbackReason: undefined })
            const activeChannel = peer.channel
            if (!activeChannel || activeChannel.readyState !== 'open') {
              throw new Error('Connection interrupted.')
            }
            const resumePromise: Promise<number | null> = file.size >= OPFS_STREAM_THRESHOLD_BYTES
              ? waitForResumeOffset(transferID)
              : Promise.resolve(0)
            activeChannel.send(JSON.stringify({
              type: 'file_start',
              transfer_id: transferID,
              name: file.name,
              size: file.size,
              content_type: file.type || 'application/octet-stream',
              sha256,
              supports_resume: file.size >= OPFS_STREAM_THRESHOLD_BYTES,
            }))
            const confirmedOffset = await resumePromise
            if (confirmedOffset === null) throw new Error('Receiver did not confirm the resume offset.')
            const resumeOffset = Math.max(0, Math.min(confirmedOffset, file.size))
            reportTransferEvent({
              event: resumeOffset > 0 ? 'resumed' : 'started',
              mode: activeMode,
              transfer_id: transferID,
              peer_id: participantID,
              size: file.size,
              resume_offset: resumeOffset,
            })
            updateProgress(setState, progressID, { sentBytes: resumeOffset })
            activeChannel.bufferedAmountLowThreshold = BUFFER_LOW
            const negotiatedMax = peer.connection.sctp?.maxMessageSize
            // Grow toward the negotiated message size, but never past the receiver's limit.
            const maxChunkBytes =
              typeof negotiatedMax === 'number' && Number.isFinite(negotiatedMax) && negotiatedMax >= MIN_CHUNK_BYTES
                ? Math.min(MAX_CHUNK_BYTES, Math.floor(negotiatedMax))
                : CHUNK_BYTES
            let chunkBytes = Math.min(CHUNK_BYTES, maxChunkBytes)
            let unthrottledBytes = 0
            let throttledWindows = 0
            for (let slabOffset = resumeOffset; slabOffset < file.size; slabOffset += SLAB_BYTES) {
              if (!active || activeChannel.readyState !== 'open') throw new Error('Connection interrupted.')
              const slab = await file.slice(slabOffset, Math.min(slabOffset + SLAB_BYTES, file.size)).arrayBuffer()
              for (let sub = 0; sub < slab.byteLength; sub += chunkBytes) {
                if (activeChannel.bufferedAmount > BUFFER_HIGH) {
                  const drained = await waitForBufferLow(activeChannel, BUFFER_LOW, STALL_TIMEOUT_MS)
                  // The buffer stopped draining: treat the link as stalled and resume later.
                  if (!drained) throw new Error('Transfer stalled.')
                  unthrottledBytes = 0
                  throttledWindows++
                  // Two throttled windows in a row mean the chunk size is too big for this link.
                  if (throttledWindows >= 2 && chunkBytes > MIN_CHUNK_BYTES) {
                    chunkBytes = Math.max(MIN_CHUNK_BYTES, Math.floor(chunkBytes / 2))
                    throttledWindows = 0
                  }
                }
                if (!active || activeChannel.readyState !== 'open') throw new Error('Connection interrupted.')
                const end = Math.min(sub + chunkBytes, slab.byteLength)
                activeChannel.send(new Uint8Array(slab, sub, end - sub))
                unthrottledBytes += end - sub
                if (unthrottledBytes >= CHUNK_GROWTH_BYTES) {
                  unthrottledBytes = 0
                  throttledWindows = 0
                  if (chunkBytes < maxChunkBytes) chunkBytes = Math.min(maxChunkBytes, chunkBytes * 2)
                }
                const sentBytes = Math.min(slabOffset + end, file.size)
                const now = Date.now()
                if (now - lastProgressUpdateAt >= 100 || sentBytes === file.size) {
                  lastProgressUpdateAt = now
                  updateProgress(setState, progressID, { sentBytes })
                }
              }
            }
            activeChannel.send(JSON.stringify({ type: 'file_end', transfer_id: transferID }))
            reportTransferEvent({
              event: 'completed',
              mode: activeMode,
              transfer_id: transferID,
              peer_id: participantID,
              size: file.size,
              bytes: file.size - resumeOffset,
              resume_offset: resumeOffset,
              duration_ms: Math.max(1, Date.now() - transferStartedAt),
            })
            updateProgress(setState, progressID, { status: 'verifying' })
          } catch (error) {
            relayAbort.abort()
            if (relayUpload?.upgraded) {
              // Not a failure: the relay upload was stopped to continue over the direct
              // link that just opened. The receiver saved its offset; resend from there.
              resumeWaiters.delete(transferID)
              relayReadyWaiters.delete(transferID)
              relayCompleteWaiters.delete(transferID)
              sentToPeers.delete(peerFileKey)
              transferPeerFileKeys.delete(transferID)
              transferProgressRef.current.delete(transferID)
              resendRequested.add(participantID)
              break
            }
            reportTransferEvent({
              event: 'failed',
              mode: activeMode,
              transfer_id: transferID,
              peer_id: participantID,
              size: file.size,
              duration_ms: Math.max(1, Date.now() - transferStartedAt),
              reason: error instanceof Error ? error.message : 'transfer_failed',
            })
            resumeWaiters.delete(transferID)
            relayReadyWaiters.delete(transferID)
            relayCompleteWaiters.delete(transferID)
            sentToPeers.delete(peerFileKey)
            transferPeerFileKeys.delete(transferID)
            transferProgressRef.current.delete(transferID)
            // Keep the row in 'sending' and auto-resume from the receiver's saved offset.
            if (noteAttemptFailure(peerFileKey, progressID)) resendRequested.add(participantID)
            // Stop the loop: a dropped link would fail every remaining file the same way.
            break
          } finally {
            inFlightModes.delete(peerFileKey)
            activeRelayUploads.delete(relayAbort)
            if (relayUpload && relayUploadsByPeer.get(participantID) === relayUpload) relayUploadsByPeer.delete(participantID)
          }
        }
      } finally {
        sendingParticipants.delete(participantID)
        if (resendRequested.delete(participantID) && active) {
          window.setTimeout(() => void sendFilesToPeer(participantID), RESEND_DELAY_MS)
        }
      }
    }

    /**
     * A direct link opened while a file is still going through the HTTP relay (the relay
     * fallback fires after a few seconds; a slow direct link can open later). On a LAN or
     * P2P path, stop the relay upload so the send loop resumes the file over the direct
     * link from the receiver's saved offset. TURN paths stay on the relay, which is faster.
     * Only large files with at least half left move: a receiver without OPFS restarts at 0.
     */
    function upgradeRelayToDirect(participantID: string, path: PeerState['transportPath']) {
      if (path !== 'lan' && path !== 'p2p') return
      const upload = relayUploadsByPeer.get(participantID)
      if (!upload || upload.upgraded) return
      const remaining = upload.size - upload.sent
      if (upload.size < OPFS_STREAM_THRESHOLD_BYTES) return
      if (remaining < RELAY_UPGRADE_MIN_REMAINING_BYTES || remaining * 2 < upload.size) return
      upload.upgraded = true
      upload.controller.abort()
    }

    function setupDataChannel(participantID: string, peer: PeerState, channel: RTCDataChannel) {
      peer.channel = channel
      channel.binaryType = 'arraybuffer'
      let incoming: IncomingTransfer | null = null
      let receiveChain = Promise.resolve()
      let lastIncomingProgressAt = 0
      channel.onopen = () => {
        if (peer.relayFallbackTimer !== undefined) {
          window.clearTimeout(peer.relayFallbackTimer)
          peer.relayFallbackTimer = undefined
        }
        updateDataPeer(participantID, true)
        setConnection('connected')
        if (selfNameRef.current) {
          try {
            channel.send(JSON.stringify({ type: 'peer_identity', name: selfNameRef.current }))
          } catch {
            // Ignore identity send failure if channel closes immediately.
          }
        }
        void detectTransportPath(peer.connection).then((path) => {
          peer.transportPath = path
          reportTransferEvent({
            event: 'path_selected',
            mode: webrtcModeLabel(path),
            peer_id: participantID,
          })
          upgradeRelayToDirect(participantID, path)
          void sendFilesToPeer(participantID, peer)
        })
      }
      channel.onclose = () => {
        updateDataPeer(participantID, false)
        if (incoming && !incoming.discard) {
          receivedBytesRef.current -= incoming.size
          receivedCountRef.current--
        }
        if (incoming) {
          const pausedTransfer = incoming
          const pausedWriter = pausedTransfer.opfsWriter
          const pauseKey = pausedTransfer.partialKey
          if (pausedWriter && pausedTransfer.received > 0 && pausedTransfer.received < pausedTransfer.size) {
            const pausing = pausedWriter.pause().then((savedOffset) => {
              if (savedOffset > 0 && savedOffset < pausedTransfer.size) {
                reportTransferEvent({
                  event: 'paused',
                  mode: webrtcModeLabel(peer.transportPath),
                  transfer_id: pausedTransfer.id,
                  peer_id: participantID,
                  size: pausedTransfer.size,
                  bytes: savedOffset,
                  reason: 'channel_closed',
                })
                pausedIncoming.set(pauseKey, {
                  transferKey: pausedTransfer.transferKey,
                  name: pausedTransfer.name,
                  size: pausedTransfer.size,
                  contentType: pausedTransfer.contentType,
                  sha256: pausedTransfer.sha256,
                  offset: savedOffset,
                  savedAt: Date.now(),
                })
              }
            }).catch(() => undefined)
            pausePromises.set(pauseKey, pausing)
            void pausing.finally(() => {
              if (pausePromises.get(pauseKey) === pausing) pausePromises.delete(pauseKey)
            })
          } else if (pausedWriter) {
            void pausedWriter.abort()
          }
          // Keep the row (with its progress) while the sender reconnects and resumes.
          if (!pausedTransfer.discard) scheduleIncomingRemoval(pauseKey)
        }
        incoming = null
        for (const [transferID, peerFileKey] of transferPeerFileKeys) {
          if (!peerFileKey.startsWith(`${participantID}:`) || completedFileKeys.has(peerFileKey)) continue
          // Active send loops (WebRTC or HTTP relay) handle their own failure and retry.
          if (inFlightModes.has(peerFileKey)) continue
          // Fully sent but unacknowledged: resend (the receiver resumes from its saved offset).
          sentToPeers.delete(peerFileKey)
          transferPeerFileKeys.delete(transferID)
          const progressID = transferProgressRef.current.get(transferID)
          transferProgressRef.current.delete(transferID)
          if (progressID && noteAttemptFailure(peerFileKey, progressID)) {
            updateProgress(setState, progressID, { status: 'sending' })
          }
        }
        restartPeer(participantID, peer)
      }
      channel.onmessage = (event: MessageEvent<string | ArrayBuffer | Blob>) => {
        receiveChain = receiveChain.then(async () => {
          if (typeof event.data === 'string') {
            const message = JSON.parse(event.data) as Record<string, unknown>
            if (message.type === 'peer_identity' && typeof message.name === 'string') {
              const trimmed = message.name.trim().slice(0, 48)
              if (trimmed) {
                setState((current) => ({
                  ...current,
                  peerNames: { ...current.peerNames, [participantID]: trimmed },
                }))
              }
              return
            }
            if (message.type === 'file_resume' && typeof message.transfer_id === 'string') {
              const resolver = resumeWaiters.get(message.transfer_id)
              if (resolver) {
                const offset = typeof message.offset === 'number' && Number.isFinite(message.offset) && message.offset > 0
                  ? Math.floor(message.offset)
                  : 0
                resolver(offset)
              }
              return
            }
            if (message.type === 'file_start') {
              const fileKey =
                typeof message.name === 'string' && typeof message.size === 'number' && typeof message.sha256 === 'string'
                  ? makeFileKey(message.name, message.size, message.sha256)
                  : ''
              const duplicate = fileKey !== '' && receivedFileKeysRef.current.has(fileKey)
              if (
                incoming ||
                typeof message.transfer_id !== 'string' ||
                typeof message.name !== 'string' ||
                typeof message.size !== 'number' ||
                message.size < 0 ||
                message.size > MAX_DIRECT_FILE_BYTES ||
                (!duplicate && receivedCountRef.current >= MAX_DIRECT_FILES) ||
                (!duplicate && receivedBytesRef.current + message.size > MAX_DIRECT_BYTES) ||
                typeof message.sha256 !== 'string'
              ) {
                throw new Error('Invalid incoming file metadata.')
              }
              const contentType =
                typeof message.content_type === 'string' ? message.content_type : 'application/octet-stream'
              const partialKey = fileKey
              const transferKey = makeOpfsKey(roomID, message.name, message.size, message.sha256)
              // A retry of this file may still be finishing on another path; let it pause first.
              await supersedeIncoming(partialKey)
              cancelIncomingRemoval(partialKey)
              let opfsWriter: OpfsTransferWriter | null = null
              let resumeOffset = 0
              if (!duplicate && message.size >= OPFS_STREAM_THRESHOLD_BYTES) {
                if (isOpfsWritableSupported()) {
                  const paused = pausedIncoming.get(partialKey)
                  if (paused && paused.offset > 0 && paused.offset < message.size && message.supports_resume) {
                    const resumed = await resumeOpfsTransferWriter(
                      paused.transferKey,
                      message.name,
                      contentType,
                      paused.offset,
                    )
                    if (resumed) {
                      opfsWriter = resumed.writer
                      resumeOffset = resumed.offset
                    }
                    pausedIncoming.delete(partialKey)
                  }
                  if (!opfsWriter) {
                    try {
                      opfsWriter = await openOpfsTransferWriter(transferKey, message.name, contentType)
                    } catch {
                      opfsWriter = null
                    }
                  }
                }
                if (!opfsWriter && message.size > 512 * 1024 * 1024) {
                  throw new Error('This browser cannot stream files over 512 MB directly. Try Chrome, Edge, Firefox, or a link upload.')
                }
              }
              // The receiver already has this file: confirm its full size so the sender sends no bytes.
              if (duplicate) resumeOffset = message.size
              if (message.supports_resume) {
                try {
                  channel.send(JSON.stringify({
                    type: 'file_resume',
                    transfer_id: message.transfer_id,
                    offset: resumeOffset,
                  }))
                } catch {
                  // Ignore if channel closed while acknowledging.
                }
              }
              if (!duplicate) {
                receivedBytesRef.current += message.size
                receivedCountRef.current++
              }
              const transfer: IncomingTransfer = {
                id: message.transfer_id,
                partialKey,
                transferKey,
                name: message.name,
                size: message.size,
                contentType,
                sha256: message.sha256,
                startedAt: Date.now(),
                chunks: [],
                opfsWriter,
                received: resumeOffset,
                sequence: 0,
                expectingBinary: false,
                discard: duplicate,
                // A resumed file misses its first bytes here, so it is verified from the blob instead.
                hasher: !duplicate && message.sha256 !== '' && resumeOffset === 0 ? new Sha256() : null,
              }
              incoming = transfer
              if (!duplicate) {
                upsertIncomingProgress(setState, {
                  id: partialKey,
                  name: transfer.name,
                  fromID: participantID,
                  size: transfer.size,
                  receivedBytes: resumeOffset,
                  status: 'receiving',
                  startedAt: transfer.startedAt,
                  route: routeForPath(peer.transportPath),
                })
              }
              return
            }
            if (message.type === 'file_chunk') {
              // Legacy per-chunk metadata frame (kept for backward compatibility).
              if (!incoming || message.transfer_id !== incoming.id) {
                throw new Error('Invalid incoming file chunk.')
              }
              incoming.sequence++
              return
            }
            if (message.type === 'file_end') {
              if (!incoming || message.transfer_id !== incoming.id || incoming.received !== incoming.size) {
                throw new Error('Incoming file was incomplete.')
              }
              const transfer = incoming
              if (!transfer.discard) {
                updateIncomingProgress(setState, transfer.partialKey, { status: 'verifying', receivedBytes: transfer.received })
              }
              const blob: Blob = transfer.opfsWriter
                ? await transfer.opfsWriter.finish()
                : new Blob(transfer.chunks, { type: transfer.contentType })
              const valid = transfer.discard || !transfer.sha256
                ? true
                : transfer.hasher
                  ? transfer.hasher.hex() === transfer.sha256
                  : (await digest(blob)) === transfer.sha256
              if (!valid) {
                if (!transfer.discard) {
                  receivedBytesRef.current -= transfer.size
                  receivedCountRef.current--
                }
                if (!transfer.discard) finishIncoming(transfer.partialKey)
                pausedIncoming.delete(transfer.partialKey)
                incoming = null
                channel.send(JSON.stringify({ type: 'file_error', transfer_id: transfer.id }))
                return
              }
              if (transfer.discard) {
                incoming = null
                channel.send(JSON.stringify({ type: 'file_complete', transfer_id: transfer.id }))
                return
              }
              pausedIncoming.delete(transfer.partialKey)
              const receivedFile = {
                id: transfer.id,
                name: transfer.name,
                fromID: participantID,
                blob,
                sha256: transfer.sha256,
                receivedAt: transfer.startedAt,
              }
              // Track the identity even without a hash; a late resend must not add a second receipt.
              receivedFileKeysRef.current.add(makeFileKey(transfer.name, transfer.size, transfer.sha256))
              cancelIncomingRemoval(transfer.partialKey)
              setState((current) => ({
                ...current,
                incomingFiles: current.incomingFiles.filter((file) => file.id !== transfer.partialKey),
                receivedFiles: [...current.receivedFiles, receivedFile],
              }))
              incoming = null
              channel.send(JSON.stringify({ type: 'file_complete', transfer_id: transfer.id }))
              if (transfer.size <= MAX_IN_MEMORY_DIRECT_BYTES) {
                void saveReceivedRoomFile(roomID, receivedFile).catch(() => {
                  // Best-effort local persistence; do not block live delivery or ACK.
                })
              }
              return
            }
            if (message.type === 'file_complete' || message.type === 'file_error') {
              const progressID = typeof message.transfer_id === 'string'
                ? transferProgressRef.current.get(message.transfer_id)
                : undefined
              if (typeof message.transfer_id === 'string') {
                const peerFileKey = transferPeerFileKeys.get(message.transfer_id)
                if (peerFileKey) {
                  if (message.type === 'file_complete') {
                    completedFileKeys.add(peerFileKey)
                    autoRetries.delete(peerFileKey)
                    if (progressID) updateProgress(setState, progressID, { status: 'sent' })
                  } else {
                    // Checksum mismatch on the receiver: retry from scratch within the auto-retry budget.
                    sentToPeers.delete(peerFileKey)
                    if (progressID && noteAttemptFailure(peerFileKey, progressID)) {
                      updateProgress(setState, progressID, { status: 'sending' })
                      requestResend(participantID)
                    }
                  }
                  transferPeerFileKeys.delete(message.transfer_id)
                }
                transferProgressRef.current.delete(message.transfer_id)
              }
              return
            }
            throw new Error('Unknown file transfer message.')
          }
          if (!incoming) throw new Error('Unexpected binary file chunk.')
          const chunk = event.data instanceof Blob ? await event.data.arrayBuffer() : event.data
          if (
            !(chunk instanceof ArrayBuffer) ||
            chunk.byteLength > MAX_INCOMING_CHUNK_BYTES ||
            incoming.received + chunk.byteLength > incoming.size
          ) {
            throw new Error('Incoming file chunk exceeds its declared size.')
          }
          if (incoming.hasher) incoming.hasher.update(new Uint8Array(chunk))
          if (incoming.opfsWriter) {
            await incoming.opfsWriter.write(chunk)
          } else if (!incoming.discard) {
            incoming.chunks.push(chunk)
          }
          incoming.received += chunk.byteLength
          const now = Date.now()
          if (!incoming.discard && now - lastIncomingProgressAt >= 100) {
            lastIncomingProgressAt = now
            updateIncomingProgress(setState, incoming.partialKey, { receivedBytes: incoming.received })
          }
        }).catch((error: unknown) => {
          if (incoming) {
            if (incoming.opfsWriter) void incoming.opfsWriter.abort()
            pausedIncoming.delete(incoming.partialKey)
            if (!incoming.discard) {
              receivedBytesRef.current -= incoming.size
              receivedCountRef.current--
              scheduleIncomingRemoval(incoming.partialKey)
            }
          }
          incoming = null
          setConnection('connected', error instanceof Error ? error.message : 'File transfer failed.')
          channel.close()
        })
      }
      if (channel.readyState === 'open') void sendFilesToPeer(participantID, peer)
    }

    async function handleRelayOffer(fromID: string, relay: RelayMeta) {
      const transferID = relay.transfer_id
      let session: PeerSession | null = null
      let meta = { name: relay.name ?? 'file', content_type: relay.content_type || 'application/octet-stream', sha256: relay.sha256 ?? '' }
      if (relay.sealed) {
        session = await getConfirmedSession(fromID)
        const opened = session ? await openMeta(session, transferID, relay.sealed).catch(() => null) : null
        if (!opened) {
          sendSignal({ type: 'relay_ack', to: fromID, relay: { transfer_id: transferID, status: 'error' } })
          return
        }
        meta = opened
      } else if (!allowPlain || (await peerSessions.get(fromID)?.session)) {
        // Unsealed relay on an HTTPS page, or from a peer we share keys with: possibly
        // a server stripping encryption (it could also swap the metadata). Refuse.
        sendSignal({ type: 'relay_ack', to: fromID, relay: { transfer_id: transferID, status: 'error' } })
        return
      }
      const name = meta.name.slice(0, 255) || 'file'
      const size = typeof relay.size === 'number' ? relay.size : 0
      const contentType = meta.content_type || 'application/octet-stream'
      const sha256 = meta.sha256
      if (
        !active ||
        activeRelayDownloads.has(transferID) ||
        size < 0 ||
        size > MAX_DIRECT_FILE_BYTES
      ) {
        return
      }
      const fileKey = makeFileKey(name, size, sha256)
      const duplicate = receivedFileKeysRef.current.has(fileKey)
      if (!duplicate && (receivedCountRef.current >= MAX_DIRECT_FILES || receivedBytesRef.current + size > MAX_DIRECT_BYTES)) {
        sendSignal({ type: 'relay_ack', to: fromID, relay: { transfer_id: transferID, status: 'error' } })
        return
      }
      activeRelayDownloads.add(transferID)
      const partialKey = fileKey
      const transferKey = makeOpfsKey(roomID, name, size, sha256)
      let finishRelay: () => void = () => undefined
      const relayDone = new Promise<void>((resolve) => { finishRelay = resolve })
      let opfsWriter: OpfsTransferWriter | null = null
      let resumeOffset = 0
      let hasher: Sha256 | null = null
      const chunks: ArrayBuffer[] = []
      const startedAt = Date.now()
      let received = 0
      let counted = false
      const downloadAbort = new AbortController()

      try {
        // Stop any older attempt of this same file (other path or earlier offer) before resuming.
        await supersedeIncoming(partialKey)
        relayAbortByKey.set(partialKey, downloadAbort)
        relayDoneByKey.set(partialKey, relayDone)
        cancelIncomingRemoval(partialKey)
        if (!duplicate && size >= OPFS_STREAM_THRESHOLD_BYTES && isOpfsWritableSupported()) {
          const paused = pausedIncoming.get(partialKey)
          if (paused && paused.offset > 0 && paused.offset < size) {
            // A sealed stream restarts on a frame boundary: drop the partial frame.
            const target = session ? alignPlainOffset(paused.offset) : paused.offset
            const resumed = await resumeOpfsTransferWriter(paused.transferKey, name, contentType, target)
            if (resumed && session && resumed.offset % E2EE_FRAME_BYTES !== 0) {
              await resumed.writer.abort().catch(() => undefined)
            } else if (resumed) {
              opfsWriter = resumed.writer
              resumeOffset = resumed.offset
            }
            pausedIncoming.delete(partialKey)
          }
          if (!opfsWriter) {
            try {
              opfsWriter = await openOpfsTransferWriter(transferKey, name, contentType)
            } catch {
              opfsWriter = null
            }
          }
        }
        // The receiver already has this file: confirm its full size so the sender uploads no bytes.
        if (duplicate) resumeOffset = size
        received = resumeOffset
        // Hash as the bytes arrive; a resumed stream starts mid-file and is verified from the blob.
        if (!duplicate && sha256 !== '' && resumeOffset === 0) hasher = new Sha256()
        if (!duplicate) {
          receivedBytesRef.current += size
          receivedCountRef.current++
          counted = true
          upsertIncomingProgress(setState, {
            id: partialKey,
            name,
            fromID,
            size,
            receivedBytes: resumeOffset,
            status: 'receiving',
            startedAt,
            route: 'relay',
          })
        }

        sendSignal({
          type: 'relay_ack',
          to: fromID,
          relay: { transfer_id: transferID, offset: resumeOffset, status: 'ready' },
        })

        // A previous reader may still hold the stream for a moment after a drop.
        // The server then answers 409 with the offset it serves from; retry only
        // when that offset is the one we asked for, so no bytes are skipped.
        const relayOffset = session ? cipherOffset(resumeOffset, size) : resumeOffset
        const opener = session
          ? new FrameOpener(
              await e2eeTransferKey(session, transferID, false),
              size,
              resumeOffset >= size ? frameCount(size) : resumeOffset / E2EE_FRAME_BYTES,
            )
          : null
        let response: Response | null = null
        for (let attempt = 0; attempt < 4; attempt++) {
          const next = await fetch(api.roomRelayUrl(roomID, transferID, { offset: relayOffset }), {
            headers: { Authorization: `Bearer ${participantToken}` },
            cache: 'no-store',
            signal: downloadAbort.signal,
          })
          const busyAtSameOffset =
            next.status === 409 && next.headers.get('X-Relay-Offset') === String(relayOffset)
          if (!busyAtSameOffset || attempt === 3) {
            response = next
            break
          }
          await next.body?.cancel().catch(() => undefined)
          await wait(RELAY_READER_RETRY_DELAY_MS)
        }
        if (!response || !response.ok || !response.body) {
          throw new Error(`Relay download failed (${response?.status ?? 0})`)
        }
        const reader = response.body.getReader()
        let lastProgressAt = 0
        while (true) {
          const { done, value } = await reader.read()
          if (done) break
          if (!value || value.byteLength === 0) continue
          const pieces = opener ? await opener.push(value) : [new Uint8Array(value)]
          for (const piece of pieces) {
            const buf = piece.buffer.byteLength === piece.byteLength ? (piece.buffer as ArrayBuffer) : piece.slice().buffer
            hasher?.update(new Uint8Array(buf))
            if (opfsWriter) {
              await opfsWriter.write(buf)
            } else if (!duplicate) {
              chunks.push(buf)
            }
            received += buf.byteLength
          }
          const now = Date.now()
          if (!duplicate && (now - lastProgressAt >= 100 || received >= size)) {
            lastProgressAt = now
            updateIncomingProgress(setState, partialKey, { receivedBytes: Math.min(received, size) })
          }
        }

        if (received !== size || (opener && !opener.complete)) {
          throw new Error('Relayed file stream was incomplete.')
        }
        if (!duplicate) {
          updateIncomingProgress(setState, partialKey, { status: 'verifying', receivedBytes: received })
        }
        const blob: Blob = opfsWriter
          ? await opfsWriter.finish()
          : new Blob(chunks, { type: contentType })
        const valid = duplicate || !sha256
          ? true
          : hasher
            ? hasher.hex() === sha256
            : (await digest(blob)) === sha256
        if (!valid) {
          throw new Error('Relayed file checksum mismatch.')
        }
        pausedIncoming.delete(partialKey)
        if (!duplicate) {
          const receivedFile = {
            id: transferID,
            name,
            fromID,
            blob,
            sha256,
            receivedAt: startedAt,
          }
          // Track the identity even without a hash; a late resend must not add a second receipt.
          receivedFileKeysRef.current.add(fileKey)
          cancelIncomingRemoval(partialKey)
          setState((current) => ({
            ...current,
            incomingFiles: current.incomingFiles.filter((file) => file.id !== partialKey),
            receivedFiles: [...current.receivedFiles, receivedFile],
          }))
          if (size <= MAX_IN_MEMORY_DIRECT_BYTES) {
            void saveReceivedRoomFile(roomID, receivedFile).catch(() => undefined)
          }
        }
        sendSignal({ type: 'relay_ack', to: fromID, relay: { transfer_id: transferID, status: 'complete' } })
      } catch (error) {
        const checksumFailed = error instanceof Error && error.message.includes('checksum')
        if (opfsWriter) {
          if (!checksumFailed && received > 0 && received < size) {
            const savedOffset = await opfsWriter.pause()
            if (savedOffset > 0 && savedOffset < size) {
              pausedIncoming.set(partialKey, {
                transferKey,
                name,
                size,
                contentType,
                sha256,
                offset: savedOffset,
                savedAt: Date.now(),
              })
            }
          } else {
            await opfsWriter.abort().catch(() => undefined)
            pausedIncoming.delete(partialKey)
          }
        }
        if (counted) {
          receivedBytesRef.current -= size
          receivedCountRef.current--
          // Keep the row visible while the sender retries; a superseding attempt reuses it.
          scheduleIncomingRemoval(partialKey)
        }
        sendSignal({ type: 'relay_ack', to: fromID, relay: { transfer_id: transferID, status: 'error' } })
      } finally {
        activeRelayDownloads.delete(transferID)
        if (relayAbortByKey.get(partialKey) === downloadAbort) relayAbortByKey.delete(partialKey)
        if (relayDoneByKey.get(partialKey) === relayDone) relayDoneByKey.delete(partialKey)
        finishRelay()
      }
    }

    function ensurePeer(participantID: string): PeerState | undefined {
      if (!active || !selfID || participantID === selfID) return
      const existing = peers.get(participantID)
      if (existing) return existing
      const connection = new RTCPeerConnection({ iceServers })
      const peer: PeerState = {
        connection,
        candidates: [],
        sendLock: false,
        httpRelayFallback: false,
        transportPath: 'unknown',
      }
      peers.set(participantID, peer)
      peer.relayFallbackTimer = window.setTimeout(() => {
        peer.relayFallbackTimer = undefined
        if (!active || peers.get(participantID) !== peer) return
        if (peer.channel?.readyState !== 'open' && socket?.readyState === WebSocket.OPEN) {
          peer.httpRelayFallback = true
          peer.fallbackReason = 'dc_timeout'
          reportTransferEvent({
            event: 'fallback',
            mode: 'http_relay',
            peer_id: participantID,
            reason: 'dc_timeout',
          })
          updateDataPeer(participantID, true)
          void sendFilesToPeer(participantID, peer)
        }
      }, HTTP_RELAY_FALLBACK_DELAY_MS)
      connection.onicecandidate = (event) => {
        if (event.candidate) {
          sendSignal({ type: 'candidate', to: participantID, candidate: event.candidate.toJSON() })
        }
      }
      connection.ondatachannel = (event) => setupDataChannel(participantID, peer, event.channel)
      let failureHandled = false
      const handleFailure = () => {
        if (failureHandled || peers.get(participantID) !== peer) return
        failureHandled = true
        if (socket?.readyState === WebSocket.OPEN) {
          peer.httpRelayFallback = true
          peer.fallbackReason = 'ice_failed'
          reportTransferEvent({
            event: 'fallback',
            mode: 'http_relay',
            peer_id: participantID,
            reason: 'ice_failed',
          })
          updateDataPeer(participantID, true)
          void sendFilesToPeer(participantID, peer)
        } else {
          reportTransferEvent({
            event: 'failed',
            mode: webrtcModeLabel(peer.transportPath),
            peer_id: participantID,
            reason: 'ice_failed_no_ws',
          })
          restartPeer(participantID, peer, true)
        }
      }
      // ICE reports failure a few seconds before the overall connection state does.
      connection.oniceconnectionstatechange = () => {
        if (connection.iceConnectionState === 'failed') handleFailure()
      }
      connection.onconnectionstatechange = () => {
        if (peers.get(participantID) !== peer) return
        if (connection.connectionState === 'connected') {
          if (peer.disconnectTimer !== undefined) {
            window.clearTimeout(peer.disconnectTimer)
            peer.disconnectTimer = undefined
          }
          peer.iceRestarted = false
          return
        }
        if (connection.connectionState === 'failed') {
          handleFailure()
          return
        }
        if (connection.connectionState === 'disconnected' && peer.disconnectTimer === undefined) {
          peer.disconnectTimer = window.setTimeout(() => {
            peer.disconnectTimer = undefined
            if (peers.get(participantID) !== peer || connection.connectionState !== 'disconnected') return
            // First try an ICE restart on the live connection, then rebuild the peer.
            if (!peer.iceRestarted && tryIceRestart(participantID, peer)) {
              peer.disconnectTimer = window.setTimeout(() => {
                peer.disconnectTimer = undefined
                if (peers.get(participantID) === peer && connection.connectionState !== 'connected') {
                  restartPeer(participantID, peer)
                }
              }, PEER_DISCONNECT_GRACE_MS)
              return
            }
            restartPeer(participantID, peer)
          }, ICE_RESTART_DELAY_MS)
        }
      }
      if (selfID < participantID) {
        const channel = connection.createDataChannel('clyp-transfer', { ordered: true })
        setupDataChannel(participantID, peer, channel)
        void connection.createOffer()
          .then((offer) => connection.setLocalDescription(offer))
          .then(() => {
            if (connection.localDescription?.sdp) {
              return sendDescription('offer', participantID, connection.localDescription.sdp)
            }
          })
          .catch(() => {
            setConnection('connected', 'Could not negotiate a peer connection.')
            restartPeer(participantID, peer)
          })
      }
      return peer
    }

    async function handleSignal(message: RoomSignal) {
      if (message.type === 'join_requests') {
        // Pushed by the server whenever the pending list changes, and on attach.
        const requests = Array.isArray(message.requests) ? message.requests : []
        setState((current) => ({ ...current, pendingJoins: requests }))
        return
      }
      if (message.type === 'peer_status' && message.participant_id) {
        if (message.status === 'removed' && message.participant_id === selfID) {
          removedFromRoom = true
          exitLiveRoom('You were removed from this room. Returning to room setup…')
          return
        }
        if (message.status === 'room_closed') {
          removedFromRoom = true
          exitLiveRoom('The other device left the room. Returning to room setup…')
          return
        }
        if (message.status === 'session_upgraded') {
          setState((current) => ({
            ...current,
            upgradedToSession: true,
            upgradeRequestFrom: null,
            upgradeDeclined: false,
          }))
          return
        }
        if (message.status === 'session_upgrade_requested') {
          setState((current) => ({
            ...current,
            upgradeRequestFrom: message.participant_id ?? 'peer',
            upgradeDeclined: false,
          }))
          return
        }
        if (message.status === 'session_upgrade_declined') {
          setState((current) => ({
            ...current,
            upgradeRequestFrom: null,
            upgradeDeclined: true,
          }))
          return
        }
        if (!selfID) {
          selfID = message.participant_id
        }
        if (message.participant_id === selfID && message.status === 'joined') {
          setState((current) => ({
            ...current,
            participantID: selfID,
            connection: 'connected',
            error: undefined,
          }))
        }
        if (message.status === 'joined') {
          updateParticipantList(message.participant_id, true)
          setState((current) => ({
            ...current,
            disconnectedPeers: current.disconnectedPeers.filter((id) => id !== message.participant_id),
          }))
          if (message.participant_id !== selfID) {
            void sendOwnKey(message.participant_id)
            ensurePeer(message.participant_id)
          }
        } else if (message.status === 'left' || message.status === 'removed') {
          forgetPeerKey(message.participant_id)
          updateParticipantList(message.participant_id, false, false)
          setState((current) => ({
            ...current,
            disconnectedPeers: current.disconnectedPeers.filter((id) => id !== message.participant_id),
          }))
          closePeer(message.participant_id)
          if (connectedParticipants.size < 2) {
            removedFromRoom = true
            exitLiveRoom('The other device left the room. Returning to room setup…')
          }
        } else if (message.status === 'disconnected') {
          updateParticipantList(message.participant_id, false, true)
          if (message.participant_id !== selfID) {
            setState((current) => ({
              ...current,
              disconnectedPeers: current.disconnectedPeers.includes(message.participant_id!)
                ? current.disconnectedPeers
                : [...current.disconnectedPeers, message.participant_id!],
            }))
          }
          closePeer(message.participant_id)
          waitForParticipantReconnect()
        }
        return
      }
      if (!message.from) return
      if (message.type === 'relay_offer' && message.relay) {
        void handleRelayOffer(message.from, message.relay)
        return
      }
      if (message.type === 'relay_ack' && message.relay) {
        const { transfer_id: transferID, offset, status } = message.relay
        if (status === 'ready') {
          const resolver = relayReadyWaiters.get(transferID)
          if (resolver) resolver(typeof offset === 'number' && offset > 0 ? Math.floor(offset) : 0)
        } else if (status === 'complete' || status === 'error') {
          const resolver = relayCompleteWaiters.get(transferID)
          if (resolver) resolver(status === 'complete')
        }
        return
      }
      if ((message.type === 'offer' || message.type === 'answer') && message.sdp) {
        if (!(await descriptionTrusted(message.from, message.sdp, message.auth))) {
          // Someone in between may have swapped the DTLS certificate. Do not connect
          // directly; files still go through the relay, which is sealed end to end.
          reportTransferEvent({ event: 'failed', mode: 'webrtc_unknown', peer_id: message.from, reason: 'dtls_auth_failed' })
          const untrusted = peers.get(message.from)
          if (untrusted) {
            untrusted.httpRelayFallback = true
            untrusted.fallbackReason = 'no_direct_link'
            updateDataPeer(message.from, true)
            void sendFilesToPeer(message.from, untrusted)
          }
          return
        }
      }
      const currentPeer = peers.get(message.from)
      if (message.type === 'offer' && message.sdp && currentPeer) {
        // An ICE restart keeps the same DTLS fingerprint, so answer it on the live
        // connection. A new fingerprint means a new peer connection: rebuild it.
        const localFingerprint = sdpFingerprint(currentPeer.connection.localDescription?.sdp ?? '')
        const offerFingerprint = sdpFingerprint(message.sdp)
        const sameConnection = !localFingerprint || !offerFingerprint || localFingerprint === offerFingerprint
        if (['failed', 'closed'].includes(currentPeer.connection.connectionState) || !sameConnection) {
          closePeer(message.from)
        }
      }
      const peer = ensurePeer(message.from)
      if (!peer) return
      if (message.type === 'offer' && message.sdp) {
        await peer.connection.setRemoteDescription({ type: 'offer', sdp: message.sdp })
        for (const candidate of peer.candidates.splice(0)) await peer.connection.addIceCandidate(candidate)
        const answer = await peer.connection.createAnswer()
        await peer.connection.setLocalDescription(answer)
        if (peer.connection.localDescription?.sdp) {
          await sendDescription('answer', message.from, peer.connection.localDescription.sdp)
        }
      } else if (message.type === 'answer' && message.sdp) {
        await peer.connection.setRemoteDescription({ type: 'answer', sdp: message.sdp })
        for (const candidate of peer.candidates.splice(0)) await peer.connection.addIceCandidate(candidate)
      } else if (message.type === 'candidate' && message.candidate) {
        if (peer.connection.remoteDescription) await peer.connection.addIceCandidate(message.candidate)
        else peer.candidates.push(message.candidate)
      }
    }

    async function waitUntilApproved(requestID: string, statusToken: string): Promise<boolean> {
      setConnection('waiting-approval')
      // Pushed over a WebSocket; stops when the room effect is torn down.
      const outcome = await watchJoinRequest({
        url: api.roomJoinEventsUrl(requestID),
        statusToken,
        signal: lifetime.signal,
        checkOnce: async () => (await api.getRoomJoinStatus(requestID, statusToken)).request,
      }).catch((error: unknown) => {
        if (error instanceof JoinWatchAborted) return null
        throw error
      })
      return outcome?.kind === 'approved'
    }

    async function ticketAfterRejoin(): Promise<string | null> {
      try {
        return (await api.createRoomTicket(roomID, participantToken)).ticket.token
      } catch (error) {
        if (!(error instanceof ApiError) || !['approval_required', 'already_connected'].includes(error.code)) throw error
      }

      let rejoin: { request: RoomJoinRequest; status_token: string } | null = null
      for (let attempt = 0; active && attempt < ROOM_REJOIN_ATTEMPTS; attempt++) {
        try {
          rejoin = await api.requestRoomRejoin(roomID, participantToken)
          break
        } catch (error) {
          if (!(error instanceof ApiError) || error.code !== 'forbidden') throw error
          await wait(POLL_INTERVAL_MS)
        }
      }
      if (!rejoin) throw new RoomRejoinUnavailableError()
      if (!(await waitUntilApproved(rejoin.request.id, rejoin.status_token))) {
        throw new RoomRejoinUnavailableError()
      }
      return (await api.createRoomTicket(roomID, participantToken)).ticket.token
    }

    async function connect() {
      if (!active || opening || intentionalClose) return
      opening = true
      try {
        setConnection('connecting')
        // Fetch ICE servers alongside the ticket instead of before it: one round trip
        // less before signaling starts. The ICE endpoint needs an approved participant,
        // so a failure here (e.g. while a rejoin waits for approval) is retried once
        // after the ticket succeeds; a second failure is handled like before.
        const earlyIce = api.getRoomICEServers(roomID, participantToken).then(
          (response) => response.ice_servers,
          () => null,
        )
        const ticket = await ticketAfterRejoin()
        if (!ticket || !active || intentionalClose) return
        // The ticket proves access, so a failure here is the ICE/TURN service itself.
        // Without servers, peers on one LAN still pair over host candidates, and the
        // relay covers everyone else.
        const ice =
          (await earlyIce) ??
          (await api.getRoomICEServers(roomID, participantToken).then(
            (response) => response.ice_servers,
            () => [] as RTCIceServer[],
          ))
        if (!active || intentionalClose) return
        iceServers = ice
        const nextSocket = new WebSocket(api.roomSignalUrl(roomID))
        socket = nextSocket
        nextSocket.onopen = () => {
          nextSocket.send(JSON.stringify({ type: 'authenticate', ticket }))
        }
        nextSocket.onmessage = (event) => {
          try {
            const message = JSON.parse(String(event.data)) as RoomSignal
            // Keys skip the queue: an offer waiting in the queue for this key would deadlock.
            if (message.type === 'key') {
              if (message.from && typeof message.key === 'string') handlePeerKey(message.from, message.key)
              return
            }
            signalingChain = signalingChain
              .then(() => handleSignal(message))
              .catch(() => {
                if (message.from) {
                  const peer = peers.get(message.from)
                  if (peer) restartPeer(message.from, peer, true)
                }
                setConnection('connected', 'Peer connection setup failed.')
              })
          } catch {
            setConnection('connected', 'Invalid room signaling message.')
          }
        }
        nextSocket.onerror = () => setConnection('disconnected', 'Room connection failed.')
        nextSocket.onclose = (event) => {
          connectedParticipants.clear()
          for (const participantID of peers.keys()) closePeer(participantID)
          setState((current) => ({ ...current, participants: [], dataPeers: [] }))
          for (const [transferID, peerFileKey] of transferPeerFileKeys) {
            if (completedFileKeys.has(peerFileKey)) continue
            sentToPeers.delete(peerFileKey)
            const progressID = transferProgressRef.current.get(transferID)
            if (progressID) updateProgress(setState, progressID, { status: 'failed' })
            transferPeerFileKeys.delete(transferID)
          }
          if (removedFromRoom) {
            setConnection('disconnected', 'You were removed from this room.')
            return
          }
          if (event.code === 1008) {
            exitLiveRoom('Room authorization failed. Returning to room setup…')
            return
          }
          setConnection('disconnected')
          if (active && !intentionalClose) {
            reconnectTimer = window.setTimeout(() => {
              opening = false
              void connect().catch((error: unknown) => {
                setConnection('disconnected', error instanceof Error ? error.message : 'Room connection failed.')
              })
            }, POLL_INTERVAL_MS)
          }
        }
      } catch (error) {
        if (isRoomUnavailableError(error)) {
          exitLiveRoom('This room is no longer available. Returning to room setup…')
          return
        }
        setConnection('disconnected', error instanceof Error ? error.message : 'Room connection failed.')
        const retryable = !(error instanceof ApiError) || error.status === 0 || error.code === 'already_connected'
        if (active && !intentionalClose && retryable) {
          reconnectTimer = window.setTimeout(() => {
            opening = false
            void connect()
          }, POLL_INTERVAL_MS)
        }
      } finally {
        opening = false
      }
    }

    function abortActiveTransfers() {
      for (const controller of activeRelayUploads) controller.abort()
      activeRelayUploads.clear()
      for (const controller of relayAbortByKey.values()) controller.abort()
    }

    function disconnect() {
      intentionalClose = true
      if (reconnectTimer) window.clearTimeout(reconnectTimer)
      clearSoloDeviceTimer()
      abortActiveTransfers()
      socket?.close()
      for (const participantID of peers.keys()) closePeer(participantID)
      setConnection('disconnected')
    }
    disconnectRef.current = disconnect
    refreshFilesRef.current = () => {
      for (const [participantID, peer] of peers) void sendFilesToPeer(participantID, peer)
    }
    retryFileRef.current = (fileID, participantID) => {
      sentToPeers.delete(fileID)
      const peer = peers.get(participantID)
      if (peer && (peer.channel?.readyState === 'open' || (peer.httpRelayFallback && socket?.readyState === WebSocket.OPEN))) {
        updateProgress(setState, fileID, { status: 'sending' })
        void sendFilesToPeer(participantID, peer)
      }
    }
    void connect()

    return () => {
      active = false
      intentionalClose = true
      window.clearTimeout(reconnectTimer)
      lifetime.abort()
      clearSoloDeviceTimer()
      abortActiveTransfers()
      socket?.close()
      for (const participantID of peers.keys()) closePeer(participantID)
      for (const paused of pausedIncoming.values()) {
        void removeOpfsTransfer(paused.transferKey)
      }
      pausedIncoming.clear()
      refreshFilesRef.current = () => undefined
      retryFileRef.current = () => undefined
    }
  }, [api, participantToken, roomID])

  useEffect(() => {
    refreshFilesRef.current()
  }, [files])

  async function decideJoin(requestID: string, approve: boolean) {
    try {
      await api.decideRoomJoin(roomID, requestID, participantToken, approve ? 'approve' : 'reject')
      setState((current) => ({
        ...current,
        pendingJoins: current.pendingJoins.filter((request) => request.id !== requestID),
      }))
    } catch {
      setState((current) => ({ ...current, error: 'Could not update the join request.' }))
    }
  }

  function retryFile(fileID: string, peerID: string) {
    retryFileRef.current(fileID, peerID)
  }

  function disconnect() {
    disconnectRef.current()
  }

  function confirmPeerKey(participantID: string) {
    confirmPeerKeyRef.current(participantID)
  }

  return { state, decideJoin, retryFile, disconnect, confirmPeerKey }
}
