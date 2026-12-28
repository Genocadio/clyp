// Extracted from use-live-room.ts; behavior unchanged.
import type { PeerTransportPath, TransferRoute, TransferTelemetry } from './types'

/**
 * Waits until the DataChannel buffer drains below the limit.
 * Returns false when the buffer does not drain in time: the link is stalled.
 */
export function waitForBufferLow(
  channel: RTCDataChannel,
  limit: number,
  timeoutMs: number,
  onProgress?: () => void,
): Promise<boolean> {
  if (channel.readyState !== 'open' || channel.bufferedAmount <= limit) {
    onProgress?.()
    return Promise.resolve(true)
  }
  return new Promise((resolve) => {
    let pollTimer: number | null = null
    let timeoutTimer: number | null = null
    let settled = false
    const onDrained = () => {
      onProgress?.()
      settle(true)
    }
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
    // Fallback poll guards against browsers (notably Firefox) occasionally missing bufferedamountlow,
    // and keeps sender progress gliding smoothly while the SCTP buffer drains.
    pollTimer = window.setInterval(() => {
      onProgress?.()
      if (channel.readyState !== 'open' || channel.bufferedAmount <= limit) {
        settle(true)
      }
    }, 50)
  })
}

/**
 * Waits until at least one open channel in `channels` drains below `limit`.
 * Returns false if every open channel stalls past `timeoutMs`.
 */
export function waitForAnyBufferLow(
  channels: RTCDataChannel[],
  limit: number,
  timeoutMs: number,
  onProgress?: () => void,
): Promise<boolean> {
  const hasReady = () => channels.some((ch) => ch.readyState === 'open' && ch.bufferedAmount <= limit)
  const hasOpen = () => channels.some((ch) => ch.readyState === 'open')
  if (!hasOpen() || hasReady()) {
    onProgress?.()
    return Promise.resolve(true)
  }
  return new Promise((resolve) => {
    let pollTimer: number | null = null
    let timeoutTimer: number | null = null
    let settled = false
    const onCheck = () => {
      onProgress?.()
      if (!hasOpen() || hasReady()) settle(true)
    }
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
      for (const ch of channels) {
        ch.removeEventListener('bufferedamountlow', onCheck)
        ch.removeEventListener('close', onCheck)
        ch.removeEventListener('error', onCheck)
      }
      resolve(drained)
    }
    for (const ch of channels) {
      ch.addEventListener('bufferedamountlow', onCheck)
      ch.addEventListener('close', onCheck)
      ch.addEventListener('error', onCheck)
    }
    timeoutTimer = window.setTimeout(() => settle(false), timeoutMs)
    pollTimer = window.setInterval(onCheck, 50)
  })
}

/**
 * Waits until all open channels in `channels` have drained to 0 buffered bytes.
 */
export function waitForAllBuffersDrained(
  channels: RTCDataChannel[],
  timeoutMs: number,
  onProgress?: () => void,
): Promise<boolean> {
  const allDrained = () => channels.every((ch) => ch.readyState !== 'open' || ch.bufferedAmount === 0)
  if (allDrained()) {
    onProgress?.()
    return Promise.resolve(true)
  }
  return new Promise((resolve) => {
    let pollTimer: number | null = null
    let timeoutTimer: number | null = null
    let settled = false
    const onCheck = () => {
      onProgress?.()
      if (allDrained()) settle(true)
    }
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
      for (const ch of channels) {
        ch.removeEventListener('bufferedamountlow', onCheck)
        ch.removeEventListener('close', onCheck)
        ch.removeEventListener('error', onCheck)
      }
      resolve(drained)
    }
    for (const ch of channels) {
      ch.addEventListener('bufferedamountlow', onCheck)
      ch.addEventListener('close', onCheck)
      ch.addEventListener('error', onCheck)
    }
    timeoutTimer = window.setTimeout(() => settle(false), timeoutMs)
    pollTimer = window.setInterval(onCheck, 50)
  })
}

export function webrtcModeLabel(path: PeerTransportPath): TransferTelemetry['mode'] {
  if (path === 'lan') return 'webrtc_lan'
  if (path === 'p2p') return 'webrtc_p2p'
  if (path === 'turn') return 'webrtc_turn'
  return 'webrtc_unknown'
}

export async function detectTransportPath(connection: RTCPeerConnection): Promise<PeerTransportPath> {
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

export function uploadViaHttpRelay(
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

/** Maps a detected WebRTC path to the route shown to the user; unknown paths show nothing. */
export function routeForPath(path: PeerTransportPath): TransferRoute | undefined {
  return path === 'unknown' ? undefined : path
}
