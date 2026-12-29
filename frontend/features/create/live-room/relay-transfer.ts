import type { Dispatch, MutableRefObject, SetStateAction } from 'react'
import type { ApiClient } from '@/lib/api/client'
import {
  alignPlainOffset,
  cipherOffset,
  cipherSize,
  E2EE_FRAME_BYTES,
  frameCount,
  FrameOpener,
  openMeta,
  sealMeta,
  transferKey as e2eeTransferKey,
  type PeerSession,
} from '@/lib/room-e2ee'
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
  ENCRYPTION_SETUP_ERROR,
  OPFS_STREAM_THRESHOLD_BYTES,
  OPFS_WRITE_BATCH_BYTES,
  PROGRESS_UPDATE_INTERVAL_MS,
  RELAY_PROGRESS_ACK_INTERVAL_MS,
  RELAY_READER_RETRY_DELAY_MS,
  RELAY_UPGRADE_MIN_REMAINING_BYTES,
} from './constants'
import { plainBytesFor, uploadSealedRelay } from './e2ee-relay'
import type { PeerSecurityController } from './peer-security-controller'
import { updateIncomingProgress, updateProgress, upsertIncomingProgress } from './progress'
import { uploadViaHttpRelay } from './transport'
import type { FallbackReason, LiveRoomState, PausedIncoming, PeerState, RelayMeta, RoomSignal, TransferTelemetry } from './types'
import { blockHashAvailable } from '@/lib/block-hash'
import { deviceTelemetry, digest, makeFileKey, makeOpfsKey, wait } from './utils'

export interface ActiveRelayUpload {
  controller: AbortController
  size: number
  sent: number
  upgraded: boolean
}

/**
 * If a direct LAN/P2P DataChannel opens while a large HTTP relay upload still
 * has at least half its bytes left, aborts the relay upload so the send loop
 * resumes directly from the receiver's OPFS offset.
 */
export function upgradeRelayToDirect(
  relayUploadsByPeer: Map<string, ActiveRelayUpload>,
  participantID: string,
  path: PeerState['transportPath'],
): void {
  if (path !== 'lan' && path !== 'p2p') return
  const upload = relayUploadsByPeer.get(participantID)
  if (!upload || upload.upgraded) return
  const remaining = upload.size - upload.sent
  if (upload.size < OPFS_STREAM_THRESHOLD_BYTES) return
  if (remaining < RELAY_UPGRADE_MIN_REMAINING_BYTES || remaining * 2 < upload.size) return
  upload.upgraded = true
  upload.controller.abort()
}

export interface SendRelayFileParams {
  api: ApiClient
  roomID: string
  participantToken: string
  file: File
  sha256: string
  transferID: string
  progressID: string
  participantID: string
  fallbackReason: FallbackReason
  turnSwitch: boolean
  unstableWebRTC: boolean
  allowPlain: boolean
  transferStartedAt: number
  /** Time the whole-file hash took before sending (reported, not part of the send time). */
  hashMs?: number
  relayAbort: AbortController
  security: PeerSecurityController
  relayUploadsByPeer: Map<string, ActiveRelayUpload>
  relayProgressHandlers: Map<string, (receivedBytes: number) => void>
  sendSignal: (signal: Omit<RoomSignal, 'from'>) => void
  waitForRelayReady: (transferID: string) => Promise<number | null>
  waitForRelayComplete: (transferID: string) => Promise<boolean>
  reportTransferEvent: (telemetry: TransferTelemetry) => void
  setState: Dispatch<SetStateAction<LiveRoomState>>
  onUploadTracked: (upload: ActiveRelayUpload) => void
}

