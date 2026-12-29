import type { Dispatch, MutableRefObject, SetStateAction } from 'react'
import {
  isOpfsWritableSupported,
  openOpfsTransferWriter,
  resumeOpfsTransferWriter,
  type OpfsTransferWriter,
} from '@/lib/session/opfs-stream'
import { saveReceivedRoomFile } from '@/lib/session/room-file-storage'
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
  MAX_CHUNK_BYTES,
  MAX_INCOMING_CHUNK_BYTES,
  MIN_CHUNK_BYTES,
  OPFS_STREAM_THRESHOLD_BYTES,
  OPFS_WRITE_BATCH_BYTES,
  PEER_PROGRESS_ACK_INTERVAL_MS,
  PROGRESS_UPDATE_INTERVAL_MS,
  SLAB_BYTES,
  STALL_TIMEOUT_MS,
  STRIPE_CHANNEL_PREFIX,
  STRIPE_HEADER_BYTES,
  STRIPE_MAGIC,
  STRIPE_THRESHOLD_BYTES,
} from './constants'
import { updateIncomingProgress, updateProgress, upsertIncomingProgress } from './progress'
import {
  detectTransportPath,
  routeForPath,
  waitForAllBuffersDrained,
  waitForAnyBufferLow,
  waitForBufferLow,
  webrtcModeLabel,
} from './transport'
import type {
  IncomingTransfer,
  LiveRoomState,
  PausedIncoming,
  PeerState,
  ResumeAckInfo,
  TransferTelemetry,
} from './types'
import { blockHashAvailable, blockRoot, validBlockRoot } from '@/lib/block-hash'
import { deviceTelemetry, digest, makeFileKey, makeOpfsKey } from './utils'

/** Frames one striped chunk with a 12-byte big-endian header: magic (4B) + uint64 offset (8B). */
export function encodeStripeFrame(offset: number, payload: Uint8Array): Uint8Array {
  const frame = new Uint8Array(STRIPE_HEADER_BYTES + payload.byteLength)
  const view = new DataView(frame.buffer, frame.byteOffset, STRIPE_HEADER_BYTES)
  view.setUint32(0, STRIPE_MAGIC, false)
  const hi = Math.floor(offset / 0x100000000) >>> 0
  const lo = offset >>> 0
  view.setUint32(4, hi, false)
  view.setUint32(8, lo, false)
  frame.set(payload, STRIPE_HEADER_BYTES)
  return frame
}

/** Decodes a 12-byte striped chunk frame. Returns null if malformed. */
export function decodeStripeFrame(buffer: ArrayBuffer): { offset: number; payload: ArrayBuffer } | null {
  if (buffer.byteLength < STRIPE_HEADER_BYTES) return null
  const view = new DataView(buffer, 0, STRIPE_HEADER_BYTES)
  if (view.getUint32(0, false) !== STRIPE_MAGIC) return null
  const hi = view.getUint32(4, false)
  const lo = view.getUint32(8, false)
  const offset = hi * 0x100000000 + lo
  if (!Number.isSafeInteger(offset) || offset < 0) return null
  return { offset, payload: buffer.slice(STRIPE_HEADER_BYTES) }
}

/**
 * Records a received byte range [offset, offset + length) and advances the gap-free
 * contiguousOffset watermark. Returns the number of newly covered bytes.
 */
export function recordReceivedRange(
  state: { contiguousOffset: number; pendingRanges: Map<number, number> },
  offset: number,
  length: number,
): number {
  if (length <= 0) return 0
  const rawEnd = offset + length
  if (rawEnd <= state.contiguousOffset) return 0

  let newStart = Math.max(offset, state.contiguousOffset)
  let newEnd = rawEnd
  let coveredByExisting = 0

  for (const [s, e] of Array.from(state.pendingRanges.entries())) {
    if (e < newStart || s > newEnd) continue
    const overlapStart = Math.max(s, newStart)
    const overlapEnd = Math.min(e, newEnd)
    if (overlapEnd > overlapStart) coveredByExisting += overlapEnd - overlapStart
    newStart = Math.min(newStart, s)
    newEnd = Math.max(newEnd, e)
    state.pendingRanges.delete(s)
  }

  const newlyAdded = Math.max(0, rawEnd - Math.max(offset, state.contiguousOffset) - coveredByExisting)

  if (newStart <= state.contiguousOffset) {
    state.contiguousOffset = Math.max(state.contiguousOffset, newEnd)
    // Drain any adjacent ranges that now touch contiguousOffset.
    while (true) {
      const nextEnd = state.pendingRanges.get(state.contiguousOffset)
      if (nextEnd === undefined) break
      state.pendingRanges.delete(state.contiguousOffset)
      state.contiguousOffset = Math.max(state.contiguousOffset, nextEnd)
    }
  } else {
    state.pendingRanges.set(newStart, newEnd)
  }

  return newlyAdded
}

