// Extracted from use-live-room.ts; behavior unchanged.
import type { RoomJoinRequest } from '@/lib/api/types'
import type { SasSymbol } from '@/lib/sas'
import type { OpfsTransferWriter } from '@/lib/session/opfs-stream'
import type { Sha256 } from '@/lib/session/sha256'

/** How a file's bytes travel between the two browsers. */
export type TransferRoute = 'lan' | 'p2p' | 'turn' | 'relay'

/**
 * Why a file left the direct WebRTC link for the server relay:
 * - dc_timeout: the direct link did not open in time (often a strict firewall or NAT).
 * - ice_failed: the browsers could not find any working network path to each other.
 * - webrtc_unstable: the direct link dropped repeatedly for this file.
 * - turn_large_file: the link only worked through a TURN server, so large files use the faster relay.
 * - no_direct_link: no direct link was open when the file was sent.
 */
export type FallbackReason = 'dc_timeout' | 'ice_failed' | 'webrtc_unstable' | 'turn_large_file' | 'no_direct_link'

export interface LiveFileProgress {
  id: string
  name: string
  peerID: string
  size: number
  sentBytes: number
  status: 'sending' | 'verifying' | 'sent' | 'failed'
  startedAt: number
  route?: TransferRoute
  fallbackReason?: FallbackReason
}

export interface IncomingFileProgress {
  id: string
  name: string
  fromID: string
  size: number
  receivedBytes: number
  status: 'receiving' | 'verifying'
  startedAt: number
  route?: TransferRoute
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
  /** Per participant: whether relayed transfers are end-to-end encrypted, and the emoji. */
  peerSecurity: Record<string, PeerSecurity>
  error?: string
}

export type PeerTransportPath = 'unknown' | 'lan' | 'p2p' | 'turn'

export interface ResumeAckInfo {
  offset: number
  striped: boolean
}

export interface PeerState {
  connection: RTCPeerConnection
  channel?: RTCDataChannel
  stripeChannels: RTCDataChannel[]
  stripeIncomingHandler?: (data: ArrayBuffer | Blob) => void
  candidates: RTCIceCandidateInit[]
  sendLock: boolean
  disconnectTimer?: number
  relayFallbackTimer?: number
  httpRelayFallback: boolean
  transportPath: PeerTransportPath
  /** Set when this peer's direct link failed and files moved to the HTTP relay. */
  fallbackReason?: FallbackReason
  iceRestarted?: boolean
}

export interface PausedIncoming {
  transferKey: string
  name: string
  size: number
  contentType: string
  sha256: string
  offset: number
  savedAt: number
}

export interface IncomingTransfer {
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
  opfsPendingChunks: ArrayBuffer[]
  opfsPendingBytes: number
  striped: boolean
  stripedBuffer: Uint8Array | null
  contiguousOffset: number
  pendingRanges: Map<number, number>
  endReceived: boolean
  endTimer?: number
  received: number
  sequence: number
  expectingBinary: boolean
  discard: boolean
  hasher: Sha256 | null
  /** Offset the transfer resumed from (bytes already stored before this attempt). */
  resumedFrom: number
  /** Block root from file_end, for files sent without a whole-file hash. */
  blockRoot?: string
  /** Time spent waiting on storage writes, for telemetry. */
  writeMs: number
}

export interface RelayMeta {
  transfer_id: string
  name?: string
  size?: number
  content_type?: string
  sha256?: string
  offset?: number
  status?: string
  /** Name, type and SHA-256 sealed end to end; the plain fields are then empty. */
  sealed?: string
}

export interface TransferTelemetry {
  event: 'path_selected' | 'fallback' | 'started' | 'resumed' | 'completed' | 'received' | 'paused' | 'failed' | 'ice_restart'
  mode: 'webrtc_lan' | 'webrtc_p2p' | 'webrtc_turn' | 'webrtc_unknown' | 'http_relay'
  transfer_id?: string
  peer_id?: string
  size?: number
  bytes?: number
  resume_offset?: number
  /** For 'completed': sending only; for 'received': first byte to stored, before the final check. */
  duration_ms?: number
  reason?: string
  /** Sender: whole-file hash before the first byte (not in duration_ms). */
  hash_ms?: number
  /** Receiver: final integrity check (not in duration_ms). */
  verify_ms?: number
  /** Receiver: time spent waiting on storage writes (part of duration_ms). */
  write_ms?: number
  channels?: number
  chunk_bytes?: number
  device?: 'mobile' | 'desktop'
  cores?: number
}

export interface RoomSignal {
  type: string
  to?: string
  from?: string
  participant_id?: string
  status?: string
  sdp?: string
  candidate?: RTCIceCandidateInit
  relay?: RelayMeta
  telemetry?: TransferTelemetry
  /** type 'key_commit': SHA-256 commitment; type 'key': ECDH public key (or 'none' on plain HTTP). */
  key?: string
  /** offer/answer: HMAC of the sender's DTLS fingerprint under the end-to-end key. */
  auth?: string
  /** type 'join_requests' (server push): the room's pending join list; absent means none. */
  requests?: RoomJoinRequest[]
}

/** End-to-end state with one peer: emoji to compare, or why there are none. */
export interface PeerSecurity {
  encrypted: boolean
  sas?: SasSymbol[]
  /** The peer's key changed after the first one: compare again before files flow. */
  keyChanged?: boolean
  /** Why there is no encryption: this page is plain HTTP, or the key exchange failed. */
  reason?: 'plain-http' | 'failed'
}
