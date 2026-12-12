'use client'

import { useEffect, useRef, useState, type Dispatch, type SetStateAction } from 'react'
import { ApiError, type ApiClient } from '@/lib/api/client'
import type { RoomJoinRequest } from '@/lib/api/types'
import { saveReceivedRoomFile } from '@/lib/session/room-file-storage'
import {
  isOpfsWritableSupported,
  openOpfsTransferWriter,
  type OpfsTransferWriter,
} from '@/lib/session/opfs-stream'
import {
  MAX_DIRECT_BYTES,
  MAX_DIRECT_FILES,
  MAX_DIRECT_FILE_BYTES,
  MAX_IN_MEMORY_DIRECT_BYTES,
} from '@/lib/validation'

const CHUNK_BYTES = 32 * 1024
const MIN_CHUNK_BYTES = 16 * 1024
const MAX_INCOMING_CHUNK_BYTES = 256 * 1024
const SLAB_BYTES = 2 * 1024 * 1024
const BUFFER_HIGH = 1024 * 1024
const BUFFER_LOW = 256 * 1024
const POLL_INTERVAL_MS = 1500
const PEER_DISCONNECT_GRACE_MS = 5000
const ROOM_RECONNECT_GRACE_MS = 30_000

function waitForBufferLow(channel: RTCDataChannel, limit: number): Promise<void> {
  if (channel.readyState !== 'open' || channel.bufferedAmount <= limit) {
    return Promise.resolve()
  }
  return new Promise((resolve) => {
    let pollTimer: number | null = null
    const cleanup = () => {
      if (pollTimer !== null) {
        window.clearInterval(pollTimer)
        pollTimer = null
      }
      channel.removeEventListener('bufferedamountlow', onDone)
      channel.removeEventListener('close', onDone)
      channel.removeEventListener('error', onDone)
    }
    const onDone = () => {
      cleanup()
      resolve()
    }
    channel.addEventListener('bufferedamountlow', onDone)
    channel.addEventListener('close', onDone)
    channel.addEventListener('error', onDone)
    // Fallback poll guards against browsers (notably Firefox) occasionally missing bufferedamountlow.
    pollTimer = window.setInterval(() => {
      if (channel.readyState !== 'open' || channel.bufferedAmount <= limit) {
        onDone()
      }
    }, 50)
    if (channel.readyState !== 'open' || channel.bufferedAmount <= limit) {
      cleanup()
      resolve()
    }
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

interface PeerState {
  connection: RTCPeerConnection
  channel?: RTCDataChannel
  candidates: RTCIceCandidateInit[]
  sendLock: boolean
  disconnectTimer?: number
}

interface IncomingTransfer {
  id: string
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
}

interface RoomSignal {
  type: string
  to?: string
  from?: string
  participant_id?: string
  status?: string
  sdp?: string
  candidate?: RTCIceCandidateInit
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

function updateProgress(
  setState: Dispatch<SetStateAction<LiveRoomState>>,
  id: string,
  update: Partial<LiveFileProgress>,
): void {
  setState((current) => ({
    ...current,
    sentFiles: current.sentFiles.map((file) => (file.id === id ? { ...file, ...update } : file)),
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
  const receivedFileHashesRef = useRef(new Set(initialReceivedFiles.map((file) => `${file.name}:${file.blob.size}:${file.sha256}`)))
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
    let signalingChain = Promise.resolve()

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

    async function sendFilesToPeer(participantID: string, peer: PeerState) {
      const channel = peer.channel
      if (!channel || channel.readyState !== 'open' || peer.sendLock) return
      peer.sendLock = true
      let lastProgressUpdateAt = 0
      try {
        for (const [index, file] of filesRef.current.entries()) {
          if (file.size > MAX_DIRECT_FILE_BYTES) continue
          const fileID = `${file.name}:${file.size}:${file.lastModified}:${index}`
          const peerFileKey = `${participantID}:${fileID}`
          if (sentToPeers.has(peerFileKey)) continue
          sentToPeers.add(peerFileKey)
          const transferID = randomTransferID()
          const progressID = `${participantID}:${fileID}`
          transferProgressRef.current.set(transferID, progressID)
          transferPeerFileKeys.set(transferID, peerFileKey)
          setState((current) => ({
            ...current,
            sentFiles: [
              ...current.sentFiles.filter((entry) => entry.id !== progressID),
              {
                id: progressID,
                name: file.name,
                peerID: participantID,
                size: file.size,
                sentBytes: 0,
                status: 'sending',
                startedAt: Date.now(),
              },
            ],
          }))
          try {
            const sha256 = file.size <= MAX_IN_MEMORY_DIRECT_BYTES ? await digest(file) : ''
            channel.send(JSON.stringify({
              type: 'file_start',
              transfer_id: transferID,
              name: file.name,
              size: file.size,
              content_type: file.type || 'application/octet-stream',
              sha256,
            }))
            channel.bufferedAmountLowThreshold = BUFFER_LOW
            const negotiatedMax = peer.connection.sctp?.maxMessageSize
            const chunkBytes =
              typeof negotiatedMax === 'number' && Number.isFinite(negotiatedMax) && negotiatedMax >= MIN_CHUNK_BYTES
                ? Math.min(CHUNK_BYTES, Math.floor(negotiatedMax))
                : MIN_CHUNK_BYTES
            for (let slabOffset = 0; slabOffset < file.size; slabOffset += SLAB_BYTES) {
              if (!active || channel.readyState !== 'open') throw new Error('Connection interrupted.')
              const slab = await file.slice(slabOffset, Math.min(slabOffset + SLAB_BYTES, file.size)).arrayBuffer()
              for (let sub = 0; sub < slab.byteLength; sub += chunkBytes) {
                if (channel.bufferedAmount > BUFFER_HIGH) {
                  await waitForBufferLow(channel, BUFFER_LOW)
                }
                if (!active || channel.readyState !== 'open') throw new Error('Connection interrupted.')
                const end = Math.min(sub + chunkBytes, slab.byteLength)
                channel.send(new Uint8Array(slab, sub, end - sub))
                const sentBytes = Math.min(slabOffset + end, file.size)
                const now = Date.now()
                if (now - lastProgressUpdateAt >= 100 || sentBytes === file.size) {
                  lastProgressUpdateAt = now
                  updateProgress(setState, progressID, { sentBytes })
                }
              }
            }
            channel.send(JSON.stringify({ type: 'file_end', transfer_id: transferID }))
            updateProgress(setState, progressID, { status: 'verifying' })
          } catch {
            sentToPeers.delete(peerFileKey)
            transferPeerFileKeys.delete(transferID)
            updateProgress(setState, progressID, { status: 'failed' })
          }
        }
      } finally {
        peer.sendLock = false
      }
    }

    function setupDataChannel(participantID: string, peer: PeerState, channel: RTCDataChannel) {
      peer.channel = channel
      channel.binaryType = 'arraybuffer'
      let incoming: IncomingTransfer | null = null
      let receiveChain = Promise.resolve()
      let lastIncomingProgressAt = 0
      channel.onopen = () => {
        updateDataPeer(participantID, true)
        setConnection('connected')
        if (selfNameRef.current) {
          try {
            channel.send(JSON.stringify({ type: 'peer_identity', name: selfNameRef.current }))
          } catch {
            // Ignore identity send failure if channel closes immediately.
          }
        }
        void sendFilesToPeer(participantID, peer)
      }
      channel.onclose = () => {
        updateDataPeer(participantID, false)
        if (incoming && !incoming.discard) {
          receivedBytesRef.current -= incoming.size
          receivedCountRef.current--
        }
        if (incoming) {
          const abortedWriter = incoming.opfsWriter
          if (abortedWriter) void abortedWriter.abort()
          removeIncomingProgress(setState, incoming.id)
        }
        incoming = null
        for (const [transferID, peerFileKey] of transferPeerFileKeys) {
          if (!peerFileKey.startsWith(`${participantID}:`) || completedFileKeys.has(peerFileKey)) continue
          sentToPeers.delete(peerFileKey)
          const progressID = transferProgressRef.current.get(transferID)
          if (progressID) updateProgress(setState, progressID, { status: 'failed' })
          transferPeerFileKeys.delete(transferID)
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
            if (message.type === 'file_start') {
              const duplicate = typeof message.name === 'string' &&
                typeof message.size === 'number' &&
                typeof message.sha256 === 'string' &&
                message.sha256.length > 0 &&
                receivedFileHashesRef.current.has(`${message.name}:${message.size}:${message.sha256}`)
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
              let opfsWriter: OpfsTransferWriter | null = null
              if (!duplicate && message.size > MAX_IN_MEMORY_DIRECT_BYTES) {
                if (isOpfsWritableSupported()) {
                  try {
                    opfsWriter = await openOpfsTransferWriter(message.transfer_id, message.name, contentType)
                  } catch {
                    opfsWriter = null
                  }
                }
                if (!opfsWriter && message.size > 512 * 1024 * 1024) {
                  throw new Error('This browser cannot stream files over 512 MB directly. Try Chrome, Edge, Firefox, or a link upload.')
                }
              }
              if (!duplicate) {
                receivedBytesRef.current += message.size
                receivedCountRef.current++
              }
              const transfer: IncomingTransfer = {
                id: message.transfer_id,
                name: message.name,
                size: message.size,
                contentType,
                sha256: message.sha256,
                startedAt: Date.now(),
                chunks: [],
                opfsWriter,
                received: 0,
                sequence: 0,
                expectingBinary: false,
                discard: duplicate,
              }
              incoming = transfer
              if (!duplicate) {
                setState((current) => ({
                  ...current,
                  incomingFiles: [
                    ...current.incomingFiles,
                    {
                      id: transfer.id,
                      name: transfer.name,
                      fromID: participantID,
                      size: transfer.size,
                      receivedBytes: 0,
                      status: 'receiving',
                      startedAt: transfer.startedAt,
                    },
                  ],
                }))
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
                updateIncomingProgress(setState, transfer.id, { status: 'verifying', receivedBytes: transfer.received })
              }
              const blob: Blob = transfer.opfsWriter
                ? await transfer.opfsWriter.finish()
                : new Blob(transfer.chunks, { type: transfer.contentType })
              const valid = transfer.sha256 && globalThis.crypto?.subtle ? (await digest(blob)) === transfer.sha256 : true
              if (!valid) {
                if (!transfer.discard) {
                  receivedBytesRef.current -= transfer.size
                  receivedCountRef.current--
                }
                if (!transfer.discard) removeIncomingProgress(setState, transfer.id)
                incoming = null
                channel.send(JSON.stringify({ type: 'file_error', transfer_id: transfer.id }))
                return
              }
              if (transfer.discard) {
                incoming = null
                channel.send(JSON.stringify({ type: 'file_complete', transfer_id: transfer.id }))
                return
              }
              const receivedFile = {
                id: transfer.id,
                name: transfer.name,
                fromID: participantID,
                blob,
                sha256: transfer.sha256,
                receivedAt: transfer.startedAt,
              }
              if (transfer.sha256) {
                receivedFileHashesRef.current.add(`${transfer.name}:${transfer.size}:${transfer.sha256}`)
              }
              setState((current) => ({
                ...current,
                incomingFiles: current.incomingFiles.filter((file) => file.id !== transfer.id),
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
              if (progressID) {
                updateProgress(setState, progressID, { status: message.type === 'file_complete' ? 'sent' : 'failed' })
              }
              if (typeof message.transfer_id === 'string') {
                const peerFileKey = transferPeerFileKeys.get(message.transfer_id)
                if (peerFileKey) {
                  if (message.type === 'file_complete') completedFileKeys.add(peerFileKey)
                  else sentToPeers.delete(peerFileKey)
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
          if (incoming.opfsWriter) {
            await incoming.opfsWriter.write(chunk)
          } else if (!incoming.discard) {
            incoming.chunks.push(chunk)
          }
          incoming.received += chunk.byteLength
          const now = Date.now()
          if (!incoming.discard && now - lastIncomingProgressAt >= 100) {
            lastIncomingProgressAt = now
            updateIncomingProgress(setState, incoming.id, { receivedBytes: incoming.received })
          }
        }).catch((error: unknown) => {
          if (incoming) {
            if (incoming.opfsWriter) void incoming.opfsWriter.abort()
            if (!incoming.discard) {
              receivedBytesRef.current -= incoming.size
              receivedCountRef.current--
              removeIncomingProgress(setState, incoming.id)
            }
          }
          incoming = null
          setConnection('connected', error instanceof Error ? error.message : 'File transfer failed.')
          channel.close()
        })
      }
      if (channel.readyState === 'open') void sendFilesToPeer(participantID, peer)
    }

    function ensurePeer(participantID: string): PeerState | undefined {
      if (!active || !selfID || participantID === selfID) return
      const existing = peers.get(participantID)
      if (existing) return existing
      const connection = new RTCPeerConnection({ iceServers })
      const peer: PeerState = { connection, candidates: [], sendLock: false }
      peers.set(participantID, peer)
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
          return
        }
        if (connection.connectionState === 'failed') {
          restartPeer(participantID, peer, true)
          return
        }
        if (connection.connectionState === 'disconnected' && peer.disconnectTimer === undefined) {
          peer.disconnectTimer = window.setTimeout(() => {
            peer.disconnectTimer = undefined
            if (
              peers.get(participantID) === peer &&
              connection.connectionState === 'disconnected'
            ) {
              restartPeer(participantID, peer)
            }
          }, PEER_DISCONNECT_GRACE_MS)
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
      const currentPeer = peers.get(message.from)
      if (
        message.type === 'offer' &&
        currentPeer &&
        (
          ['failed', 'closed'].includes(currentPeer.connection.connectionState) ||
          Boolean(currentPeer.connection.remoteDescription && currentPeer.channel?.readyState !== 'open')
        )
      ) {
        closePeer(message.from)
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
      for (let attempt = 0; active && attempt < 20; attempt++) {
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

    function disconnect() {
      intentionalClose = true
      if (reconnectTimer) window.clearTimeout(reconnectTimer)
      clearSoloDeviceTimer()
      if (pendingTimer) window.clearInterval(pendingTimer)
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
      if (peer?.channel?.readyState === 'open') {
        updateProgress(setState, fileID, { status: 'sending', sentBytes: 0, startedAt: Date.now() })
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
      socket?.close()
      for (const participantID of peers.keys()) closePeer(participantID)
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
