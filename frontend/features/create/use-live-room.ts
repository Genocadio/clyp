'use client'

import { useEffect, useRef, useState } from 'react'
import { ApiError, type ApiClient } from '@/lib/api/client'
import type { RoomJoinRequest } from '@/lib/api/types'
import { JoinWatchAborted, watchJoinRequest } from '@/lib/room-join-events'
import { removeOpfsTransfer } from '@/lib/session/opfs-stream'
import { MAX_DIRECT_FILE_BYTES, MAX_IN_MEMORY_DIRECT_BYTES } from '@/lib/validation'
import {
  DC_FAILURES_BEFORE_RELAY,
  HTTP_RELAY_FALLBACK_DELAY_MS,
  HTTP_RELAY_TURN_THRESHOLD_BYTES,
  ICE_RESTART_DELAY_MS,
  INCOMING_STALE_MS,
  MAX_AUTO_RETRIES,
  PEER_DISCONNECT_GRACE_MS,
  POLL_INTERVAL_MS,
  RELAY_READY_TIMEOUT_MS,
  RESEND_DELAY_MS,
  RESUME_ACK_TIMEOUT_MS,
  ROOM_RECONNECT_GRACE_MS,
  ROOM_REJOIN_ATTEMPTS,
} from './live-room/constants'
import { attachDataChannelHandlers, sendFileOverDataChannel } from './live-room/datachannel-transfer'
import { RoomRejoinUnavailableError, isRoomUnavailableError } from './live-room/errors'
import { PeerSecurityController } from './live-room/peer-security-controller'
import { removeIncomingProgress, updateProgress } from './live-room/progress'
import {
  receiveFileOverRelay,
  sendFileOverRelay,
  upgradeRelayToDirect,
  type ActiveRelayUpload,
} from './live-room/relay-transfer'
import { detectTransportPath, webrtcModeLabel } from './live-room/transport'
import type {
  FallbackReason,
  LiveFileProgress,
  LiveRoomState,
  PausedIncoming,
  PeerState,
  ReceivedLiveFile,
  RoomSignal,
  TransferTelemetry,
} from './live-room/types'
import { digestFile, makeFileKey, randomTransferID, sdpFingerprint, wait } from './live-room/utils'

export type { IncomingFileProgress, LiveFileProgress, LiveRoomState, ReceivedLiveFile } from './live-room/types'

interface UseLiveRoomOptions {
  roomID: string
  participantToken: string
  files: File[]
  initialReceivedFiles?: ReceivedLiveFile[]
  selfName?: string | null
  api: ApiClient
}

function isLocalHttpsHost(): boolean {
  if (typeof window === 'undefined' || window.location.protocol !== 'https:') return false
  const host = window.location.hostname.toLowerCase()
  return (
    host.endsWith('.local') ||
    /^10\./.test(host) ||
    /^192\.168\./.test(host) ||
    /^172\.(1[6-9]|2\d|3[0-1])\./.test(host)
  )
}

