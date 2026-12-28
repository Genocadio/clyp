import type { RoomJoinRequest } from '@/lib/api/types'

/**
 * Waits for the decision on a room join request over a WebSocket the server
 * pushes to, instead of polling. The server sends the current status first,
 * so every (re)connect also catches up on anything missed while offline.
 *
 * If the socket cannot be used (a proxy that blocks WebSockets), each retry
 * also asks over HTTP once, so a decision is still noticed, just later.
 */
export type JoinOutcome =
  | { kind: 'approved'; request: RoomJoinRequest }
  | { kind: 'rejected'; request: RoomJoinRequest }
  | { kind: 'expired'; request: RoomJoinRequest }
  | { kind: 'unavailable'; reason: string }

export interface JoinStatusEvent {
  type: 'join_status'
  request?: RoomJoinRequest
  error?: string
}

interface SocketLike {
  onopen: ((event: unknown) => void) | null
  onmessage: ((event: { data: unknown }) => void) | null
  onclose: ((event: unknown) => void) | null
  onerror: ((event: unknown) => void) | null
  send(data: string): void
  close(): void
}

export interface WatchJoinOptions {
  url: string
  statusToken: string
  signal?: AbortSignal
  /** One HTTP status read, used when the socket keeps failing. Throw for "unavailable". */
  checkOnce?: () => Promise<RoomJoinRequest>
  /** Called with true while the socket is down and retrying, false once it is back. */
  onConnectionProblem?: (problem: boolean) => void
  /** Consecutive disconnects before reporting a connection problem. Defaults to 1. */
  reportAfterFailures?: number
  createSocket?: (url: string) => SocketLike
  /** Backoff between reconnects, in ms (tests shorten it). */
  retryDelays?: number[]
}

const DEFAULT_RETRY_DELAYS = [1000, 2000, 4000, 8000, 10000]
/** Errors after which waiting can never succeed. */
const FINAL_ERRORS = new Set(['join_not_found', 'forbidden', 'room_unavailable'])

export class JoinWatchAborted extends Error {
  constructor() {
    super('Stopped waiting for the join decision.')
    this.name = 'JoinWatchAborted'
  }
}

export function outcomeFor(request: RoomJoinRequest): JoinOutcome | null {
  if (request.status === 'approved') return { kind: 'approved', request }
  if (request.status === 'rejected') return { kind: 'rejected', request }
  if (request.status === 'expired') return { kind: 'expired', request }
  return null
}

function isDocumentHidden(): boolean {
  return typeof document !== 'undefined' && document.hidden
}

interface PushSocketOptions {
  url: string
  /** The first message, sent as soon as the socket opens. */
  auth: Record<string, string>
  signal?: AbortSignal
  createSocket?: (url: string) => SocketLike
  retryDelays?: number[]
  reportAfterFailures?: number
  onConnectionProblem?: (problem: boolean) => void
  /** Handles one parsed message. Call healthy() once the server answered properly. */
  onMessage: (message: unknown, healthy: () => void) => void
  /** Runs before each reconnect, with the number of failures so far and a healthy() callback for HTTP reachability. */
  beforeRetry?: (failures: number, healthy: () => void) => Promise<void> | void
}

/**
 * A WebSocket the server pushes to, reopened with backoff when it drops,
 * until stop() or the abort signal.
 */
function openPushSocket(options: PushSocketOptions): { stop: () => void } {
  const createSocket = options.createSocket ?? ((url: string) => new WebSocket(url) as unknown as SocketLike)
  const delays = options.retryDelays ?? DEFAULT_RETRY_DELAYS
  const reportThreshold = Math.max(1, options.reportAfterFailures ?? 1)
  let socket: SocketLike | null = null
  let retryTimer: ReturnType<typeof setTimeout> | null = null
  let failures = 0
  let reportedProblem = false
  let stopped = false

  const clearRetryTimer = () => {
    if (retryTimer !== null) {
      clearTimeout(retryTimer)
      retryTimer = null
    }
  }

  const reportProblem = () => {
    if (stopped || reportedProblem || isDocumentHidden()) return
    reportedProblem = true
    options.onConnectionProblem?.(true)
  }

  const healthy = () => {
    failures = 0
    if (!reportedProblem) return
    reportedProblem = false
    options.onConnectionProblem?.(false)
  }

  const wakeReconnect = () => {
    if (stopped || isDocumentHidden()) return
    if (socket !== null) return
    if (retryTimer !== null) {
      clearRetryTimer()
      open()
    }
  }

  const stop = () => {
    if (stopped) return
    stopped = true
    clearRetryTimer()
    options.signal?.removeEventListener('abort', stop)
    if (typeof window !== 'undefined') window.removeEventListener('online', wakeReconnect)
    if (typeof document !== 'undefined') document.removeEventListener('visibilitychange', wakeReconnect)
    const current = socket
    socket = null
    if (current) {
      current.onclose = null
      current.onerror = null
      current.onmessage = null
      current.close()
    }
  }

  const scheduleRetry = () => {
    if (stopped) return
    const delay = delays[Math.min(failures, delays.length - 1)]
    failures++
    if (failures >= reportThreshold) {
      reportProblem()
    }
    clearRetryTimer()
    retryTimer = setTimeout(() => {
      retryTimer = null
      void (async () => {
        await options.beforeRetry?.(failures, healthy)
        open()
      })()
    }, delay)
  }

  const open = () => {
    if (stopped) return
    let next: SocketLike
    try {
      next = createSocket(options.url)
    } catch {
      scheduleRetry()
      return
    }
    socket = next
    next.onopen = () => next.send(JSON.stringify(options.auth))
    next.onmessage = (event) => {
      let message: unknown
      try {
        message = JSON.parse(String(event.data))
      } catch {
        return
      }
      options.onMessage(message, healthy)
    }
    next.onerror = () => undefined // onclose follows
    next.onclose = () => {
      if (socket !== next) return
      socket = null
      scheduleRetry()
    }
  }

  if (options.signal?.aborted) {
    stopped = true
  } else {
    options.signal?.addEventListener('abort', stop, { once: true })
    if (typeof window !== 'undefined') window.addEventListener('online', wakeReconnect)
    if (typeof document !== 'undefined') document.addEventListener('visibilitychange', wakeReconnect)
    open()
  }
  return { stop }
}