/** Uploads one file through the server's HTTP relay, sealed end-to-end when available. */
export async function sendFileOverRelay({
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
  hashMs,
  relayAbort,
  security,
  relayUploadsByPeer,
  relayProgressHandlers,
  sendSignal,
  waitForRelayReady,
  waitForRelayComplete,
  reportTransferEvent,
  setState,
  onUploadTracked,
}: SendRelayFileParams): Promise<void> {
  let lastProgressUpdateAt = 0
  updateProgress(setState, progressID, { route: 'relay', fallbackReason })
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
  const session = await security.getConfirmedSession(participantID)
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
  const relayUpload: ActiveRelayUpload = { controller: relayAbort, size: file.size, sent: clampedOffset, upgraded: false }
  relayUploadsByPeer.set(participantID, relayUpload)
  onUploadTracked(relayUpload)
  const payload = clampedOffset > 0 ? file.slice(clampedOffset) : file
  let reportedBytes = clampedOffset
  let receiverConfirmedBytes = -1

  const emitRelayProgress = (candidateBytes: number, allowComplete: boolean) => {
    const ceiling = allowComplete || file.size === 0 ? file.size : Math.max(clampedOffset, file.size - 1)
    const nextBytes = Math.max(reportedBytes, Math.min(candidateBytes, ceiling))
    relayUpload.sent = Math.max(relayUpload.sent, nextBytes)
    const now = Date.now()
    if (allowComplete || (nextBytes > reportedBytes && now - lastProgressUpdateAt >= PROGRESS_UPDATE_INTERVAL_MS)) {
      lastProgressUpdateAt = now
      reportedBytes = nextBytes
      updateProgress(setState, progressID, { sentBytes: nextBytes })
    }
  }

  const onRelayProgress = (loaded: number) => {
    const uploadedBytes = Math.min(clampedOffset + loaded, file.size)
    // When receiver progress ACKs are arriving, keep sender tightly coupled to what the receiver
    // actually downloaded instead of racing ahead into OS socket buffers.
    const targetBytes =
      receiverConfirmedBytes >= 0
        ? Math.min(uploadedBytes, receiverConfirmedBytes + 512 * 1024)
        : uploadedBytes
    emitRelayProgress(targetBytes, false)
  }

  relayProgressHandlers.set(transferID, (receivedBytes) => {
    receiverConfirmedBytes = Math.max(receiverConfirmedBytes, Math.min(file.size, receivedBytes))
    emitRelayProgress(receiverConfirmedBytes, receiverConfirmedBytes >= file.size)
  })

  try {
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
  } finally {
    relayProgressHandlers.delete(transferID)
  }
  reportTransferEvent({
    event: 'completed',
    mode: 'http_relay',
    transfer_id: transferID,
    peer_id: participantID,
    size: file.size,
    bytes: payload.size,
    resume_offset: clampedOffset,
    duration_ms: Math.max(1, Date.now() - transferStartedAt),
    ...(hashMs ? { hash_ms: Math.round(hashMs) } : {}),
    ...deviceTelemetry(),
  })
}

export interface ReceiveRelayFileParams {
  api: ApiClient
  roomID: string
  participantToken: string
  fromID: string
  relay: RelayMeta
  allowPlain: boolean
  isActive: () => boolean
  security: PeerSecurityController
  activeRelayDownloads: Set<string>
  pausedIncoming: Map<string, PausedIncoming>
  relayAbortByKey: Map<string, AbortController>
  relayDoneByKey: Map<string, Promise<void>>
  receivedBytesRef: MutableRefObject<number>
  receivedCountRef: MutableRefObject<number>
  receivedFileKeysRef: MutableRefObject<Set<string>>
  setState: Dispatch<SetStateAction<LiveRoomState>>
  sendSignal: (signal: Omit<RoomSignal, 'from'>) => void
  supersedeIncoming: (partialKey: string) => Promise<void>
  cancelIncomingRemoval: (uiID: string) => void
  scheduleIncomingRemoval: (uiID: string) => void
  reportTransferEvent?: (telemetry: TransferTelemetry) => void
}

