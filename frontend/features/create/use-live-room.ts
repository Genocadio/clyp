'use client'

import { useEffect, useRef, useState, type Dispatch, type SetStateAction } from 'react'
import { ApiError, type ApiClient } from '@/lib/api/client'
import type { RoomJoinRequest } from '@/lib/api/types'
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

const CHUNK_BYTES = 64 * 1024 // Starting DataChannel message size; grows on a fast link
const MIN_CHUNK_BYTES = 16 * 1024
const MAX_CHUNK_BYTES = 256 * 1024 // Must stay at or below MAX_INCOMING_CHUNK_BYTES
const MAX_INCOMING_CHUNK_BYTES = 256 * 1024
const CHUNK_GROWTH_BYTES = 2 * 1024 * 1024 // Clean send bytes needed before the chunk size doubles
const HASH_SLICE_BYTES = 8 * 1024 * 1024 // File hashing reads slices, never the whole file at once
const STALL_TIMEOUT_MS = 20_000 // No buffer drain for this long means the link is dead
const SLAB_BYTES = 2 * 1024 * 1024
const BUFFER_HIGH = 1024 * 1024
const BUFFER_LOW = 256 * 1024
const OPFS_STREAM_THRESHOLD_BYTES = 16 * 1024 * 1024 // Stream to OPFS above 16 MiB for mobile resume
const HTTP_RELAY_TURN_THRESHOLD_BYTES = 4 * 1024 * 1024 // Auto-switch TURN relays >= 4 MiB to HTTP/2 stream
const HTTP_RELAY_FALLBACK_DELAY_MS = 6000
const RESUME_ACK_TIMEOUT_MS = 8000
const RELAY_READY_TIMEOUT_MS = 8000
const MAX_AUTO_RETRIES = 12 // Silent auto-resume attempts before a file is marked failed
const DC_FAILURES_BEFORE_RELAY = 2 // Switch a file to the HTTP relay after repeated WebRTC drops
const RESEND_DELAY_MS = 1000
const INCOMING_STALE_MS = 5 * 60_000 // Keep a paused incoming row visible while the sender reconnects
const ROOM_REJOIN_ATTEMPTS = 60 // Covers the server's 60 s read timeout before we leave the room
const ICE_RESTART_DELAY_MS = 2000 // Try an ICE restart before rebuilding the peer connection
const RELAY_READER_RETRY_DELAY_MS = 400 // Wait for a dropped relay reader to release the stream
const POLL_INTERVAL_MS = 1500
const PEER_DISCONNECT_GRACE_MS = 5000
const ROOM_RECONNECT_GRACE_MS = 90_000

/**
 * Waits until the DataChannel buffer drains below the limit.
 * Returns false when the buffer does not drain in time: the link is stalled.
 */
function waitForBufferLow(channel: RTCDataChannel, limit: number, timeoutMs: number): Promise<boolean> {
  if (channel.readyState !== 'open' || channel.bufferedAmount <= limit) {
    return Promise.resolve(true)
  }
  return new Promise((resolve) => {
    let pollTimer: number | null = null
    let timeoutTimer: number | null = null
    let settled = false
    const onDrained = () => settle(true)
    // A closed or failed channel is handled by the caller's readyState check.
    const onInterrupted = () => settle(true)
    function settle(drained: boolean) {
      if (settled) return
      settled = true
      if (pollTimer !== null) {
        window.clearInterval(pollTimer)
        pollTimer = null
      }
      if (timeoutTimer !== null) {
        window.clearTimeout(timeoutTimer)
        timeoutTimer = null
      }
      channel.removeEventListener('bufferedamountlow', onDrained)
      channel.removeEventListener('close', onInterrupted)
      channel.removeEventListener('error', onInterrupted)
      resolve(drained)
    }
    channel.addEventListener('bufferedamountlow', onDrained)
    channel.addEventListener('close', onInterrupted)
    channel.addEventListener('error', onInterrupted)
    timeoutTimer = window.setTimeout(() => settle(false), timeoutMs)
    // Fallback poll guards against browsers (notably Firefox) occasionally missing bufferedamountlow.
    pollTimer = window.setInterval(() => {
      if (channel.readyState !== 'open' || channel.bufferedAmount <= limit) {
        settle(true)
      }
    }, 50)
  })
}

class RoomRejoinUnavailableError extends Error {
  constructor() {
    super('This room can no longer be rejoined.')
    this.name = 'RoomRejoinUnavailableError'
  }
}

function isRoomUnavailableError(error: unknown): boolean {
  return error instanceof RoomRejoinUnavailableError ||
    (error instanceof ApiError && ['forbidden', 'join_not_found', 'room_expired', 'room_unavailable'].includes(error.code))
}

