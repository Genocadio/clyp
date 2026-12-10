'use client'

import { useEffect, useRef, useState, type Dispatch, type SetStateAction } from 'react'
import { ApiError, type ApiClient } from '@/lib/api/client'
import type { RoomJoinRequest } from '@/lib/api/types'
import { saveReceivedRoomFile } from '@/lib/session/room-file-storage'
import { MAX_DIRECT_BYTES, MAX_DIRECT_FILES, MAX_FILE_BYTES } from '@/lib/validation'

const CHUNK_BYTES = 32 * 1024
const BUFFER_LIMIT = 512 * 1024
const POLL_INTERVAL_MS = 1500

export interface LiveFileProgress {
  id: string
  name: string
  peerID: string
  size: number
  sentBytes: number
  status: 'sending' | 'verifying' | 'sent' | 'failed'
}

export interface ReceivedLiveFile {
  id: string
  name: string
  fromID: string
  blob: Blob
  sha256: string
}

export interface LiveRoomState {
  connection: 'connecting' | 'connected' | 'waiting-approval' | 'disconnected'
  participantID: string | null
  participants: string[]
  pendingJoins: RoomJoinRequest[]
  sentFiles: LiveFileProgress[]
  receivedFiles: ReceivedLiveFile[]
  error?: string
}

interface PeerState {
  connection: RTCPeerConnection
  channel?: RTCDataChannel
  candidates: RTCIceCandidateInit[]
  sendLock: boolean
}

interface IncomingTransfer {
  id: string
  name: string
  size: number
  contentType: string
  sha256: string
  chunks: ArrayBuffer[]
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
  api: ApiClient
}

function wait(milliseconds: number): Promise<void> {
  return new Promise((resolve) => window.setTimeout(resolve, milliseconds))
}

function toHex(bytes: ArrayBuffer): string {
  return Array.from(new Uint8Array(bytes), (byte) => byte.toString(16).padStart(2, '0')).join('')
}