async function flushOpfsPending(transfer: IncomingTransfer): Promise<void> {
  if (!transfer.opfsWriter || transfer.opfsPendingChunks.length === 0) return
  const chunks = transfer.opfsPendingChunks
  const totalBytes = transfer.opfsPendingBytes
  transfer.opfsPendingChunks = []
  transfer.opfsPendingBytes = 0
  const writeStartedAt = performance.now()
  try {
    await writeOpfsChunks(transfer.opfsWriter, chunks, totalBytes)
  } finally {
    transfer.writeMs += performance.now() - writeStartedAt
  }
}

async function writeOpfsChunks(writer: OpfsTransferWriter, chunks: ArrayBuffer[], totalBytes: number): Promise<void> {
  if (chunks.length === 1) {
    await writer.write(chunks[0])
    return
  }
  const merged = new Uint8Array(totalBytes)
  let offset = 0
  for (const chunk of chunks) {
    const view = new Uint8Array(chunk)
    merged.set(view, offset)
    offset += view.byteLength
  }
  await writer.write(merged.buffer)
}

export interface SendDataChannelFileParams {
  file: File
  sha256: string
  transferID: string
  progressID: string
  participantID: string
  peer: PeerState
  activeMode: TransferTelemetry['mode']
  transferStartedAt: number
  /** Time the whole-file hash took before sending (reported, not part of the send time). */
  hashMs?: number
  isActive: () => boolean
  peerProgressHandlers: Map<string, (receivedBytes: number) => void>
  waitForResumeOffset: (transferID: string) => Promise<ResumeAckInfo | null>
  reportTransferEvent: (telemetry: TransferTelemetry) => void
  setState: Dispatch<SetStateAction<LiveRoomState>>
}

/**
 * Streams one file over an open WebRTC DataChannel with adaptive chunking,
 * parallel striped channels for large files, and OPFS resume.
 */