export interface LiveFileProgress {
  id: string
  name: string
  peerID: string
  size: number
  sentBytes: number
  status: 'sending' | 'verifying' | 'sent' | 'failed'
  startedAt: number
}

export interface IncomingFileProgress {
  id: string
  name: string
  fromID: string
  size: number
  receivedBytes: number
  status: 'receiving' | 'verifying'
  startedAt: number
}

export interface ReceivedLiveFile {
  id: string
  name: string
  fromID: string
  blob: Blob
  sha256: string
  receivedAt?: number
}

export interface LiveRoomState {
  connection: 'connecting' | 'connected' | 'waiting-approval' | 'disconnected'
  shouldExitRoom: boolean
  upgradedToSession: boolean
  upgradeRequestFrom: string | null
  upgradeDeclined: boolean
  participantID: string | null
  participants: string[]
  disconnectedPeers: string[]
  peerNames: Record<string, string>
  dataPeers: string[]
  pendingJoins: RoomJoinRequest[]
  sentFiles: LiveFileProgress[]
  incomingFiles: IncomingFileProgress[]
  receivedFiles: ReceivedLiveFile[]
  error?: string
}

type PeerTransportPath = 'unknown' | 'lan' | 'p2p' | 'turn'

interface PeerState {
  connection: RTCPeerConnection
  channel?: RTCDataChannel
  candidates: RTCIceCandidateInit[]
  sendLock: boolean
  disconnectTimer?: number
  relayFallbackTimer?: number
  httpRelayFallback: boolean
  transportPath: PeerTransportPath
  iceRestarted?: boolean
}

interface PausedIncoming {
  transferKey: string
  name: string
  size: number
  contentType: string
  sha256: string
  offset: number
  savedAt: number
}

interface IncomingTransfer {
  id: string
  partialKey: string
  transferKey: string
  name: string
  size: number
  contentType: string
  sha256: string
  startedAt: number
  chunks: ArrayBuffer[]
  opfsWriter: OpfsTransferWriter | null
  received: number
  sequence: number
  expectingBinary: boolean
  discard: boolean
  hasher: Sha256 | null
}

interface RelayMeta {
  transfer_id: string
  name?: string
  size?: number
  content_type?: string
  sha256?: string
  offset?: number
  status?: string
}

interface TransferTelemetry {
  event: 'path_selected' | 'fallback' | 'started' | 'resumed' | 'completed' | 'paused' | 'failed' | 'ice_restart'
  mode: 'webrtc_lan' | 'webrtc_p2p' | 'webrtc_turn' | 'webrtc_unknown' | 'http_relay'
  transfer_id?: string
  peer_id?: string
  size?: number
  bytes?: number
  resume_offset?: number
  duration_ms?: number
  reason?: string
}

interface RoomSignal {
  type: string
  to?: string
  from?: string
  participant_id?: string
  status?: string
  sdp?: string
  candidate?: RTCIceCandidateInit
  relay?: RelayMeta
  telemetry?: TransferTelemetry
}

function webrtcModeLabel(path: PeerTransportPath): TransferTelemetry['mode'] {
  if (path === 'lan') return 'webrtc_lan'
  if (path === 'p2p') return 'webrtc_p2p'
  if (path === 'turn') return 'webrtc_turn'
  return 'webrtc_unknown'
}

async function detectTransportPath(connection: RTCPeerConnection): Promise<PeerTransportPath> {
  try {
    const stats = await connection.getStats()
    let selectedPairId: string | undefined
    const candidateTypes = new Map<string, string>()
    const pairs: Array<{
      id: string
      state?: string
      nominated?: boolean
      localCandidateId?: string
      remoteCandidateId?: string
    }> = []

    stats.forEach((report) => {
      const rec = report as unknown as Record<string, unknown>
      if (rec.type === 'transport' && typeof rec.selectedCandidatePairId === 'string') {
        selectedPairId = rec.selectedCandidatePairId
      } else if (
        (rec.type === 'local-candidate' || rec.type === 'remote-candidate') &&
        typeof rec.id === 'string' &&
        typeof rec.candidateType === 'string'
      ) {
        candidateTypes.set(rec.id, rec.candidateType)
      } else if (rec.type === 'candidate-pair' && typeof rec.id === 'string') {
        pairs.push({
          id: rec.id,
          state: typeof rec.state === 'string' ? rec.state : undefined,
          nominated: Boolean(rec.nominated),
          localCandidateId: typeof rec.localCandidateId === 'string' ? rec.localCandidateId : undefined,
          remoteCandidateId: typeof rec.remoteCandidateId === 'string' ? rec.remoteCandidateId : undefined,
        })
      }
    })

    const activePair =
      pairs.find((pair) => selectedPairId && pair.id === selectedPairId) ??
      pairs.find((pair) => pair.state === 'succeeded' && pair.nominated) ??
      pairs.find((pair) => pair.state === 'succeeded')
    if (!activePair) return 'unknown'

    const localType = activePair.localCandidateId ? candidateTypes.get(activePair.localCandidateId) : undefined
    const remoteType = activePair.remoteCandidateId ? candidateTypes.get(activePair.remoteCandidateId) : undefined
    if (localType === 'relay' || remoteType === 'relay') return 'turn'
    if (localType === 'host' && remoteType === 'host') return 'lan'
    return 'p2p'
  } catch {
    return 'unknown'
  }
}