async function digest(blob: Blob): Promise<string> {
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

export function useLiveRoom({ roomID, participantToken, files, initialReceivedFiles = [], api }: UseLiveRoomOptions): {
  state: LiveRoomState
  decideJoin: (requestID: string, approve: boolean) => Promise<void>
  retryFile: (fileID: string, peerID: string) => void
  disconnect: () => void
} {
  const [state, setState] = useState<LiveRoomState>({
    connection: 'connecting',
    participantID: null,
    participants: [],
    pendingJoins: [],
    sentFiles: [],
    receivedFiles: initialReceivedFiles,
  })
  const filesRef = useRef(files)
  filesRef.current = files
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
    const peers = new Map<string, PeerState>()
    const sentToPeers = new Set<string>()
    const completedFileKeys = new Set<string>()
    const transferPeerFileKeys = new Map<string, string>()
    let signalingChain = Promise.resolve()

    function setConnection(connection: LiveRoomState['connection'], error?: string) {
      if (!active) return
      setState((current) => ({ ...current, connection, error }))
    }

    function sendSignal(signal: Omit<RoomSignal, 'from'>) {
      if (socket?.readyState === WebSocket.OPEN) {
        socket.send(JSON.stringify(signal))
      }
    }

    function updateParticipantList(participantID: string, joined: boolean) {
      setState((current) => {
        const participants = new Set(current.participants)
        if (joined) participants.add(participantID)
        else participants.delete(participantID)
        return { ...current, participants: Array.from(participants) }
      })
    }

    function closePeer(participantID: string) {
      const peer = peers.get(participantID)
      if (!peer) return
      peers.delete(participantID)
      peer.channel?.close()
      peer.connection.close()
    }

    async function sendFilesToPeer(participantID: string, peer: PeerState) {
      const channel = peer.channel
      if (!channel || channel.readyState !== 'open' || peer.sendLock) return
      peer.sendLock = true
      try {
        for (const [index, file] of filesRef.current.entries()) {
          if (file.size > MAX_FILE_BYTES) continue
          const fileID = `${file.name}:${file.size}:${file.lastModified}:${index}`
          const peerFileKey = `${participantID}:${fileID}`
          if (sentToPeers.has(peerFileKey)) continue
          sentToPeers.add(peerFileKey)
          const transferID = crypto.randomUUID()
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
              },
            ],
          }))
          try {
            const sha256 = await digest(file)
            channel.send(JSON.stringify({
              type: 'file_start',
              transfer_id: transferID,
              name: file.name,
              size: file.size,
              content_type: file.type || 'application/octet-stream',
              sha256,
            }))
            for (let offset = 0, sequence = 0; offset < file.size; offset += CHUNK_BYTES, sequence++) {
              while (active && channel.readyState === 'open' && channel.bufferedAmount > BUFFER_LIMIT) {
                await wait(20)
              }
              if (!active || channel.readyState !== 'open') throw new Error('Connection interrupted.')
              const chunk = await file.slice(offset, offset + CHUNK_BYTES).arrayBuffer()
              channel.send(JSON.stringify({ type: 'file_chunk', transfer_id: transferID, sequence }))
              channel.send(chunk)
              updateProgress(setState, progressID, { sentBytes: Math.min(offset + chunk.byteLength, file.size) })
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
      channel.onopen = () => void sendFilesToPeer(participantID, peer)
      channel.onclose = () => {
        updateParticipantList(participantID, false)
        if (incoming && !incoming.discard) {
          receivedBytesRef.current -= incoming.size
          receivedCountRef.current--
        }
        incoming = null
        for (const [transferID, peerFileKey] of transferPeerFileKeys) {
          if (!peerFileKey.startsWith(`${participantID}:`) || completedFileKeys.has(peerFileKey)) continue
          sentToPeers.delete(peerFileKey)
          const progressID = transferProgressRef.current.get(transferID)
          if (progressID) updateProgress(setState, progressID, { status: 'failed' })
          transferPeerFileKeys.delete(transferID)
        }
      }
      channel.onmessage = (event: MessageEvent<string | ArrayBuffer | Blob>) => {
        receiveChain = receiveChain.then(async () => {
          if (typeof event.data === 'string') {
            const message = JSON.parse(event.data) as Record<string, unknown>
            if (message.type === 'file_start') {
              const duplicate = typeof message.name === 'string' &&
                typeof message.size === 'number' &&
                typeof message.sha256 === 'string' &&
                receivedFileHashesRef.current.has(`${message.name}:${message.size}:${message.sha256}`)
              if (
                incoming ||
                typeof message.transfer_id !== 'string' ||
                typeof message.name !== 'string' ||
                typeof message.size !== 'number' ||
                message.size < 0 ||
                message.size > MAX_FILE_BYTES ||
                (!duplicate && receivedCountRef.current >= MAX_DIRECT_FILES) ||
                (!duplicate && receivedBytesRef.current + message.size > MAX_DIRECT_BYTES) ||
                typeof message.sha256 !== 'string'
              ) {
                throw new Error('Invalid incoming file metadata.')
              }
              if (!duplicate) {
                receivedBytesRef.current += message.size
                receivedCountRef.current++
              }
              incoming = {
                id: message.transfer_id,
                name: message.name,
                size: message.size,
                contentType: typeof message.content_type === 'string' ? message.content_type : 'application/octet-stream',
                sha256: message.sha256,
                chunks: [],
                received: 0,
                sequence: 0,
                expectingBinary: false,
                discard: duplicate,
              }
              return
            }
            if (message.type === 'file_chunk') {
              if (
                !incoming ||
                message.transfer_id !== incoming.id ||
                message.sequence !== incoming.sequence ||
                incoming.expectingBinary
              ) {
                throw new Error('Invalid incoming file chunk.')
              }
              incoming.sequence++
              incoming.expectingBinary = true
              return
            }
            if (message.type === 'file_end') {
              if (!incoming || message.transfer_id !== incoming.id || incoming.expectingBinary || incoming.received !== incoming.size) {
                throw new Error('Incoming file was incomplete.')
              }
              const transfer = incoming
              incoming = null
              const blob = new Blob(transfer.chunks, { type: transfer.contentType })
              const valid = (await digest(blob)) === transfer.sha256
              if (!valid) {
                if (!transfer.discard) {
                  receivedBytesRef.current -= transfer.size
                  receivedCountRef.current--
                }
                channel.send(JSON.stringify({ type: 'file_error', transfer_id: transfer.id }))
                return
              }
              if (transfer.discard) {
                channel.send(JSON.stringify({ type: 'file_complete', transfer_id: transfer.id }))
                return
              }
              const receivedFile = {
                id: transfer.id,
                name: transfer.name,
                fromID: participantID,
                blob,
                sha256: transfer.sha256,
              }
              try {
                await saveReceivedRoomFile(roomID, receivedFile)
              } catch (error) {
                receivedBytesRef.current -= transfer.size
                receivedCountRef.current--
                setState((current) => ({
                  ...current,
                  error: error instanceof Error ? error.message : 'Could not save the received file locally.',
                }))
                channel.send(JSON.stringify({ type: 'file_error', transfer_id: transfer.id }))
                return
              }
              receivedFileHashesRef.current.add(`${transfer.name}:${transfer.size}:${transfer.sha256}`)
              setState((current) => ({
                ...current,
                receivedFiles: [...current.receivedFiles, receivedFile],
              }))
              channel.send(JSON.stringify({ type: 'file_complete', transfer_id: transfer.id }))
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
          if (!incoming || !incoming.expectingBinary) throw new Error('Unexpected binary file chunk.')
          const chunk = event.data instanceof Blob ? await event.data.arrayBuffer() : event.data
          if (
            !(chunk instanceof ArrayBuffer) ||
            chunk.byteLength > CHUNK_BYTES ||
            incoming.received + chunk.byteLength > incoming.size
          ) {
            throw new Error('Incoming file chunk exceeds its declared size.')
          }
          incoming.chunks.push(chunk)
          incoming.received += chunk.byteLength
          incoming.expectingBinary = false
        }).catch((error: unknown) => {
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
        if (connection.connectionState === 'failed' && peers.get(participantID) === peer) {
          updateParticipantList(participantID, false)
          setConnection('connected', 'Direct connection failed. This network may require TURN.')
          closePeer(participantID)
          if (selfID && selfID < participantID) {
            window.setTimeout(() => {
              if (active) ensurePeer(participantID)
            }, POLL_INTERVAL_MS)
          }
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
          .catch(() => setConnection('connected', 'Could not negotiate a peer connection.'))
      }
      return peer
    }

    async function handleSignal(message: RoomSignal) {
      if (message.type === 'peer_status' && message.participant_id) {
        if (!selfID) {
          selfID = message.participant_id
          setState((current) => ({ ...current, participantID: selfID, connection: 'connected', error: undefined }))
        }
        if (message.status === 'joined') {
          updateParticipantList(message.participant_id, true)
          if (message.participant_id !== selfID) ensurePeer(message.participant_id)
        } else if (message.status === 'disconnected') {
          updateParticipantList(message.participant_id, false)
          closePeer(message.participant_id)
        }
        return
      }
      if (!message.from) return
      const currentPeer = peers.get(message.from)
      if (
        message.type === 'offer' &&
        currentPeer &&
        ['failed', 'closed'].includes(currentPeer.connection.connectionState)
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
      if (!rejoin) throw new Error('Could not request room rejoin approval.')
      if (!(await pollUntilApproved(rejoin.request.id, rejoin.status_token))) {
        throw new Error('Room rejoin was not approved.')
      }
      return (await api.createRoomTicket(roomID, participantToken)).ticket.token
    }

    async function connect() {
      if (!active || opening || intentionalClose) return
      opening = true
      try {
        setConnection('connecting')
        const ice = await api.getRoomICEServers(roomID, participantToken)
        iceServers = ice.ice_servers
        const ticket = await ticketAfterRejoin()
        if (!ticket || !active) return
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
              .catch(() => setConnection('connected', 'Peer connection setup failed.'))
          } catch {
            setConnection('connected', 'Invalid room signaling message.')
          }
        }
        nextSocket.onerror = () => setConnection('disconnected', 'Room connection failed.')
        nextSocket.onclose = (event) => {
          for (const participantID of peers.keys()) closePeer(participantID)
          setState((current) => ({ ...current, participants: [] }))
          for (const [transferID, peerFileKey] of transferPeerFileKeys) {
            if (completedFileKeys.has(peerFileKey)) continue
            sentToPeers.delete(peerFileKey)
            const progressID = transferProgressRef.current.get(transferID)
            if (progressID) updateProgress(setState, progressID, { status: 'failed' })
            transferPeerFileKeys.delete(transferID)
          }
          setConnection('disconnected', event.code === 1008 ? 'Room authorization failed. Re-enter the room code to try again.' : undefined)
          if (event.code === 1008) return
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
        updateProgress(setState, fileID, { status: 'sending', sentBytes: 0 })
        void sendFilesToPeer(participantID, peer)
      }
    }
    void connect()

    pendingTimer = window.setInterval(() => {
      if (socket?.readyState !== WebSocket.OPEN) return
      void api.listRoomJoinRequests(roomID, participantToken)
        .then(({ requests }) => setState((current) => ({ ...current, pendingJoins: requests })))
        .catch(() => undefined)
    }, POLL_INTERVAL_MS)

    return () => {
      active = false
      intentionalClose = true
      window.clearTimeout(reconnectTimer)
      window.clearInterval(pendingTimer)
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