export async function sendFileOverDataChannel({
  file,
  sha256,
  transferID,
  progressID,
  participantID,
  peer,
  activeMode,
  transferStartedAt,
  hashMs,
  isActive,
  peerProgressHandlers,
  waitForResumeOffset,
  reportTransferEvent,
  setState,
}: SendDataChannelFileParams): Promise<void> {
  let lastProgressUpdateAt = 0
  updateProgress(setState, progressID, { route: routeForPath(peer.transportPath), fallbackReason: undefined })
  const activeChannel = peer.channel
  if (!activeChannel || activeChannel.readyState !== 'open') {
    throw new Error('Connection interrupted.')
  }
  const openStripes = peer.stripeChannels.filter((ch) => ch.readyState === 'open')
  const wantStripe = file.size >= STRIPE_THRESHOLD_BYTES && openStripes.length > 0
  const needsHandshake = file.size >= OPFS_STREAM_THRESHOLD_BYTES || wantStripe
  const resumePromise: Promise<ResumeAckInfo | null> = needsHandshake
    ? waitForResumeOffset(transferID)
    : Promise.resolve({ offset: 0, striped: false })
  activeChannel.send(
    JSON.stringify({
      type: 'file_start',
      transfer_id: transferID,
      name: file.name,
      size: file.size,
      content_type: file.type || 'application/octet-stream',
      sha256,
      supports_resume: file.size >= OPFS_STREAM_THRESHOLD_BYTES,
      supports_stripe: wantStripe,
    }),
  )
  const confirmed = await resumePromise
  if (confirmed === null) throw new Error('Receiver did not confirm the resume offset.')
  const resumeOffset = Math.max(0, Math.min(confirmed.offset, file.size))
  // Files too big for a whole-file hash get a block root, hashed natively from
  // the local file while the bytes go out; it is ready long before the end.
  const blockHashAbort = new AbortController()
  const blockRootPromise: Promise<string | null> =
    sha256 === '' ? blockRoot(file, { signal: blockHashAbort.signal }).catch(() => null) : Promise.resolve(null)
  const useStriped = wantStripe && confirmed.striped
  const sendChannels: RTCDataChannel[] = useStriped
    ? [activeChannel, ...peer.stripeChannels.filter((ch) => ch.readyState === 'open')]
    : [activeChannel]

  reportTransferEvent({
    event: resumeOffset > 0 ? 'resumed' : 'started',
    mode: activeMode,
    transfer_id: transferID,
    peer_id: participantID,
    size: file.size,
    resume_offset: resumeOffset,
  })
  let queuedBytes = resumeOffset
  let reportedBytes = resumeOffset
  let lastChunkBytes = 0
  let peerConfirmedBytes = -1

  const getTotalBuffered = () =>
    sendChannels.reduce((sum, ch) => sum + (ch.readyState === 'open' ? ch.bufferedAmount : 0), 0)

  const emitProgress = (force = false) => {
    const totalBuffered = getTotalBuffered()
    const stillInFlight = queuedBytes < file.size || totalBuffered > 0
    const rawTarget =
      peerConfirmedBytes >= 0
        ? Math.min(file.size, peerConfirmedBytes)
        : Math.max(resumeOffset, Math.min(file.size, queuedBytes - totalBuffered))
    const cappedTarget =
      stillInFlight && peerConfirmedBytes < file.size && file.size > 0
        ? Math.min(rawTarget, file.size - 1)
        : rawTarget
    const nextBytes = Math.max(reportedBytes, cappedTarget)
    const now = Date.now()
    if (!force && nextBytes === reportedBytes) return
    if (force || now - lastProgressUpdateAt >= PROGRESS_UPDATE_INTERVAL_MS || nextBytes >= file.size) {
      lastProgressUpdateAt = now
      reportedBytes = nextBytes
      updateProgress(setState, progressID, { sentBytes: nextBytes })
    }
  }

  peerProgressHandlers.set(transferID, (receivedBytes) => {
    peerConfirmedBytes = Math.max(peerConfirmedBytes, Math.min(file.size, receivedBytes))
    emitProgress(peerConfirmedBytes >= file.size)
  })

  try {
    updateProgress(setState, progressID, { sentBytes: resumeOffset })
    for (const ch of sendChannels) {
      ch.bufferedAmountLowThreshold = BUFFER_LOW
    }
    const negotiatedMax = peer.connection.sctp?.maxMessageSize
    const frameOverhead = useStriped ? STRIPE_HEADER_BYTES : 0
    // Grow toward the negotiated message size, but never past the receiver's limit.
    const maxMessageBytes =
      typeof negotiatedMax === 'number' && Number.isFinite(negotiatedMax) && negotiatedMax >= MIN_CHUNK_BYTES
        ? Math.min(MAX_CHUNK_BYTES, Math.floor(negotiatedMax))
        : CHUNK_BYTES
    const maxPayloadBytes = Math.max(MIN_CHUNK_BYTES, maxMessageBytes - frameOverhead)
    let chunkBytes = Math.min(CHUNK_BYTES - frameOverhead, maxPayloadBytes)
    lastChunkBytes = chunkBytes
    let unthrottledBytes = 0
    let slowDrains = 0

    let nextSlabOffset = resumeOffset
    let nextSlabPromise: Promise<ArrayBuffer> | null =
      nextSlabOffset < file.size
        ? file.slice(nextSlabOffset, Math.min(nextSlabOffset + SLAB_BYTES, file.size)).arrayBuffer()
        : null

    const pickBestChannel = (): RTCDataChannel | null => {
      let best: RTCDataChannel | null = null
      let bestBuffered = Number.POSITIVE_INFINITY
      for (const ch of sendChannels) {
        if (ch.readyState !== 'open') continue
        if (ch.bufferedAmount < bestBuffered) {
          bestBuffered = ch.bufferedAmount
          best = ch
        }
      }
      return best
    }

    while (nextSlabPromise) {
      if (!isActive() || activeChannel.readyState !== 'open') throw new Error('Connection interrupted.')
      const slabOffset = nextSlabOffset
      const slab = await nextSlabPromise
      nextSlabOffset = slabOffset + slab.byteLength
      // Prefetch the next slab while streaming the current one so disk reads don't stall the pipe.
      nextSlabPromise =
        nextSlabOffset < file.size
          ? file.slice(nextSlabOffset, Math.min(nextSlabOffset + SLAB_BYTES, file.size)).arrayBuffer()
          : null

      for (let sub = 0; sub < slab.byteLength; sub += chunkBytes) {
        let targetChannel = pickBestChannel()
        if (!targetChannel) throw new Error('Connection interrupted.')
        if (targetChannel.bufferedAmount > BUFFER_HIGH) {
          const drainStartedAt = Date.now()
          const drained =
            sendChannels.length > 1
              ? await waitForAnyBufferLow(sendChannels, BUFFER_LOW, STALL_TIMEOUT_MS, () => emitProgress())
              : await waitForBufferLow(activeChannel, BUFFER_LOW, STALL_TIMEOUT_MS, () => emitProgress())
          // Every active channel stopped draining: treat the link as stalled and resume later.
          if (!drained) throw new Error('Transfer stalled.')
          const drainMs = Date.now() - drainStartedAt
          if (drainMs >= 1500) {
            // Only shrink chunks on genuinely slow/congested drains, not normal fast backpressure.
            unthrottledBytes = 0
            slowDrains++
            if (slowDrains >= 2 && chunkBytes > MIN_CHUNK_BYTES) {
              chunkBytes = Math.max(MIN_CHUNK_BYTES, Math.floor(chunkBytes / 2))
              slowDrains = 0
            }
          } else if (drainMs < 400) {
            slowDrains = 0
          }
          targetChannel = pickBestChannel()
        }
        if (!isActive() || activeChannel.readyState !== 'open' || !targetChannel) {
          throw new Error('Connection interrupted.')
        }
        const end = Math.min(sub + chunkBytes, slab.byteLength)
        const payload = new Uint8Array(slab, sub, end - sub)
        if (useStriped) {
          const frame = encodeStripeFrame(slabOffset + sub, payload)
          targetChannel.send(frame)
        } else {
          activeChannel.send(payload)
        }
        queuedBytes = Math.min(slabOffset + end, file.size)
        unthrottledBytes += end - sub
        if (unthrottledBytes >= CHUNK_GROWTH_BYTES) {
          unthrottledBytes = 0
          slowDrains = 0
          if (chunkBytes < maxPayloadBytes) chunkBytes = Math.min(maxPayloadBytes, chunkBytes * 2)
        }
        lastChunkBytes = chunkBytes
        emitProgress()
      }
    }

    // Drain every channel's SCTP send buffer before signaling file_end so sender progress finishes
    // smoothly instead of jumping early to "Verifying…" while megabytes are still buffered locally.
    for (const ch of sendChannels) {
      if (ch.readyState === 'open') ch.bufferedAmountLowThreshold = 0
    }
    const drainedAll =
      sendChannels.length > 1
        ? await waitForAllBuffersDrained(sendChannels, STALL_TIMEOUT_MS, () => emitProgress())
        : await waitForBufferLow(activeChannel, 0, STALL_TIMEOUT_MS, () => emitProgress())
    for (const ch of sendChannels) {
      if (ch.readyState === 'open') ch.bufferedAmountLowThreshold = BUFFER_LOW
    }
    if (!drainedAll) throw new Error('Transfer stalled.')
    if (!isActive() || activeChannel.readyState !== 'open') throw new Error('Connection interrupted.')

    const sendMs = Math.max(1, Date.now() - transferStartedAt)
    const root = await blockRootPromise
    if (!isActive() || activeChannel.readyState !== 'open') throw new Error('Connection interrupted.')
    activeChannel.send(JSON.stringify({ type: 'file_end', transfer_id: transferID, ...(root ? { block_root: root } : {}) }))
    reportTransferEvent({
      event: 'completed',
      mode: activeMode,
      transfer_id: transferID,
      peer_id: participantID,
      size: file.size,
      bytes: file.size - resumeOffset,
      resume_offset: resumeOffset,
      duration_ms: sendMs,
      ...(hashMs ? { hash_ms: Math.round(hashMs) } : {}),
      channels: useStriped ? sendChannels.length : 1,
      ...(lastChunkBytes > 0 ? { chunk_bytes: lastChunkBytes } : {}),
      ...deviceTelemetry(),
    })
    updateProgress(setState, progressID, { status: 'verifying', sentBytes: file.size })
  } finally {
    blockHashAbort.abort()
    peerProgressHandlers.delete(transferID)
  }
}

