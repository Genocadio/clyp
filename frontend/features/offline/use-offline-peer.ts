'use client'

import { useCallback, useEffect, useRef, useState } from 'react'
import { BUFFER_HIGH, BUFFER_LOW, OPFS_STREAM_THRESHOLD_BYTES, STALL_TIMEOUT_MS } from '@/features/create/live-room/constants'
import { waitForBufferLow } from '@/features/create/live-room/transport'
import { randomTransferID } from '@/features/create/live-room/utils'
import { countCandidates, decodeSignal, encodeSignal, OfflineSignalError, sdpFingerprint } from '@/lib/offline-signal'
import { canDeriveSas, deriveSas, hexToBytes, type SasSymbol } from '@/lib/sas'
import {
  isOpfsWritableSupported,
  openOpfsTransferWriter,
  removeOpfsTransfer,
  type OpfsTransferWriter,
} from '@/lib/session/opfs-stream'
import { blockHashAvailable, blockRoot } from '@/lib/block-hash'
import { Sha256 } from '@/lib/session/sha256'
import { MAX_FILE_BYTES, MAX_SHARE_BYTES } from '@/lib/validation'
import { useWakeLock } from '@/lib/use-wake-lock'
import { parseControlMessage, type ControlMessage } from './protocol'

/**
 * Connects two browsers on the same network with no server: the host shows an
 * offer code, the guest scans it and shows an answer code, the host scans that.
 * Only host candidates are used (no STUN/TURN), so this works offline on a LAN
 * or phone hotspot, and fails on networks that isolate their clients.
 */
export type OfflinePhase =
  | 'idle'
  | 'preparing' // gathering local addresses
  | 'show-offer' // host: guest must scan this, then host scans the answer
  | 'show-answer' // guest: host must scan this
  | 'connecting'
  | 'connected'
  | 'failed'

export interface OfflineOutgoing {
  id: string
  name: string
  size: number
  sent: number
  status: 'queued' | 'sending' | 'verifying' | 'sent' | 'failed'
}

export interface OfflineIncoming {
  id: string
  name: string
  size: number
  received: number
  status: 'receiving' | 'verifying' | 'received' | 'failed'
  blob?: Blob
}

export interface OfflinePeerState {
  phase: OfflinePhase
  role: 'host' | 'guest' | null
  code: string
  error?: string
  outgoing: OfflineOutgoing[]
  incoming: OfflineIncoming[]
  /** Emoji both devices should show; set once connected. */
  sas?: SasSymbol[]
}

const GATHER_TIMEOUT_MS = 4000
const CONNECT_TIMEOUT_MS = 25_000 // after the host scans the answer
const GUEST_WAIT_MS = 2 * 60_000 // the guest waits while the host scans its answer
const CHUNK_BYTES = 64 * 1024
const SLAB_BYTES = 2 * 1024 * 1024
const PROGRESS_INTERVAL_MS = 100
/** Received files stay in memory, like link downloads, so they share its size limits. */
export const MAX_OFFLINE_FILE_BYTES = MAX_FILE_BYTES
/** Above OPFS_STREAM_THRESHOLD_BYTES files stream to disk, where this is the limit. */
export const MAX_OFFLINE_DISK_FILE_BYTES = 10 * 1024 ** 3
/** Total bytes the other device may make this one hold in memory in one session. */
export const MAX_OFFLINE_SESSION_BYTES = MAX_SHARE_BYTES
const MAX_OFFLINE_INCOMING = 200

const INITIAL: OfflinePeerState = { phase: 'idle', role: null, code: '', outgoing: [], incoming: [] }

function waitForGathering(connection: RTCPeerConnection): Promise<void> {
  if (connection.iceGatheringState === 'complete') return Promise.resolve()
  return new Promise((resolve) => {
    const timer = window.setTimeout(done, GATHER_TIMEOUT_MS)
    function done() {
      window.clearTimeout(timer)
      connection.removeEventListener('icegatheringstatechange', check)
      resolve()
    }
    function check() {
      if (connection.iceGatheringState === 'complete') done()
    }
    connection.addEventListener('icegatheringstatechange', check)
  })
}