// File identity must not include the sender's participant ID: a reconnecting
// sender can get a new ID, and old rows would then appear as duplicates.
function makeFileKey(name: string, size: number, sha256: string): string {
  return sha256 ? `${name}:${size}:${sha256}` : `${name}:${size}`
}

/** Reads the DTLS fingerprint line from an SDP. It stays the same across an ICE restart. */
function sdpFingerprint(sdp: string): string {
  const line = sdp.split(/\r\n|\n/).find((entry) => entry.startsWith('a=fingerprint:'))
  return line ?? ''
}

function makeOpfsKey(roomID: string, name: string, size: number, sha256: string): string {
  let hash = 2166136261
  const input = `${roomID}:${name}:${size}:${sha256}`
  for (let i = 0; i < input.length; i++) {
    hash ^= input.charCodeAt(i)
    hash = Math.imul(hash, 16777619)
  }
  return `resume_${roomID}_${(hash >>> 0).toString(36)}`
}

function uploadViaHttpRelay(
  url: string,
  token: string,
  body: Blob,
  onProgress: (loaded: number) => void,
  signal?: AbortSignal,
): Promise<void> {
  return new Promise((resolve, reject) => {
    if (signal?.aborted) {
      reject(new Error('Relay upload aborted.'))
      return
    }
    const xhr = new XMLHttpRequest()
    signal?.addEventListener('abort', () => xhr.abort(), { once: true })
    xhr.open('PUT', url, true)
    xhr.setRequestHeader('Authorization', `Bearer ${token}`)
    xhr.setRequestHeader('Content-Type', 'application/octet-stream')
    xhr.upload.onprogress = (event) => {
      if (event.lengthComputable || event.loaded > 0) {
        onProgress(Math.min(event.loaded, body.size))
      }
    }
    xhr.onload = () => {
      if (xhr.status >= 200 && xhr.status < 300) {
        onProgress(body.size)
        resolve()
      } else {
        reject(new Error(`Relay upload failed (${xhr.status})`))
      }
    }
    xhr.onerror = () => reject(new Error('Relay upload network error.'))
    xhr.onabort = () => reject(new Error('Relay upload aborted.'))
    xhr.send(body)
  })
}

interface UseLiveRoomOptions {
  roomID: string
  participantToken: string
  files: File[]
  initialReceivedFiles?: ReceivedLiveFile[]
  selfName?: string | null
  api: ApiClient
}

function wait(milliseconds: number): Promise<void> {
  return new Promise((resolve) => window.setTimeout(resolve, milliseconds))
}

function toHex(bytes: ArrayBuffer): string {
  return Array.from(new Uint8Array(bytes), (byte) => byte.toString(16).padStart(2, '0')).join('')
}

function randomTransferID(): string {
  if (typeof globalThis.crypto?.randomUUID === 'function') {
    return globalThis.crypto.randomUUID()
  }
  const bytes = new Uint8Array(16)
  if (typeof globalThis.crypto?.getRandomValues === 'function') {
    globalThis.crypto.getRandomValues(bytes)
  } else {
    for (let i = 0; i < bytes.length; i++) bytes[i] = Math.floor(Math.random() * 256)
  }
  return Array.from(bytes, (b) => b.toString(16).padStart(2, '0')).join('')
}

async function digest(blob: Blob): Promise<string> {
  if (!globalThis.crypto?.subtle) return ''
  return toHex(await crypto.subtle.digest('SHA-256', await blob.arrayBuffer()))
}

/** Hashes a file in slices, so a large file never sits in memory as one buffer. */
async function digestFile(file: Blob): Promise<string> {
  const hasher = new Sha256()
  for (let offset = 0; offset < file.size; offset += HASH_SLICE_BYTES) {
    const end = Math.min(offset + HASH_SLICE_BYTES, file.size)
    hasher.update(new Uint8Array(await file.slice(offset, end).arrayBuffer()))
  }
  return hasher.hex()
}