export interface DataChannelAttachmentContext {
  roomID: string
  participantID: string
  peer: PeerState
  channel: RTCDataChannel
  selfNameRef: MutableRefObject<string | null>
  receivedBytesRef: MutableRefObject<number>
  receivedCountRef: MutableRefObject<number>
  receivedFileKeysRef: MutableRefObject<Set<string>>
  transferProgressRef: MutableRefObject<Map<string, string>>
  sentToPeers: Set<string>
  completedFileKeys: Set<string>
  autoRetries: Map<string, number>
  transferPeerFileKeys: Map<string, string>
  inFlightModes: Map<string, 'webrtc' | 'http_relay'>
  pausedIncoming: Map<string, PausedIncoming>
  pausePromises: Map<string, Promise<void>>
  resumeWaiters: Map<string, (info: ResumeAckInfo) => void>
  peerProgressHandlers: Map<string, (receivedBytes: number) => void>
  setState: Dispatch<SetStateAction<LiveRoomState>>
  setConnection: (connection: LiveRoomState['connection'], error?: string) => void
  updateDataPeer: (participantID: string, connected: boolean) => void
  reportTransferEvent: (telemetry: TransferTelemetry) => void
  upgradeRelayToDirect: (participantID: string, path: PeerState['transportPath']) => void
  sendFilesToPeer: (participantID: string, peerHint?: PeerState) => Promise<void>
  noteAttemptFailure: (peerFileKey: string, progressID: string) => boolean
  requestResend: (participantID: string) => void
  restartPeer: (participantID: string, peer: PeerState, reportFailure?: boolean) => void
  supersedeIncoming: (partialKey: string) => Promise<void>
  cancelIncomingRemoval: (uiID: string) => void
  scheduleIncomingRemoval: (uiID: string) => void
  finishIncoming: (uiID: string) => void
}

