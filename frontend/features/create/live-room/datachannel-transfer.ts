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
} from './constants'
import { updateIncomingProgress, updateProgress, upsertIncomingProgress } from './progress'
import { detectTransportPath, routeForPath, waitForBufferLow, webrtcModeLabel } from './transport'
import type { IncomingTransfer, LiveRoomState, PausedIncoming, PeerState, TransferTelemetry } from './types'
import { digest, makeFileKey, makeOpfsKey } from './utils'

async function flushOpfsPending(transfer: IncomingTransfer): Promise<void> {
  if (!transfer.opfsWriter || transfer.opfsPendingChunks.length === 0) return
  const chunks = transfer.opfsPendingChunks
  const totalBytes = transfer.opfsPendingBytes
  transfer.opfsPendingChunks = []
  transfer.opfsPendingBytes = 0
  if (chunks.length === 1) {
    await transfer.opfsWriter.write(chunks[0])
    return
  }
  const merged = new Uint8Array(totalBytes)
  let offset = 0
  for (const chunk of chunks) {
    const view = new Uint8Array(chunk)
    merged.set(view, offset)
    offset += view.byteLength
  }
  await transfer.opfsWriter.write(merged.buffer)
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
  isActive: () => boolean
  peerProgressHandlers: Map<string, (receivedBytes: number) => void>
  waitForResumeOffset: (transferID: string) => Promise<number | null>
  reportTransferEvent: (telemetry: TransferTelemetry) => void
  setState: Dispatch<SetStateAction<LiveRoomState>>
}