// Exactly one SHA-256 certificate fingerprint is required, so the emoji always
// describe the certificate the browser really checks.
const UNSAFE_CODE = 'This connection code is not one Clyp made. Start again on both devices.'

const NO_ADDRESS =
  'This device found no network address to offer. Join a Wi-Fi network or turn on a hotspot (no internet needed), then start again.'

function describe(error: unknown): string {
  if (error instanceof OfflineSignalError) return error.message
  return 'The connection could not be set up. Start again on both devices.'
}

export function useOfflinePeer() {
  const [state, setState] = useState<OfflinePeerState>(INITIAL)
  const connectionRef = useRef<RTCPeerConnection | null>(null)
  const channelRef = useRef<RTCDataChannel | null>(null)
  const sendQueueRef = useRef<Promise<void>>(Promise.resolve())
  const resultWaitersRef = useRef(new Map<string, (ok: boolean) => void>())
  // The other device said it can check block roots (native hashing). Until it
  // says so (older pages never do), files are checked with a streamed SHA-256.
  const peerRootRef = useRef(false)
  const connectTimerRef = useRef<number | null>(null)
  // Bumped on every teardown, so queued sends of an old session never reach a new peer.
  const sessionRef = useRef(0)
  // OPFS files holding received large files; removed when the page starts over or closes.
  const diskKeysRef = useRef(new Set<string>())

  const transferActive =
    state.outgoing.some((item) => item.status === 'queued' || item.status === 'sending' || item.status === 'verifying') ||
    state.incoming.some((item) => item.status === 'receiving' || item.status === 'verifying')
  useWakeLock(transferActive)

  const patch = useCallback((changes: Partial<OfflinePeerState>) => {
    setState((current) => ({ ...current, ...changes }))
  }, [])

  const updateOutgoing = useCallback((id: string, changes: Partial<OfflineOutgoing>) => {
    setState((current) => ({
      ...current,
      outgoing: current.outgoing.map((item) => (item.id === id ? { ...item, ...changes } : item)),
    }))
  }, [])

  const updateIncoming = useCallback((id: string, changes: Partial<OfflineIncoming>) => {
    setState((current) => ({
      ...current,
      incoming: current.incoming.map((item) => (item.id === id ? { ...item, ...changes } : item)),
    }))
  }, [])

  const teardown = useCallback(() => {
    sessionRef.current++
    sendQueueRef.current = Promise.resolve()
    if (connectTimerRef.current !== null) window.clearTimeout(connectTimerRef.current)
    connectTimerRef.current = null
    channelRef.current?.close()
    connectionRef.current?.close()
    channelRef.current = null
    connectionRef.current = null
    for (const resolve of resultWaitersRef.current.values()) resolve(false)
    resultWaitersRef.current.clear()
  }, [])

  useEffect(() => teardown, [teardown])

  /** Shows the emoji both devices must match: they differ if either code was swapped. */
  const showSas = useCallback(async () => {
    const connection = connectionRef.current
    const local = connection?.localDescription?.sdp
    const remote = connection?.remoteDescription?.sdp
    if (!connection || !local || !remote || !canDeriveSas()) return
    const localFp = sdpFingerprint(local)
    const remoteFp = sdpFingerprint(remote)
    if (!localFp || !remoteFp) return
    try {
      const sas = await deriveSas(hexToBytes(localFp), hexToBytes(remoteFp), 'clyp-offline-dtls')
      if (connectionRef.current === connection) patch({ sas })
    } catch {
      // No emoji: the transfer still works, it just cannot be checked by eye.
    }
  }, [patch])

  const fail = useCallback((message: string) => {
    teardown()
    patch({ phase: 'failed', error: message })
  }, [patch, teardown])

  const setupChannel = useCallback((channel: RTCDataChannel) => {
    channelRef.current = channel
    channel.binaryType = 'arraybuffer'
    type Receiving = {
      id: string
      name: string
      size: number
      type: string
      received: number
      hasher: Sha256 | null // streamed SHA-256, or null when checked by block root
      chunks: Uint8Array[] // in memory, or
      disk: OpfsTransferWriter | null // streamed to OPFS for large files
      diskKey: string
    }
    let current: Receiving | null = null
    let lastProgress = 0
    // Bytes the other device has made this one hold in memory, and the file count.
    let memoryBytes = 0
    let incomingCount = 0
    const seenIDs = new Set<string>()
    const reply = (id: string, ok: boolean) => {
      if (channel.readyState === 'open') channel.send(JSON.stringify({ t: 'result', id, ok }))
    }
    const dropCurrent = async () => {
      const dropped = current
      if (!dropped) return
      current = null
      if (dropped.disk) {
        await dropped.disk.abort()
        diskKeysRef.current.delete(dropped.diskKey)
      } else {
        memoryBytes -= dropped.size
      }
      updateIncoming(dropped.id, { status: 'failed', received: dropped.received })
    }

    const onChunk = async (data: ArrayBuffer) => {
      const file = current
      if (!file) return
      file.received += data.byteLength
      if (file.received > file.size) {
        await dropCurrent()
        reply(file.id, false)
        return
      }
      const bytes = new Uint8Array(data)
      file.hasher?.update(bytes)
      if (file.disk) await file.disk.write(data)
      else file.chunks.push(bytes)
      const now = Date.now()
      if (now - lastProgress >= PROGRESS_INTERVAL_MS) {
        lastProgress = now
        updateIncoming(file.id, { received: file.received })
      }
    }

    const onStart = async (message: Extract<ControlMessage, { t: 'start' }>) => {
      // Ignore repeated IDs and stop listing new files past the cap: both would
      // otherwise let the other device grow this page without limit.
      if (seenIDs.has(message.id) || incomingCount >= MAX_OFFLINE_INCOMING) {
        reply(message.id, false)
        return
      }
      seenIDs.add(message.id)
      incomingCount++
      await dropCurrent() // a new file before the previous one ended: the previous one failed
      // Large files go to the origin-private file system, so they need no memory.
      let disk: OpfsTransferWriter | null = null
      const diskKey = `offline-${message.id}`
      if (message.size >= OPFS_STREAM_THRESHOLD_BYTES && message.size <= MAX_OFFLINE_DISK_FILE_BYTES && isOpfsWritableSupported()) {
        try {
          disk = await openOpfsTransferWriter(diskKey, message.name, message.type)
          diskKeysRef.current.add(diskKey)
        } catch {
          disk = null
        }
      }
      const refused = disk
        ? false
        : message.size > MAX_OFFLINE_FILE_BYTES || memoryBytes + message.size > MAX_OFFLINE_SESSION_BYTES
      setState((s) => ({
        ...s,
        incoming: [...s.incoming, { id: message.id, name: message.name, size: message.size, received: 0, status: refused ? 'failed' : 'receiving' }],
      }))
      if (refused) {
        reply(message.id, false)
        return
      }
      if (!disk) memoryBytes += message.size
      current = {
        id: message.id,
        name: message.name,
        size: message.size,
        type: message.type,
        received: 0,
        hasher: message.check === 'root' ? null : new Sha256(),
        chunks: [],
        disk,
        diskKey,
      }
    }

    const onEnd = async (message: Extract<ControlMessage, { t: 'end' }>) => {
      const done = current
      if (!done || done.id !== message.id) return
      current = null
      // A streamed hash is checked now; a block root once the file is stored.
      let ok =
        done.received === done.size &&
        (done.hasher ? message.sha256 !== undefined && done.hasher.hex() === message.sha256 : message.root !== undefined)
      let blob: Blob | undefined
      if (ok) {
        updateIncoming(done.id, { status: 'verifying', received: done.size })
        try {
          blob = done.disk
            ? await done.disk.finish()
            : new Blob(done.chunks as BlobPart[], { type: done.type || 'application/octet-stream' })
          if (!done.hasher) {
            ok = (await blockRoot(blob)) === message.root
            if (!ok) blob = undefined
          }
        } catch {
          blob = undefined // disk full or the file system went away
        }
      }
      if (!blob) {
        if (done.disk) {
          await done.disk.abort()
          diskKeysRef.current.delete(done.diskKey)
        } else {
          memoryBytes -= done.size
        }
      }
      updateIncoming(done.id, blob ? { status: 'received', blob, received: done.size } : { status: 'failed', received: done.received })
      reply(done.id, Boolean(blob))
    }

    // Messages are handled strictly in order, even when a step waits (a Blob
    // chunk to read, a disk write), so bytes never land in the wrong file.
    let inbox = Promise.resolve()
    const handle = async (data: unknown) => {
      if (typeof data === 'string') {
        const message = parseControlMessage(data)
        if (!message) return
        if (message.t === 'hello') peerRootRef.current = message.root
        else if (message.t === 'start') await onStart(message)
        else if (message.t === 'end') await onEnd(message)
        else if (message.t === 'abort') {
          if (current?.id === message.id) await dropCurrent()
        } else {
          resultWaitersRef.current.get(message.id)?.(message.ok)
          resultWaitersRef.current.delete(message.id)
        }
        return
      }
      // Some browsers ignore binaryType and deliver Blobs.
      if (data instanceof ArrayBuffer) await onChunk(data)
      else if (data instanceof Blob) await onChunk(await data.arrayBuffer())
      else if (ArrayBuffer.isView(data)) await onChunk(new Uint8Array(data.buffer, data.byteOffset, data.byteLength).slice().buffer)
    }

    peerRootRef.current = false
    const sayHello = () => {
      if (channel.readyState === 'open') channel.send(JSON.stringify({ t: 'hello', root: blockHashAvailable() }))
    }
    channel.onopen = () => {
      if (connectTimerRef.current !== null) window.clearTimeout(connectTimerRef.current)
      connectTimerRef.current = null
      patch({ phase: 'connected', code: '', error: undefined })
      sayHello()
      void showSas()
    }
    // An answering side can get the channel already open, when onopen never fires.
    if (channel.readyState === 'open') sayHello()
    channel.onclose = () => {
      inbox = inbox.then(() => dropCurrent())
      for (const resolve of resultWaitersRef.current.values()) resolve(false)
      resultWaitersRef.current.clear()
      setState((s) => (s.phase === 'connected' ? { ...s, phase: 'failed', error: 'The other device disconnected.' } : s))
    }
    channel.onmessage = (event) => {
      inbox = inbox.then(() => handle(event.data)).catch(() => dropCurrent())
    }
  }, [patch, showSas, updateIncoming])

  const createConnection = useCallback(() => {
    teardown()
    // No ICE servers: offline means host candidates on the local network only.
    const connection = new RTCPeerConnection({ iceServers: [] })
    connectionRef.current = connection
    const unreachable = () => {
      if (connectionRef.current !== connection) return
      fail('The devices could not reach each other. Check that both are on the same Wi-Fi or hotspot, and that it does not isolate devices (guest networks often do).')
    }
    // ICE fails a few seconds before the overall connection state does.
    connection.oniceconnectionstatechange = () => {
      if (connection.iceConnectionState === 'failed') unreachable()
    }
    connection.onconnectionstatechange = () => {
      if (connection.connectionState === 'failed') unreachable()
    }
    connection.ondatachannel = (event) => setupChannel(event.channel)
    return connection
  }, [fail, setupChannel, teardown])

  const startConnectTimer = useCallback((timeoutMs: number) => {
    if (connectTimerRef.current !== null) window.clearTimeout(connectTimerRef.current)
    connectTimerRef.current = window.setTimeout(() => {
      if (channelRef.current?.readyState !== 'open') {
        fail('The devices did not connect. Check that both are on the same Wi-Fi or hotspot, then start again.')
      }
    }, timeoutMs)
  }, [fail])

  /** Host: create an offer and show it as a code. */
  const host = useCallback(async () => {
    setState({ ...INITIAL, phase: 'preparing', role: 'host' })
    try {
      const connection = createConnection()
      setupChannel(connection.createDataChannel('clyp-offline', { ordered: true }))
      await connection.setLocalDescription(await connection.createOffer())
      await waitForGathering(connection)
      const sdp = connection.localDescription?.sdp
      if (!sdp) throw new Error('no offer')
      if (countCandidates(sdp) === 0) throw new OfflineSignalError(NO_ADDRESS)
      patch({ phase: 'show-offer', code: await encodeSignal('offer', sdp) })
    } catch (error) {
      fail(describe(error))
    }
  }, [createConnection, fail, patch, setupChannel])

  /** Guest: read the host's offer and show an answer code. */
  const join = useCallback(async (offerText: string) => {
    setState({ ...INITIAL, phase: 'preparing', role: 'guest' })
    try {
      const { kind, sdp } = await decodeSignal(offerText)
      if (kind !== 'offer') throw new OfflineSignalError('This is an answer code. Scan the code on the device that pressed “Start”.')
      if (!sdpFingerprint(sdp)) throw new OfflineSignalError(UNSAFE_CODE)
      const connection = createConnection()
      await connection.setRemoteDescription({ type: 'offer', sdp })
      await connection.setLocalDescription(await connection.createAnswer())
      await waitForGathering(connection)
      const answer = connection.localDescription?.sdp
      if (!answer) throw new Error('no answer')
      if (countCandidates(answer) === 0) throw new OfflineSignalError(NO_ADDRESS)
      patch({ phase: 'show-answer', code: await encodeSignal('answer', answer) })
      startConnectTimer(GUEST_WAIT_MS)
    } catch (error) {
      fail(describe(error))
    }
  }, [createConnection, fail, patch, startConnectTimer])

  /** Host: read the guest's answer to finish connecting. Returns an error message, if any. */
  const acceptAnswer = useCallback(async (answerText: string): Promise<string | null> => {
    const connection = connectionRef.current
    if (!connection || connection.signalingState !== 'have-local-offer') return 'Start again on both devices.'
    try {
      const { kind, sdp } = await decodeSignal(answerText)
      if (kind !== 'answer') return 'This is your own code. Scan the code shown on the other device.'
      if (!sdpFingerprint(sdp)) return UNSAFE_CODE
      await connection.setRemoteDescription({ type: 'answer', sdp })
      patch({ phase: 'connecting' })
      startConnectTimer(CONNECT_TIMEOUT_MS)
      return null
    } catch (error) {
      return describe(error)
    }
  }, [patch, startConnectTimer])

  const sendOne = useCallback(async (file: File, id: string, session: number) => {
    const channel = channelRef.current
    if (session !== sessionRef.current || !channel || channel.readyState !== 'open') throw new Error('closed')
    updateOutgoing(id, { status: 'sending' })
    const result = new Promise<boolean>((resolve) => resultWaitersRef.current.set(id, resolve))
    // A peer that accepts smaller messages (some advertise 64 KiB or less) would drop larger ones.
    const maxMessage = connectionRef.current?.sctp?.maxMessageSize
    const chunkBytes = maxMessage && maxMessage > 0 ? Math.min(CHUNK_BYTES, maxMessage) : CHUNK_BYTES
    // Both sides hash natively: check by block root, hashed from the local file
    // while the bytes go out. Otherwise stream the (slower) JavaScript SHA-256.
    const useRoot = peerRootRef.current && blockHashAvailable()
    const hasher = useRoot ? null : new Sha256()
    const rootAbort = new AbortController()
    const rootPromise = useRoot ? blockRoot(file, { signal: rootAbort.signal }) : null
    rootPromise?.catch(() => undefined) // awaited below; an early failure must not go unhandled
    try {
      channel.bufferedAmountLowThreshold = BUFFER_LOW
      channel.send(
        JSON.stringify({ t: 'start', id, name: file.name, size: file.size, type: file.type, ...(useRoot ? { check: 'root' } : {}) }),
      )
      let lastProgress = 0
      for (let offset = 0; offset < file.size; offset += SLAB_BYTES) {
        const slab = new Uint8Array(await file.slice(offset, Math.min(offset + SLAB_BYTES, file.size)).arrayBuffer())
        hasher?.update(slab)
        for (let sub = 0; sub < slab.byteLength; sub += chunkBytes) {
          if (channel.bufferedAmount > BUFFER_HIGH && !(await waitForBufferLow(channel, BUFFER_LOW, STALL_TIMEOUT_MS))) {
            throw new Error('stalled')
          }
          if (session !== sessionRef.current || channel.readyState !== 'open') throw new Error('closed')
          const end = Math.min(sub + chunkBytes, slab.byteLength)
          channel.send(slab.subarray(sub, end))
          const now = Date.now()
          if (now - lastProgress >= PROGRESS_INTERVAL_MS) {
            lastProgress = now
            updateOutgoing(id, { sent: offset + end })
          }
        }
      }
      if (rootPromise) {
        const root = await rootPromise
        if (!root) throw new Error('hash')
        if (session !== sessionRef.current || channel.readyState !== 'open') throw new Error('closed')
        channel.send(JSON.stringify({ t: 'end', id, root }))
      } else {
        channel.send(JSON.stringify({ t: 'end', id, sha256: hasher!.hex() }))
      }
    } catch (error) {
      rootAbort.abort()
      // Tell the other device to drop the partial file, and stop waiting for its result.
      resultWaitersRef.current.delete(id)
      if (channel.readyState === 'open') {
        try {
          channel.send(JSON.stringify({ t: 'abort', id }))
        } catch {
          // The channel closed meanwhile; the other side fails the file on close.
        }
      }
      throw error
    }
    updateOutgoing(id, { status: 'verifying', sent: file.size })
    const ok = await result
    updateOutgoing(id, { status: ok ? 'sent' : 'failed' })
  }, [updateOutgoing])

  /** Sends files one after another; the other device verifies each by SHA-256. */
  const sendFiles = useCallback((files: File[]) => {
    // The receiver refuses files it cannot hold (no OPFS, too large for memory).
    const accepted = files.filter((file) => file.size <= MAX_OFFLINE_DISK_FILE_BYTES)
    const entries = files.map((file) => ({
      file,
      entry: {
        id: randomTransferID(),
        name: file.name,
        size: file.size,
        sent: 0,
        status: accepted.includes(file) ? 'queued' : 'failed',
      } satisfies OfflineOutgoing,
    }))
    setState((s) => ({ ...s, outgoing: [...s.outgoing, ...entries.map((item) => item.entry)] }))
    const session = sessionRef.current
    for (const { file, entry } of entries) {
      if (entry.status === 'failed') continue
      sendQueueRef.current = sendQueueRef.current
        .then(() => sendOne(file, entry.id, session))
        .catch(() => updateOutgoing(entry.id, { status: 'failed' }))
    }
  }, [sendOne, updateOutgoing])

  const removeDiskFiles = useCallback(() => {
    for (const key of diskKeysRef.current) void removeOpfsTransfer(key)
    diskKeysRef.current.clear()
  }, [])

  useEffect(() => removeDiskFiles, [removeDiskFiles])

  const reset = useCallback(() => {
    teardown()
    removeDiskFiles()
    setState(INITIAL)
  }, [removeDiskFiles, teardown])

  return { state, host, join, acceptAnswer, sendFiles, reset }
}