/** Attaches open/close/message handlers for file transfer over a WebRTC DataChannel. */
export function attachDataChannelHandlers(ctx: DataChannelAttachmentContext): void {
  const {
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
    peerProgressHandlers,
    setState,
    setConnection,
    updateDataPeer,
    reportTransferEvent,
    upgradeRelayToDirect,
    sendFilesToPeer,
    noteAttemptFailure,
    requestResend,
    restartPeer,
    supersedeIncoming,
    cancelIncomingRemoval,
    scheduleIncomingRemoval,
    finishIncoming,
  } = ctx

  // Secondary parallel stripe channels carry framed binary chunks only and do not own lifecycle.
  if (channel.label.startsWith(STRIPE_CHANNEL_PREFIX)) {
    channel.binaryType = 'arraybuffer'
    channel.bufferedAmountLowThreshold = BUFFER_LOW
    peer.stripeChannels = peer.stripeChannels.filter((existing) => existing.label !== channel.label)
    peer.stripeChannels.push(channel)
    channel.onmessage = (event: MessageEvent<ArrayBuffer | Blob | string>) => {
      if (typeof event.data === 'string') return
      peer.stripeIncomingHandler?.(event.data)
    }
    channel.onclose = () => {
      peer.stripeChannels = peer.stripeChannels.filter((existing) => existing !== channel)
    }
    return
  }

  peer.channel = channel
  channel.binaryType = 'arraybuffer'
  let incoming: IncomingTransfer | null = null
  let receiveChain = Promise.resolve()
  let lastIncomingProgressAt = 0
  let lastPeerProgressAckAt = 0

  const failIncoming = (error: unknown) => {
    if (incoming) {
      if (incoming.endTimer !== undefined) {
        window.clearTimeout(incoming.endTimer)
        incoming.endTimer = undefined
      }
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
  }

  const finalizeIncoming = async (transfer: IncomingTransfer) => {
    if (transfer.endTimer !== undefined) {
      window.clearTimeout(transfer.endTimer)
      transfer.endTimer = undefined
    }
    if (!transfer.discard) {
      updateIncomingProgress(setState, transfer.partialKey, { status: 'verifying', receivedBytes: transfer.received })
    }
    await flushOpfsPending(transfer)
    const storedAt = Date.now()
    const blob: Blob = transfer.opfsWriter
      ? await transfer.opfsWriter.finish()
      : transfer.stripedBuffer
        ? new Blob([transfer.stripedBuffer.buffer as ArrayBuffer], { type: transfer.contentType })
        : new Blob(transfer.chunks, { type: transfer.contentType })
    const verifyStartedAt = performance.now()
    const valid = transfer.discard
      ? true
      : transfer.sha256
        ? transfer.hasher
          ? transfer.hasher.hex() === transfer.sha256
          : (await digest(blob)) === transfer.sha256
        : transfer.blockRoot
          ? // Null means this page cannot hash natively: unverified, as before.
            await blockRoot(blob).then((root) => root === null || root === transfer.blockRoot)
          : true
    const verifyMs = performance.now() - verifyStartedAt
    if (!transfer.discard) {
      reportTransferEvent({
        event: valid ? 'received' : 'failed',
        mode: webrtcModeLabel(peer.transportPath),
        transfer_id: transfer.id,
        peer_id: participantID,
        size: transfer.size,
        bytes: transfer.size - transfer.resumedFrom,
        resume_offset: transfer.resumedFrom,
        duration_ms: Math.max(1, storedAt - transfer.startedAt),
        verify_ms: Math.round(verifyMs),
        write_ms: Math.round(transfer.writeMs),
        channels: transfer.striped ? 1 + peer.stripeChannels.length : 1,
        ...(valid ? {} : { reason: 'integrity_check_failed' }),
        ...deviceTelemetry(),
      })
    }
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
  }

  const reportIncomingProgress = (transfer: IncomingTransfer) => {
    const now = Date.now()
    const reachedEnd = transfer.received >= transfer.size
    if (!transfer.discard && (now - lastIncomingProgressAt >= PROGRESS_UPDATE_INTERVAL_MS || reachedEnd)) {
      lastIncomingProgressAt = now
      updateIncomingProgress(setState, transfer.partialKey, { receivedBytes: transfer.received })
    }
    if (
      !transfer.discard &&
      channel.readyState === 'open' &&
      (now - lastPeerProgressAckAt >= PEER_PROGRESS_ACK_INTERVAL_MS || reachedEnd)
    ) {
      lastPeerProgressAckAt = now
      try {
        channel.send(
          JSON.stringify({
            type: 'file_progress',
            transfer_id: transfer.id,
            received: transfer.received,
          }),
        )
      } catch {
        // Best-effort progress ACK; ignore if channel closed mid-transfer.
      }
    }
  }

  const processStripePayload = async (raw: ArrayBuffer | Blob) => {
    if (!incoming || !incoming.striped) throw new Error('Unexpected striped file chunk.')
    const rawBuf = raw instanceof Blob ? await raw.arrayBuffer() : raw
    if (!(rawBuf instanceof ArrayBuffer) || rawBuf.byteLength > MAX_INCOMING_CHUNK_BYTES) {
      throw new Error('Incoming striped chunk exceeds limit.')
    }
    const decoded = decodeStripeFrame(rawBuf)
    if (!decoded) throw new Error('Malformed striped file chunk.')
    const { offset, payload } = decoded
    if (offset + payload.byteLength > incoming.size) {
      throw new Error('Incoming striped chunk exceeds declared size.')
    }
    if (!incoming.discard) {
      if (incoming.opfsWriter) {
        const writeStartedAt = performance.now()
        await incoming.opfsWriter.writeAt(payload, offset)
        incoming.writeMs += performance.now() - writeStartedAt
      } else if (incoming.stripedBuffer) {
        incoming.stripedBuffer.set(new Uint8Array(payload), offset)
      }
    }
    const added = recordReceivedRange(incoming, offset, payload.byteLength)
    incoming.received += added
    reportIncomingProgress(incoming)
    if (incoming.endReceived && incoming.received === incoming.size) {
      await finalizeIncoming(incoming)
    }
  }

  peer.stripeIncomingHandler = (raw: ArrayBuffer | Blob) => {
    receiveChain = receiveChain.then(() => processStripePayload(raw)).catch(failIncoming)
  }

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
    peer.stripeIncomingHandler = undefined
    updateDataPeer(participantID, false)
    if (incoming && !incoming.discard) {
      receivedBytesRef.current -= incoming.size
      receivedCountRef.current--
    }
    if (incoming) {
      const pausedTransfer = incoming
      if (pausedTransfer.endTimer !== undefined) {
        window.clearTimeout(pausedTransfer.endTimer)
        pausedTransfer.endTimer = undefined
      }
      const pausedWriter = pausedTransfer.opfsWriter
      const pauseKey = pausedTransfer.partialKey
      const resumableBytes = pausedTransfer.striped ? pausedTransfer.contiguousOffset : pausedTransfer.received
      if (pausedWriter && resumableBytes > 0 && resumableBytes < pausedTransfer.size) {
        const pausing = pausedWriter
          .pause(pausedTransfer.striped ? pausedTransfer.contiguousOffset : undefined)
          .then((savedOffset) => {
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
          })
          .catch(() => undefined)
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
    receiveChain = receiveChain
      .then(async () => {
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
              const offset =
                typeof message.offset === 'number' && Number.isFinite(message.offset) && message.offset > 0
                  ? Math.floor(message.offset)
                  : 0
              resolver({ offset, striped: message.striped === true })
            }
            return
          }
          if (message.type === 'file_progress' && typeof message.transfer_id === 'string') {
            const received =
              typeof message.received === 'number' && Number.isFinite(message.received) && message.received >= 0
                ? Math.floor(message.received)
                : -1
            if (received >= 0) {
              peerProgressHandlers.get(message.transfer_id)?.(received)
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
            const contentType = typeof message.content_type === 'string' ? message.content_type : 'application/octet-stream'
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
                  const resumed = await resumeOpfsTransferWriter(paused.transferKey, message.name, contentType, paused.offset)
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
            const acceptStriped =
              message.supports_stripe === true &&
              !duplicate &&
              (opfsWriter !== null || message.size <= MAX_IN_MEMORY_DIRECT_BYTES)
            if (message.supports_resume || message.supports_stripe) {
              try {
                channel.send(
                  JSON.stringify({
                    type: 'file_resume',
                    transfer_id: message.transfer_id,
                    offset: resumeOffset,
                    striped: acceptStriped,
                  }),
                )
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
              opfsPendingChunks: [],
              opfsPendingBytes: 0,
              striped: acceptStriped,
              stripedBuffer: acceptStriped && !opfsWriter && message.size > 0 ? new Uint8Array(message.size) : null,
              contiguousOffset: resumeOffset,
              pendingRanges: new Map(),
              endReceived: false,
              received: resumeOffset,
              sequence: 0,
              expectingBinary: false,
              discard: duplicate,
              // Native hashing of the finished file is ~25x faster than the incremental JS
              // hasher, which is kept only for pages without Web Crypto (plain-HTTP LAN).
              hasher:
                !duplicate && !acceptStriped && message.sha256 !== '' && resumeOffset === 0 && !blockHashAvailable()
                  ? new Sha256()
                  : null,
              resumedFrom: resumeOffset,
              writeMs: 0,
            }
            incoming = transfer
            lastIncomingProgressAt = 0
            lastPeerProgressAckAt = 0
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
            if (!incoming || message.transfer_id !== incoming.id) {
              throw new Error('Incoming file was incomplete.')
            }
            if (validBlockRoot(message.block_root)) incoming.blockRoot = message.block_root
            if (incoming.received === incoming.size) {
              await finalizeIncoming(incoming)
              return
            }
            // In striped mode, final chunks on secondary SCTP channels may still be in flight for a few ms.
            if (incoming.striped && incoming.received < incoming.size) {
              const awaitingTransfer = incoming
              awaitingTransfer.endReceived = true
              awaitingTransfer.endTimer = window.setTimeout(() => {
                if (incoming === awaitingTransfer && awaitingTransfer.received < awaitingTransfer.size) {
                  failIncoming(new Error('Incoming file was incomplete.'))
                }
              }, 8_000)
              return
            }
            throw new Error('Incoming file was incomplete.')
          }
          if (message.type === 'file_complete' || message.type === 'file_error') {
            const progressID =
              typeof message.transfer_id === 'string' ? transferProgressRef.current.get(message.transfer_id) : undefined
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
        if (incoming.striped) {
          await processStripePayload(event.data)
          return
        }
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
          incoming.opfsPendingChunks.push(chunk)
          incoming.opfsPendingBytes += chunk.byteLength
          if (incoming.opfsPendingBytes >= OPFS_WRITE_BATCH_BYTES) {
            await flushOpfsPending(incoming)
          }
        } else if (!incoming.discard) {
          incoming.chunks.push(chunk)
        }
        incoming.received += chunk.byteLength
        incoming.contiguousOffset = incoming.received
        reportIncomingProgress(incoming)
      })
      .catch(failIncoming)
  }
  if (channel.readyState === 'open') void sendFilesToPeer(participantID, peer)
}