function updateProgress(
  setState: Dispatch<SetStateAction<LiveRoomState>>,
  id: string,
  update: Partial<LiveFileProgress>,
): void {
  setState((current) => ({
    ...current,
    // Never move the bar backwards: a retry can resume from a slightly lower confirmed offset.
    sentFiles: current.sentFiles.map((file) => {
      if (file.id !== id) return file
      const next = { ...file, ...update }
      if (typeof update.sentBytes === 'number' && update.sentBytes < file.sentBytes) {
        next.sentBytes = file.sentBytes
      }
      return next
    }),
  }))
}

function updateIncomingProgress(
  setState: Dispatch<SetStateAction<LiveRoomState>>,
  id: string,
  update: Partial<IncomingFileProgress>,
): void {
  setState((current) => ({
    ...current,
    incomingFiles: current.incomingFiles.map((file) => (file.id === id ? { ...file, ...update } : file)),
  }))
}

/** Inserts or refreshes an incoming entry so retries of the same file never render as duplicates. */
function upsertIncomingProgress(
  setState: Dispatch<SetStateAction<LiveRoomState>>,
  entry: IncomingFileProgress,
): void {
  setState((current) => {
    const existing = current.incomingFiles.find((file) => file.id === entry.id)
    if (!existing) return { ...current, incomingFiles: [...current.incomingFiles, entry] }
    return {
      ...current,
      incomingFiles: current.incomingFiles.map((file) =>
        file.id === entry.id
          ? {
              ...entry,
              startedAt: existing.startedAt,
              receivedBytes: Math.max(existing.receivedBytes, entry.receivedBytes),
            }
          : file,
      ),
    }
  })
}

function removeIncomingProgress(setState: Dispatch<SetStateAction<LiveRoomState>>, id: string): void {
  setState((current) => ({
    ...current,
    incomingFiles: current.incomingFiles.filter((file) => file.id !== id),
  }))
}