/** Receives, decrypts, and verifies one file streamed through the HTTP relay. */
export async function receiveFileOverRelay({
  api,
  roomID,
  participantToken,
  fromID,
  relay,
  allowPlain,
  isActive,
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
  reportTransferEvent,
}: ReceiveRelayFileParams): Promise<void> {
  const transferID = relay.transfer_id
  let session: PeerSession | null = null
  let meta = {
    name: relay.name ?? 'file',
    content_type: relay.content_type || 'application/octet-stream',
    sha256: relay.sha256 ?? '',
  }
  if (relay.sealed) {
    session = await security.getConfirmedSession(fromID)
    const opened = session ? await openMeta(session, transferID, relay.sealed).catch(() => null) : null
    if (!opened) {
      sendSignal({ type: 'relay_ack', to: fromID, relay: { transfer_id: transferID, status: 'error' } })
      return
    }
    meta = opened
  } else if (!allowPlain || (await security.hasEncryptedSession(fromID))) {
    // Unsealed relay on an HTTPS page, or from a peer we share keys with: possibly
    // a server stripping encryption (it could also swap the metadata). Refuse.
    sendSignal({ type: 'relay_ack', to: fromID, relay: { transfer_id: transferID, status: 'error' } })
    return
  }
  const name = meta.name.slice(0, 255) || 'file'
  const size = typeof relay.size === 'number' ? relay.size : 0
  const contentType = meta.content_type || 'application/octet-stream'
  const sha256 = meta.sha256
  if (!isActive() || activeRelayDownloads.has(transferID) || size < 0 || size > MAX_DIRECT_FILE_BYTES) {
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
  const relayDone = new Promise<void>((resolve) => {
    finishRelay = resolve
  })
  let opfsWriter: OpfsTransferWriter | null = null
  let resumeOffset = 0
  let hasher: Sha256 | null = null
  const chunks: ArrayBuffer[] = []
  const startedAt = Date.now()
  let resumedFrom = 0
  let writeMs = 0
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
    // Without Web Crypto, hash as the bytes arrive; otherwise the finished file is
    // hashed natively (much faster). A resumed stream is verified from the blob.
    if (!duplicate && sha256 !== '' && resumeOffset === 0 && !blockHashAvailable()) hasher = new Sha256()
    resumedFrom = resumeOffset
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
      const busyAtSameOffset = next.status === 409 && next.headers.get('X-Relay-Offset') === String(relayOffset)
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
    let lastRelayAckAt = 0
    const opfsBatch: ArrayBuffer[] = []
    let opfsBatchBytes = 0
    const flushRelayOpfs = async () => {
      if (!opfsWriter || opfsBatch.length === 0) return
      const pending = opfsBatch.splice(0, opfsBatch.length)
      const total = opfsBatchBytes
      opfsBatchBytes = 0
      const writeStartedAt = performance.now()
      try {
        if (pending.length === 1) {
          await opfsWriter.write(pending[0])
          return
        }
        const merged = new Uint8Array(total)
        let pos = 0
        for (const part of pending) {
          const view = new Uint8Array(part)
          merged.set(view, pos)
          pos += view.byteLength
        }
        await opfsWriter.write(merged.buffer)
      } finally {
        writeMs += performance.now() - writeStartedAt
      }
    }

    while (true) {
      const { done, value } = await reader.read()
      if (done) break
      if (!value || value.byteLength === 0) continue
      const pieces = opener ? await opener.push(value) : [new Uint8Array(value)]
      for (const piece of pieces) {
        const buf =
          piece.buffer.byteLength === piece.byteLength ? (piece.buffer as ArrayBuffer) : piece.slice().buffer
        hasher?.update(new Uint8Array(buf))
        if (opfsWriter) {
          opfsBatch.push(buf)
          opfsBatchBytes += buf.byteLength
          if (opfsBatchBytes >= OPFS_WRITE_BATCH_BYTES) {
            await flushRelayOpfs()
          }
        } else if (!duplicate) {
          chunks.push(buf)
        }
        received += buf.byteLength
      }
      const now = Date.now()
      const clampedReceived = Math.min(received, size)
      if (!duplicate && (now - lastProgressAt >= PROGRESS_UPDATE_INTERVAL_MS || clampedReceived >= size)) {
        lastProgressAt = now
        updateIncomingProgress(setState, partialKey, { receivedBytes: clampedReceived })
      }
      if (!duplicate && clampedReceived < size && now - lastRelayAckAt >= RELAY_PROGRESS_ACK_INTERVAL_MS) {
        lastRelayAckAt = now
        sendSignal({
          type: 'relay_ack',
          to: fromID,
          relay: { transfer_id: transferID, offset: clampedReceived, status: 'progress' },
        })
      }
    }

    await flushRelayOpfs()
    if (received !== size || (opener && !opener.complete)) {
      throw new Error('Relayed file stream was incomplete.')
    }
    if (!duplicate) {
      updateIncomingProgress(setState, partialKey, { status: 'verifying', receivedBytes: received })
    }
    const blob: Blob = opfsWriter ? await opfsWriter.finish() : new Blob(chunks, { type: contentType })
    const storedAt = Date.now()
    const verifyStartedAt = performance.now()
    const valid =
      duplicate || !sha256 ? true : hasher ? hasher.hex() === sha256 : (await digest(blob)) === sha256
    if (!duplicate) {
      reportTransferEvent?.({
        event: valid ? 'received' : 'failed',
        mode: 'http_relay',
        transfer_id: transferID,
        peer_id: fromID,
        size,
        bytes: size - resumedFrom,
        resume_offset: resumedFrom,
        duration_ms: Math.max(1, storedAt - startedAt),
        verify_ms: Math.round(performance.now() - verifyStartedAt),
        write_ms: Math.round(writeMs),
        ...(valid ? {} : { reason: 'integrity_check_failed' }),
        ...deviceTelemetry(),
      })
    }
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