/** Streams one file over an open WebRTC DataChannel with adaptive chunking and OPFS resume. */
export async function sendFileOverDataChannel({
  file,
  sha256,
  transferID,
  progressID,
  participantID,
  peer,
  activeMode,
  transferStartedAt,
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
  const resumePromise: Promise<number | null> =
    file.size >= OPFS_STREAM_THRESHOLD_BYTES ? waitForResumeOffset(transferID) : Promise.resolve(0)
  activeChannel.send(
    JSON.stringify({
      type: 'file_start',
      transfer_id: transferID,
      name: file.name,
      size: file.size,
      content_type: file.type || 'application/octet-stream',
      sha256,
      supports_resume: file.size >= OPFS_STREAM_THRESHOLD_BYTES,
    }),
  )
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
  let queuedBytes = resumeOffset
  let reportedBytes = resumeOffset
  let peerConfirmedBytes = -1

  const emitProgress = (force = false) => {
    const stillInFlight = queuedBytes < file.size || activeChannel.bufferedAmount > 0
    const rawTarget =
      peerConfirmedBytes >= 0
        ? Math.min(file.size, peerConfirmedBytes)
        : Math.max(resumeOffset, Math.min(file.size, queuedBytes - activeChannel.bufferedAmount))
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
    activeChannel.bufferedAmountLowThreshold = BUFFER_LOW
    const negotiatedMax = peer.connection.sctp?.maxMessageSize
    // Grow toward the negotiated message size, but never past the receiver's limit.
    const maxChunkBytes =
      typeof negotiatedMax === 'number' && Number.isFinite(negotiatedMax) && negotiatedMax >= MIN_CHUNK_BYTES
        ? Math.min(MAX_CHUNK_BYTES, Math.floor(negotiatedMax))
        : CHUNK_BYTES
    let chunkBytes = Math.min(CHUNK_BYTES, maxChunkBytes)
    let unthrottledBytes = 0
    let slowDrains = 0

    let nextSlabOffset = resumeOffset
    let nextSlabPromise: Promise<ArrayBuffer> | null =
      nextSlabOffset < file.size
        ? file.slice(nextSlabOffset, Math.min(nextSlabOffset + SLAB_BYTES, file.size)).arrayBuffer()
        : null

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
        if (activeChannel.bufferedAmount > BUFFER_HIGH) {
          const drainStartedAt = Date.now()
          const drained = await waitForBufferLow(activeChannel, BUFFER_LOW, STALL_TIMEOUT_MS, () => emitProgress())
          // The buffer stopped draining: treat the link as stalled and resume later.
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
        }
        if (!isActive() || activeChannel.readyState !== 'open') throw new Error('Connection interrupted.')
        const end = Math.min(sub + chunkBytes, slab.byteLength)
        activeChannel.send(new Uint8Array(slab, sub, end - sub))
        queuedBytes = Math.min(slabOffset + end, file.size)
        unthrottledBytes += end - sub
        if (unthrottledBytes >= CHUNK_GROWTH_BYTES) {
          unthrottledBytes = 0
          slowDrains = 0
          if (chunkBytes < maxChunkBytes) chunkBytes = Math.min(maxChunkBytes, chunkBytes * 2)
        }
        emitProgress()
      }
    }

    // Drain the SCTP send buffer before signaling file_end so sender progress finishes smoothly
    // instead of jumping early to "Verifying…" while megabytes are still buffered locally.
    activeChannel.bufferedAmountLowThreshold = 0
    const drainedAll = await waitForBufferLow(activeChannel, 0, STALL_TIMEOUT_MS, () => emitProgress())
    activeChannel.bufferedAmountLowThreshold = BUFFER_LOW
    if (!drainedAll) throw new Error('Transfer stalled.')
    if (!isActive() || activeChannel.readyState !== 'open') throw new Error('Connection interrupted.')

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
    updateProgress(setState, progressID, { status: 'verifying', sentBytes: file.size })
  } finally {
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
  resumeWaiters: Map<string, (offset: number) => void>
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

  peer.channel = channel
  channel.binaryType = 'arraybuffer'
  let incoming: IncomingTransfer | null = null
  let receiveChain = Promise.resolve()
  let lastIncomingProgressAt = 0
  let lastPeerProgressAckAt = 0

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
        const pausing = pausedWriter
          .pause()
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
              resolver(offset)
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
            if (message.supports_resume) {
              try {
                channel.send(
                  JSON.stringify({
                    type: 'file_resume',
                    transfer_id: message.transfer_id,
                    offset: resumeOffset,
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
              received: resumeOffset,
              sequence: 0,
              expectingBinary: false,
              discard: duplicate,
              // A resumed file misses its first bytes here, so it is verified from the blob instead.
              hasher: !duplicate && message.sha256 !== '' && resumeOffset === 0 ? new Sha256() : null,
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
            if (!incoming || message.transfer_id !== incoming.id || incoming.received !== incoming.size) {
              throw new Error('Incoming file was incomplete.')
            }
            const transfer = incoming
            if (!transfer.discard) {
              updateIncomingProgress(setState, transfer.partialKey, { status: 'verifying', receivedBytes: transfer.received })
            }
            await flushOpfsPending(transfer)
            const blob: Blob = transfer.opfsWriter
              ? await transfer.opfsWriter.finish()
              : new Blob(transfer.chunks, { type: transfer.contentType })
            const valid =
              transfer.discard || !transfer.sha256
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
        const now = Date.now()
        const reachedEnd = incoming.received >= incoming.size
        if (!incoming.discard && (now - lastIncomingProgressAt >= PROGRESS_UPDATE_INTERVAL_MS || reachedEnd)) {
          lastIncomingProgressAt = now
          updateIncomingProgress(setState, incoming.partialKey, { receivedBytes: incoming.received })
        }
        if (
          !incoming.discard &&
          channel.readyState === 'open' &&
          (now - lastPeerProgressAckAt >= PEER_PROGRESS_ACK_INTERVAL_MS || reachedEnd)
        ) {
          lastPeerProgressAckAt = now
          try {
            channel.send(
              JSON.stringify({
                type: 'file_progress',
                transfer_id: incoming.id,
                received: incoming.received,
              }),
            )
          } catch {
            // Best-effort progress ACK; ignore if channel closed mid-transfer.
          }
        }
      })
      .catch((error: unknown) => {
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