export function watchJoinRequest(options: WatchJoinOptions): Promise<JoinOutcome> {
  return new Promise<JoinOutcome>((resolve, reject) => {
    if (options.signal?.aborted) {
      reject(new JoinWatchAborted())
      return
    }
    let settled = false
    const finish = (outcome: JoinOutcome | Error) => {
      if (settled) return
      settled = true
      options.signal?.removeEventListener('abort', onAbort)
      push.stop()
      options.onConnectionProblem?.(false)
      if (outcome instanceof Error) reject(outcome)
      else resolve(outcome)
    }
    const onAbort = () => finish(new JoinWatchAborted())
    options.signal?.addEventListener('abort', onAbort, { once: true })

    const push = openPushSocket({
      url: options.url,
      auth: { type: 'authenticate', status_token: options.statusToken },
      createSocket: options.createSocket,
      retryDelays: options.retryDelays,
      reportAfterFailures: options.reportAfterFailures ?? 1,
      onConnectionProblem: options.onConnectionProblem,
      onMessage: (raw, healthy) => {
        const message = raw as JoinStatusEvent
        if (message?.type !== 'join_status') return
        if (message.error) {
          if (FINAL_ERRORS.has(message.error)) finish({ kind: 'unavailable', reason: message.error })
          return // e.g. too_many_watchers: the close that follows triggers a retry
        }
        if (!message.request) return
        healthy()
        const outcome = outcomeFor(message.request)
        if (outcome) finish(outcome)
      },
      // After a couple of failed sockets, also ask over HTTP: WebSockets may be blocked.
      beforeRetry: async (failures, healthy) => {
        if (failures < 2 || !options.checkOnce || settled) return
        try {
          const current = await options.checkOnce()
          healthy()
          const outcome = outcomeFor(current)
          if (outcome) finish(outcome)
        } catch (error) {
          finish({ kind: 'unavailable', reason: error instanceof Error ? error.message : 'unavailable' })
        }
      },
    })
  })
}

export interface PendingListEvent {
  type: 'join_requests'
  requests?: RoomJoinRequest[]
  error?: string
}

export interface FollowPendingOptions {
  url: string
  participantToken: string
  signal: AbortSignal
  /** The room's current pending list, on every change and after each reconnect. */
  onRequests: (requests: RoomJoinRequest[]) => void
  /** The room expired or was closed: following stops. */
  onGone: () => void
  /** The token is not (or no longer) the room's host: following stops. */
  onForbidden: () => void
  /** One HTTP read of the list when sockets keep failing; throw 'room_unavailable' when gone. */
  checkOnce?: () => Promise<RoomJoinRequest[]>
  onConnectionProblem?: (problem: boolean) => void
  /** Consecutive disconnects before reporting a connection problem. Defaults to 3 for silent background recovery. */
  reportAfterFailures?: number
  createSocket?: (url: string) => SocketLike
  retryDelays?: number[]
}

/**
 * Follows a reserved room's pending join list for its host, who has no
 * signaling socket yet. Replaces polling the list over HTTP.
 */
export function followPendingRequests(options: FollowPendingOptions): void {
  let done = false
  const end = (then: () => void) => {
    if (done) return
    done = true
    push.stop()
    options.onConnectionProblem?.(false)
    then()
  }
  const push = openPushSocket({
    url: options.url,
    auth: { type: 'authenticate', participant_token: options.participantToken },
    signal: options.signal,
    createSocket: options.createSocket,
    retryDelays: options.retryDelays,
    reportAfterFailures: options.reportAfterFailures ?? 3,
    onConnectionProblem: options.onConnectionProblem,
    onMessage: (raw, healthy) => {
      const message = raw as PendingListEvent
      if (message?.type !== 'join_requests') return
      if (message.error === 'room_unavailable') return end(options.onGone)
      if (message.error === 'forbidden') return end(options.onForbidden)
      if (message.error) return
      healthy()
      options.onRequests(Array.isArray(message.requests) ? message.requests : [])
    },
    beforeRetry: async (failures, healthy) => {
      if (failures < 2 || !options.checkOnce || done || options.signal.aborted) return
      try {
        const requests = await options.checkOnce()
        if (!done && !options.signal.aborted) {
          healthy()
          options.onRequests(requests)
        }
      } catch (error) {
        if (error instanceof Error && error.message === 'room_unavailable' && !options.signal.aborted) end(options.onGone)
        // Anything else: keep trying the socket.
      }
    },
  })
}