export function useLiveRoom({
  roomID,
  participantToken,
  files,
  initialReceivedFiles = [],
  selfName = null,
  api,
}: UseLiveRoomOptions): {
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
  const receivedFileKeysRef = useRef(
    new Set(initialReceivedFiles.map((file) => makeFileKey(file.name, file.blob.size, file.sha256))),
  )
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
    const sendingParticipants = new Set<string>()
    const resendRequested = new Set<string>()
    const autoRetries = new Map<string, number>()
    const inFlightModes = new Map<string, 'webrtc' | 'http_relay'>()
    const activeRelayUploads = new Set<AbortController>()
    const relayUploadsByPeer = new Map<string, ActiveRelayUpload>()
    const pausePromises = new Map<string, Promise<void>>()
    const relayAbortByKey = new Map<string, AbortController>()
    const relayDoneByKey = new Map<string, Promise<void>>()
    const incomingRemovalTimers = new Map<string, number>()
    const allowPlain = window.location.protocol === 'http:'
    let signalingChain = Promise.resolve()

    function sendSignal(signal: Omit<RoomSignal, 'from'>) {
      if (socket?.readyState === WebSocket.OPEN) {
        socket.send(JSON.stringify(signal))
      }
    }

    function setConnection(connection: LiveRoomState['connection'], error?: string) {
      if (!active) return
      setState((current) => ({ ...current, connection, error }))
    }

    const security = new PeerSecurityController({
      roomID,
      allowPlain,
      isActive: () => active,
      sendSignal,
      onPeerSecurity: (participantID, entry) => {
        setState((current) => {
          if (entry === null) {
            if (!(participantID in current.peerSecurity)) return current
            const peerSecurity = { ...current.peerSecurity }
            delete peerSecurity[participantID]
            return { ...current, peerSecurity }
          }
          return { ...current, peerSecurity: { ...current.peerSecurity, [participantID]: entry } }
        })
      },
      onEncryptionError: (message) => setConnection('connected', message),
    })

    confirmPeerKeyRef.current = (participantID: string) => {
      if (!security.confirmPeerKey(participantID)) return
      setState((current) => {
        const existing = current.peerSecurity[participantID]
        if (!existing) return current
        return {
          ...current,
          peerSecurity: { ...current.peerSecurity, [participantID]: { ...existing, keyChanged: false } },
        }
      })
    }

    function cancelIncomingRemoval(uiID: string) {
      const timer = incomingRemovalTimers.get(uiID)
      if (timer !== undefined) {
        window.clearTimeout(timer)
        incomingRemovalTimers.delete(uiID)
      }
    }

    function scheduleIncomingRemoval(uiID: string) {
      cancelIncomingRemoval(uiID)
      incomingRemovalTimers.set(
        uiID,
        window.setTimeout(() => {
          incomingRemovalTimers.delete(uiID)
          removeIncomingProgress(setState, uiID)
        }, INCOMING_STALE_MS),
      )
    }

    function finishIncoming(uiID: string) {
      cancelIncomingRemoval(uiID)
      removeIncomingProgress(setState, uiID)
    }

    async function supersedeIncoming(partialKey: string) {
      relayAbortByKey.get(partialKey)?.abort()
      const relayDone = relayDoneByKey.get(partialKey)
      if (relayDone) await relayDone
      const pausing = pausePromises.get(partialKey)
      if (pausing) await pausing
    }

    function clearSoloDeviceTimer() {
      if (soloDeviceTimer === null) return
      window.clearTimeout(soloDeviceTimer)
      soloDeviceTimer = null
    }

    function exitLiveRoom(message: string) {
      if (!active || exitStarted) return
      exitStarted = true
      intentionalClose = true
      if (reconnectTimer) window.clearTimeout(reconnectTimer)
      clearSoloDeviceTimer()
      setState((current) => ({
        ...current,
        connection: 'disconnected',
        shouldExitRoom: true,
        error: message,
      }))
      socket?.close()
      for (const participantID of peers.keys()) closePeer(participantID)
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
      void connection
        .createOffer({ iceRestart: true })
        .then((offer) => connection.setLocalDescription(offer))
        .then(() => {
          if (peers.get(participantID) !== peer) return
          const description = connection.localDescription
          if (description?.sdp) return security.sendDescription('offer', participantID, description.sdp)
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
      return peer.channel?.readyState === 'open' || (peer.httpRelayFallback && socket?.readyState === WebSocket.OPEN)
    }

    function requestResend(participantID: string) {
      if (!active) return
      if (sendingParticipants.has(participantID)) {
        resendRequested.add(participantID)
        return
      }
      window.setTimeout(() => void sendFilesToPeer(participantID), RESEND_DELAY_MS)
    }

    function noteAttemptFailure(peerFileKey: string, progressID: string): boolean {
      const attempts = (autoRetries.get(peerFileKey) ?? 0) + 1
      autoRetries.set(peerFileKey, attempts)
      if (active && attempts <= MAX_AUTO_RETRIES) return true
      updateProgress(setState, progressID, { status: 'failed' })
      return false
    }

    async function sendFilesToPeer(participantID: string, _peerHint?: PeerState) {
      if (!active) return
      if (sendingParticipants.has(participantID)) {
        resendRequested.add(participantID)
        return
      }
      if (!canSendTo(peers.get(participantID))) return
      sendingParticipants.add(participantID)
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
          let relayUpload: ActiveRelayUpload | null = null
          try {
            const sha256 = file.size <= MAX_IN_MEMORY_DIRECT_BYTES ? await digestFile(file) : ''
            const canUseWebRTC = peer.channel?.readyState === 'open'
            const turnSwitch =
              canUseWebRTC && peer.transportPath === 'turn' && file.size >= HTTP_RELAY_TURN_THRESHOLD_BYTES
            const unstableWebRTC = canUseWebRTC && (autoRetries.get(peerFileKey) ?? 0) >= DC_FAILURES_BEFORE_RELAY
            const preferHttpRelay = socket?.readyState === WebSocket.OPEN && (!canUseWebRTC || turnSwitch || unstableWebRTC)

            if (preferHttpRelay) {
              activeMode = 'http_relay'
              const fallbackReason: FallbackReason = unstableWebRTC
                ? 'webrtc_unstable'
                : turnSwitch
                  ? 'turn_large_file'
                  : peer.fallbackReason ?? 'no_direct_link'
              inFlightModes.set(peerFileKey, 'http_relay')
              activeRelayUploads.add(relayAbort)
              await sendFileOverRelay({
                api,
                roomID,
                participantToken,
                file,
                sha256,
                transferID,
                progressID,
                participantID,
                fallbackReason,
                turnSwitch,
                unstableWebRTC,
                allowPlain,
                transferStartedAt,
                relayAbort,
                security,
                relayUploadsByPeer,
                sendSignal,
                waitForRelayReady,
                waitForRelayComplete,
                reportTransferEvent,
                setState,
                onUploadTracked: (tracked) => {
                  relayUpload = tracked
                },
              })
              completedFileKeys.add(peerFileKey)
              autoRetries.delete(peerFileKey)
              transferPeerFileKeys.delete(transferID)
              transferProgressRef.current.delete(transferID)
              updateProgress(setState, progressID, { status: 'sent', sentBytes: file.size })
              continue
            }

            inFlightModes.set(peerFileKey, 'webrtc')
            await sendFileOverDataChannel({
              file,
              sha256,
              transferID,
              progressID,
              participantID,
              peer,
              activeMode,
              transferStartedAt,
              isActive: () => active,
              waitForResumeOffset,
              reportTransferEvent,
              setState,
            })
          } catch (error) {
            relayAbort.abort()
            if (relayUpload && (relayUpload as ActiveRelayUpload).upgraded) {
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
            if (noteAttemptFailure(peerFileKey, progressID)) resendRequested.add(participantID)
            break
          } finally {
            inFlightModes.delete(peerFileKey)
            activeRelayUploads.delete(relayAbort)
            if (relayUpload && relayUploadsByPeer.get(participantID) === relayUpload) {
              relayUploadsByPeer.delete(participantID)
            }
          }
        }
      } finally {
        sendingParticipants.delete(participantID)
        if (resendRequested.delete(participantID) && active) {
          window.setTimeout(() => void sendFilesToPeer(participantID), RESEND_DELAY_MS)
        }
      }
    }

    function setupDataChannel(participantID: string, peer: PeerState, channel: RTCDataChannel) {
      attachDataChannelHandlers({
        roomID,
        participantID,
        peer,
        channel,
        selfNameRef,
        receivedBytesRef,
        receivedCountRef,
        receivedFileKeysRef,
        transferProgressRef,
        sentToPeers,
        completedFileKeys,
        autoRetries,
        transferPeerFileKeys,
        inFlightModes,
        pausedIncoming,
        pausePromises,
        resumeWaiters,
        setState,
        setConnection,
        updateDataPeer,
        reportTransferEvent,
        upgradeRelayToDirect: (peerID, path) => upgradeRelayToDirect(relayUploadsByPeer, peerID, path),
        sendFilesToPeer,
        noteAttemptFailure,
        requestResend,
        restartPeer,
        supersedeIncoming,
        cancelIncomingRemoval,
        scheduleIncomingRemoval,
        finishIncoming,
      })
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
        void connection
          .createOffer()
          .then((offer) => connection.setLocalDescription(offer))
          .then(() => {
            if (connection.localDescription?.sdp) {
              return security.sendDescription('offer', participantID, connection.localDescription.sdp)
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
            void security.initiateWithPeer(message.participant_id)
            ensurePeer(message.participant_id)
          }
        } else if (message.status === 'left' || message.status === 'removed') {
          security.forgetPeer(message.participant_id)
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
          security.resetConnectionState(message.participant_id)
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
        void receiveFileOverRelay({
          api,
          roomID,
          participantToken,
          fromID: message.from,
          relay: message.relay,
          allowPlain,
          isActive: () => active,
          security,
          activeRelayDownloads,
          pausedIncoming,
          relayAbortByKey,
          relayDoneByKey,
          receivedBytesRef,
          receivedCountRef,
          receivedFileKeysRef,
          setState,
          sendSignal,
          supersedeIncoming,
          cancelIncomingRemoval,
          scheduleIncomingRemoval,
        })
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
        if (!(await security.descriptionTrusted(message.from, message.sdp, message.auth))) {
          reportTransferEvent({
            event: 'failed',
            mode: 'webrtc_unknown',
            peer_id: message.from,
            reason: 'dtls_auth_failed',
          })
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
          await security.sendDescription('answer', message.from, peer.connection.localDescription.sdp)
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
        const earlyIce = api.getRoomICEServers(roomID, participantToken).then(
          (response) => response.ice_servers,
          () => null,
        )
        const ticket = await ticketAfterRejoin()
        if (!ticket || !active || intentionalClose) return
        const ice =
          (await earlyIce) ??
          (await api.getRoomICEServers(roomID, participantToken).then(
            (response) => response.ice_servers,
            () => [] as RTCIceServer[],
          ))
        if (!active || intentionalClose) return
        iceServers = ice
        let wsOpened = false
        const nextSocket = new WebSocket(api.roomSignalUrl(roomID))
        socket = nextSocket
        nextSocket.onopen = () => {
          wsOpened = true
          nextSocket.send(JSON.stringify({ type: 'authenticate', ticket }))
        }
        nextSocket.onmessage = (event) => {
          try {
            const message = JSON.parse(String(event.data)) as RoomSignal
            // Commitments and keys skip the queue: an offer waiting for them would deadlock.
            if (message.type === 'key_commit') {
              if (message.from && typeof message.key === 'string') {
                void security.handlePeerCommit(message.from, message.key)
              }
              return
            }
            if (message.type === 'key') {
              if (message.from && typeof message.key === 'string') security.handlePeerKey(message.from, message.key)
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
          const certHint =
            !wsOpened && event.code === 1006 && isLocalHttpsHost()
              ? 'Live connection could not open over HTTPS. If you accepted a self-signed certificate (especially on iOS Safari), reload this page once and try again.'
              : undefined
          setConnection('disconnected', certHint)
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
      if (
        peer &&
        (peer.channel?.readyState === 'open' || (peer.httpRelayFallback && socket?.readyState === WebSocket.OPEN))
      ) {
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