export function useLiveRoom({ roomID, participantToken, files, initialReceivedFiles = [], selfName = null, api }: UseLiveRoomOptions): {
  state: LiveRoomState
  decideJoin: (requestID: string, approve: boolean) => Promise<void>
  retryFile: (fileID: string, peerID: string) => void
  disconnect: () => void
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

  useEffect(() => {
    let active = true
    let socket: WebSocket | null = null
    let reconnectTimer = 0
    let pendingTimer = 0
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
    // Receiver: per-file (sender:name:size) coordination so retries supersede instead of duplicating.
    const pausePromises = new Map<string, Promise<void>>()
    const relayAbortByKey = new Map<string, AbortController>()
    const relayDoneByKey = new Map<string, Promise<void>>()
    const incomingRemovalTimers = new Map<string, number>()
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
          if (description?.sdp) sendSignal({ type: 'offer', to: participantID, sdp: description.sdp })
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
              const readyPromise = waitForRelayReady(transferID)
              const completePromise = waitForRelayComplete(transferID)
              sendSignal({
                type: 'relay_offer',
                to: participantID,
                relay: {
                  transfer_id: transferID,
                  name: file.name,
                  size: file.size,
                  content_type: file.type || 'application/octet-stream',
                  sha256,
                },
              })
              const startOffset = await readyPromise
              if (startOffset === null) {
                throw new Error('Receiver did not accept relay stream.')
              }
              const clampedOffset = Math.max(0, Math.min(startOffset, file.size))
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
              const payload = clampedOffset > 0 ? file.slice(clampedOffset) : file
              const relayUrl = api.roomRelayUrl(roomID, transferID, {
                to: participantID,
                size: payload.size,
                // The server checks this offset against the receiver's resume point.
                offset: clampedOffset,
              })
              await uploadViaHttpRelay(relayUrl, participantToken, payload, (loaded) => {
                const sentBytes = Math.min(clampedOffset + loaded, file.size)
                const now = Date.now()
                if (now - lastProgressUpdateAt >= 100 || sentBytes === file.size) {
                  lastProgressUpdateAt = now
                  updateProgress(setState, progressID, { sentBytes })
                }
              }, relayAbort.signal)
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
              const valid = transfer.discard || !transfer.sha256 || !globalThis.crypto?.subtle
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
      const name = relay.name ?? 'file'
      const size = typeof relay.size === 'number' ? relay.size : 0
      const contentType = relay.content_type || 'application/octet-stream'
      const sha256 = relay.sha256 ?? ''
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
            const resumed = await resumeOpfsTransferWriter(paused.transferKey, name, contentType, paused.offset)
            if (resumed) {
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
        let response: Response | null = null
        for (let attempt = 0; attempt < 4; attempt++) {
          const next = await fetch(api.roomRelayUrl(roomID, transferID, { offset: resumeOffset }), {
            headers: { Authorization: `Bearer ${participantToken}` },
            cache: 'no-store',
            signal: downloadAbort.signal,
          })
          const busyAtSameOffset =
            next.status === 409 && next.headers.get('X-Relay-Offset') === String(resumeOffset)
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
          const buf = new Uint8Array(value).buffer
          hasher?.update(new Uint8Array(buf))
          if (opfsWriter) {
            await opfsWriter.write(buf)
          } else if (!duplicate) {
            chunks.push(buf)
          }
          received += buf.byteLength
          const now = Date.now()
          if (!duplicate && (now - lastProgressAt >= 100 || received >= size)) {
            lastProgressAt = now
            updateIncomingProgress(setState, partialKey, { receivedBytes: Math.min(received, size) })
          }
        }

        if (received !== size) {
          throw new Error('Relayed file stream was incomplete.')
        }
        if (!duplicate) {
          updateIncomingProgress(setState, partialKey, { status: 'verifying', receivedBytes: received })
        }
        const blob: Blob = opfsWriter
          ? await opfsWriter.finish()
          : new Blob(chunks, { type: contentType })
        const valid = duplicate || !sha256 || !globalThis.crypto?.subtle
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
          if (socket?.readyState === WebSocket.OPEN) {
            peer.httpRelayFallback = true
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
              sendSignal({ type: 'offer', to: participantID, sdp: connection.localDescription.sdp })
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
          if (message.participant_id !== selfID) ensurePeer(message.participant_id)
        } else if (message.status === 'left' || message.status === 'removed') {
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
          sendSignal({ type: 'answer', to: message.from, sdp: peer.connection.localDescription.sdp })
        }
      } else if (message.type === 'answer' && message.sdp) {
        await peer.connection.setRemoteDescription({ type: 'answer', sdp: message.sdp })
        for (const candidate of peer.candidates.splice(0)) await peer.connection.addIceCandidate(candidate)
      } else if (message.type === 'candidate' && message.candidate) {
        if (peer.connection.remoteDescription) await peer.connection.addIceCandidate(message.candidate)
        else peer.candidates.push(message.candidate)
      }
    }

    async function pollUntilApproved(requestID: string, statusToken: string): Promise<boolean> {
      setConnection('waiting-approval')
      while (active) {
        const { request } = await api.getRoomJoinStatus(requestID, statusToken)
        if (request.status === 'approved') return true
        if (request.status === 'rejected' || request.status === 'expired') return false
        await wait(POLL_INTERVAL_MS)
      }
      return false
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
      if (!(await pollUntilApproved(rejoin.request.id, rejoin.status_token))) {
        throw new RoomRejoinUnavailableError()
      }
      return (await api.createRoomTicket(roomID, participantToken)).ticket.token
    }

    async function connect() {
      if (!active || opening || intentionalClose) return
      opening = true
      try {
        setConnection('connecting')
        const ice = await api.getRoomICEServers(roomID, participantToken)
        if (!active || intentionalClose) return
        iceServers = ice.ice_servers
        const ticket = await ticketAfterRejoin()
        if (!ticket || !active || intentionalClose) return
        const nextSocket = new WebSocket(api.roomSignalUrl(roomID))
        socket = nextSocket
        nextSocket.onopen = () => {
          nextSocket.send(JSON.stringify({ type: 'authenticate', ticket }))
        }
        nextSocket.onmessage = (event) => {
          try {
            const message = JSON.parse(String(event.data)) as RoomSignal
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
      if (pendingTimer) window.clearInterval(pendingTimer)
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

    pendingTimer = window.setInterval(() => {
      if (socket?.readyState !== WebSocket.OPEN) return
      void api.listRoomJoinRequests(roomID, participantToken)
        .then(({ requests }) => setState((current) => ({ ...current, pendingJoins: requests })))
        .catch((error: unknown) => {
          if (isRoomUnavailableError(error)) {
            exitLiveRoom('This room is no longer available. Returning to room setup…')
          }
        })
    }, POLL_INTERVAL_MS)

    return () => {
      active = false
      intentionalClose = true
      window.clearTimeout(reconnectTimer)
      window.clearInterval(pendingTimer)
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

  return { state, decideJoin, retryFile, disconnect }
}
