import type {
  AccessRequest,
  CodeIssue,
  CreateShareResponse,
  RecoveryBundleResponse,
  DownloadClaim,
  DownloadLease,
  Item,
  RecipientSession,
  ResolveResult,
  RoomCreatedResponse,
  RoomICEServers,
  RoomJoinRequest,
  RoomJoinResponse,
  RoomParticipant,
  RoomTicket,
  LiveRoom,
  Share,
  Upload,
} from './types'

export type Transport = (input: RequestInfo | URL, init?: RequestInit) => Promise<Response>

export interface ApiErrorDetails {
  retryAfterSeconds?: number
  uploadOffset?: number
}

export class ApiError extends Error {
  readonly status: number
  readonly code: string
  readonly retryAfterSeconds?: number
  readonly uploadOffset?: number

  constructor(status: number, code: string, message: string, details: ApiErrorDetails = {}) {
    super(message)
    this.name = 'ApiError'
    this.status = status
    this.code = code
    this.retryAfterSeconds = details.retryAfterSeconds
    this.uploadOffset = details.uploadOffset
  }
}

function normalizeAccessRequest<T extends AccessRequest>(request: T): T {
  return { ...request, status: request.status.toLowerCase() as AccessRequest['status'] }
}

function normalizeShareStatus(status: Share['status']): Share['status'] {
  return status.toLowerCase() as Share['status']
}

function normalizeShare(share: Share): Share {
  return { ...share, status: normalizeShareStatus(share.status) }
}

function normalizeUpload(upload: Upload): Upload {
  return { ...upload, status: upload.status.toLowerCase() as Upload['status'] }
}

export function isAbortError(error: unknown): boolean {
  return error instanceof DOMException && error.name === 'AbortError'
}

interface SendOptions {
  method?: 'GET' | 'POST' | 'PATCH' | 'DELETE'
  token?: string
  json?: unknown
  body?: Blob
  headers?: Record<string, string>
  signal?: AbortSignal
}

async function toApiError(response: Response): Promise<ApiError> {
  const payload = (await response.json().catch(() => null)) as {
    error?: { code?: unknown; message?: unknown }
  } | null
  const code = typeof payload?.error?.code === 'string' ? payload.error.code : `http_${response.status}`
  const message = typeof payload?.error?.message === 'string' ? payload.error.message : `Request failed (${response.status}).`
  const retryAfter = Number.parseInt(response.headers.get('Retry-After') ?? '', 10)
  const uploadOffset = Number.parseInt(response.headers.get('Upload-Offset') ?? '', 10)
  return new ApiError(response.status, code, message, {
    retryAfterSeconds: Number.isFinite(retryAfter) ? retryAfter : undefined,
    uploadOffset: Number.isFinite(uploadOffset) ? uploadOffset : undefined,
  })
}

export type ChunkedRelaySupport = 'unknown' | 'supported' | 'unsupported'

let chunkedRelaySupport: ChunkedRelaySupport = 'unknown'

/** Reports whether the active backend advertised multi-PUT chunked relay uploads. */
export function getChunkedRelaySupport(): ChunkedRelaySupport {
  return chunkedRelaySupport
}

/**
 * Typed endpoint functions for the Clyp HTTP API.
 */
export function createApiClient(apiBasePath: string, transport: Transport) {
  async function send(path: string, options: SendOptions = {}): Promise<Response> {
    const headers = new Headers(options.headers)
    headers.set('Accept', 'application/json')
    if (options.token) headers.set('Authorization', `Bearer ${options.token}`)

    let body: BodyInit | undefined = options.body
    if (options.json !== undefined) {
      headers.set('Content-Type', 'application/json')
      body = JSON.stringify(options.json)
    }

    let response: Response
    try {
      response = await transport(`${apiBasePath}${path}`, {
        method: options.method ?? 'GET',
        headers,
        body,
        signal: options.signal,
        cache: 'no-store',
      })
    } catch (error) {
      if (isAbortError(error)) throw error
      throw new ApiError(0, 'network_error', 'The connection failed.')
    }

    if (!response.ok) throw await toApiError(response)
    if (path.startsWith('/v1/rooms')) {
      chunkedRelaySupport = response.headers.get('X-Clyp-Relay-Chunked') === '1' ? 'supported' : 'unsupported'
    }
    return response
  }

  async function json<T>(path: string, options?: SendOptions): Promise<T> {
    const response = await send(path, options)
    return (await response.json()) as T
  }

  async function discard(path: string, options: SendOptions): Promise<void> {
    await send(path, options)
  }

  return {
    health: () => json<{ status: string }>('/healthz'),
    ready: () => json<{ status: string }>('/readyz'),

    createRoom: () => json<RoomCreatedResponse>('/v1/rooms', { method: 'POST', json: {} }),
    activateRoom: (roomId: string, participantToken: string, mode?: 'session' | 'quick_send' | 'direct_session') =>
      json<{ room: LiveRoom }>(`/v1/rooms/${encodeURIComponent(roomId)}/activate`, {
        method: 'POST',
        token: participantToken,
        json: mode ? { mode } : {},
      }),
    upgradeRoomToSession: (
      roomId: string,
      participantToken: string,
      action: 'request' | 'approve' | 'reject' = 'request',
    ) =>
      json<{ room: LiveRoom; upgraded: boolean }>(`/v1/rooms/${encodeURIComponent(roomId)}/upgrade`, {
        method: 'POST',
        token: participantToken,
        json: { action },
      }),
    setRoomPIN: (roomId: string, participantToken: string, pin: string) =>
      discard(`/v1/rooms/${encodeURIComponent(roomId)}/pin`, {
        method: 'PATCH',
        token: participantToken,
        json: { pin },
      }),
    releaseRoomReservation: (roomId: string, participantToken: string) =>
      discard(`/v1/rooms/${encodeURIComponent(roomId)}/reservation`, {
        method: 'DELETE',
        token: participantToken,
      }),
    closeRoom: (roomId: string, participantToken: string) =>
      discard(`/v1/rooms/${encodeURIComponent(roomId)}/close`, {
        method: 'POST',
        token: participantToken,
        json: {},
      }),
    leaveRoom: (roomId: string, participantToken: string) =>
      discard(`/v1/rooms/${encodeURIComponent(roomId)}/leave`, {
        method: 'POST',
        token: participantToken,
        json: {},
      }),
    bindRoomCodeToShare: (roomId: string, participantToken: string, managementToken: string) =>
      json<CodeIssue>(`/v1/rooms/${encodeURIComponent(roomId)}/bind-link`, {
        method: 'POST',
        token: managementToken,
        json: { participant_token: participantToken },
      }),
    requestRoomJoin: (code: string, pin = '', requesterName = '') =>
      json<RoomJoinResponse>('/v1/rooms/join-requests', {
        method: 'POST',
        json: requesterName ? { code, pin, requester_name: requesterName } : { code, pin },
      }),
    getRoomJoinStatus: (requestId: string, statusToken: string) =>
      json<{ request: RoomJoinRequest }>(`/v1/rooms/join-requests/${encodeURIComponent(requestId)}`, {
        token: statusToken,
      }),
    requestRoomRejoin: (roomId: string, participantToken: string) =>
      json<{ request: RoomJoinRequest; status_token: string }>(
        `/v1/rooms/${encodeURIComponent(roomId)}/rejoin-requests`,
        { method: 'POST', token: participantToken, json: {} },
      ),
    listRoomJoinRequests: (roomId: string, participantToken: string) =>
      json<{ requests: RoomJoinRequest[] }>(`/v1/rooms/${encodeURIComponent(roomId)}/join-requests`, {
        token: participantToken,
      }),
    decideRoomJoin: (roomId: string, requestId: string, participantToken: string, decision: 'approve' | 'reject') =>
      discard(
        `/v1/rooms/${encodeURIComponent(roomId)}/join-requests/${encodeURIComponent(requestId)}/${decision}`,
        { method: 'POST', token: participantToken, json: {} },
      ),
    listRoomParticipants: (roomId: string, participantToken: string) =>
      json<{ participants: RoomParticipant[] }>(`/v1/rooms/${encodeURIComponent(roomId)}/participants`, {
        token: participantToken,
      }),
    disconnectRoomParticipant: (roomId: string, participantToken: string, participantID: string) =>
      discard(
        `/v1/rooms/${encodeURIComponent(roomId)}/participants/${encodeURIComponent(participantID)}`,
        { method: 'DELETE', token: participantToken },
      ),
    createRoomTicket: (roomId: string, participantToken: string) =>
      json<RoomTicket>(`/v1/rooms/${encodeURIComponent(roomId)}/ticket`, {
        method: 'POST',
        token: participantToken,
        json: {},
      }),
    getRoomICEServers: (roomId: string, participantToken: string) =>
      json<RoomICEServers>(`/v1/rooms/${encodeURIComponent(roomId)}/ice-servers`, {
        token: participantToken,
      }),
    roomSignalUrl: (roomId: string) => {
      const baseURL = process.env.NODE_ENV === 'development'
        ? process.env.NEXT_PUBLIC_CLYP_DEV_API_ORIGIN ?? window.location.href
        : window.location.href
      const url = new URL(`${apiBasePath}/v1/rooms/${encodeURIComponent(roomId)}/signal`, baseURL)
      url.protocol = url.protocol === 'https:' ? 'wss:' : 'ws:'
      return url.toString()
    },
    /** WebSocket that pushes one join request's status to the waiting joiner. */
    roomJoinEventsUrl: (requestId: string) => {
      const baseURL = process.env.NODE_ENV === 'development'
        ? process.env.NEXT_PUBLIC_CLYP_DEV_API_ORIGIN ?? window.location.href
        : window.location.href
      const url = new URL(`${apiBasePath}/v1/rooms/join-requests/${encodeURIComponent(requestId)}/events`, baseURL)
      url.protocol = url.protocol === 'https:' ? 'wss:' : 'ws:'
      return url.toString()
    },
    /** WebSocket that pushes a reserved room's pending join list to its host. */
    roomPendingEventsUrl: (roomId: string) => {
      const baseURL = process.env.NODE_ENV === 'development'
        ? process.env.NEXT_PUBLIC_CLYP_DEV_API_ORIGIN ?? window.location.href
        : window.location.href
      const url = new URL(`${apiBasePath}/v1/rooms/${encodeURIComponent(roomId)}/join-requests/events`, baseURL)
      url.protocol = url.protocol === 'https:' ? 'wss:' : 'ws:'
      return url.toString()
    },
    roomRelayUrl: (roomId: string, transferId: string, params?: { to?: string; size?: number; offset?: number }) => {
      const baseURL = process.env.NODE_ENV === 'development'
        ? process.env.NEXT_PUBLIC_CLYP_DEV_API_ORIGIN ?? window.location.href
        : window.location.href
      const url = new URL(
        `${apiBasePath}/v1/rooms/${encodeURIComponent(roomId)}/relay/${encodeURIComponent(transferId)}`,
        baseURL,
      )
      if (params?.to) url.searchParams.set('to', params.to)
      if (typeof params?.size === 'number' && params.size >= 0) url.searchParams.set('size', String(params.size))
      if (typeof params?.offset === 'number' && params.offset > 0) url.searchParams.set('offset', String(params.offset))
      return url.toString()
    },
    nearbyWsUrl: (preferredName?: string, clientId?: string) => {
      const baseURL = process.env.NODE_ENV === 'development'
        ? process.env.NEXT_PUBLIC_CLYP_DEV_API_ORIGIN ?? window.location.href
        : window.location.href
      const url = new URL(`${apiBasePath}/v1/nearby/ws`, baseURL)
      if (preferredName) url.searchParams.set('name', preferredName)
      if (clientId) url.searchParams.set('client', clientId)
      url.protocol = url.protocol === 'https:' ? 'wss:' : 'ws:'
      return url.toString()
    },

    createShare: async (lifetimeSeconds: number) => {
      const result = await json<CreateShareResponse>('/v1/shares', {
        method: 'POST',
        json: { lifetime_seconds: lifetimeSeconds, require_approval: false },
      })
      return { ...result, share: normalizeShare(result.share) }
    },
    getShare: async (shareId: string, token: string) => {
      const result = await json<{ share: Share }>(`/v1/shares/${shareId}`, { token })
      return { share: normalizeShare(result.share) }
    },
    updateShare: async (shareId: string, token: string, input: { lifetime_seconds?: number; pin?: string | null }) => {
      const result = await json<{ share: Share }>(`/v1/shares/${shareId}`, { method: 'PATCH', token, json: input })
      return { share: normalizeShare(result.share) }
    },
    deleteShare: (shareId: string, token: string) => discard(`/v1/shares/${shareId}`, { method: 'DELETE', token }),
    issueShareRecovery: (shareId: string, token: string) =>
      json<RecoveryBundleResponse>(`/v1/shares/${shareId}/recovery`, { method: 'POST', token }),
    detachShare: async (shareId: string, token: string, recoveryGenerated: boolean) => {
      const result = await json<{ share: Share }>(`/v1/shares/${shareId}/detach`, {
        method: 'POST',
        token,
        json: { recovery_generated: recoveryGenerated },
      })
      return { share: normalizeShare(result.share) }
    },
    closeShare: async (shareId: string, token: string) => {
      const result = await json<{ share: Share }>(`/v1/shares/${shareId}/close`, { method: 'POST', token })
      return { share: normalizeShare(result.share) }
    },
    revokeShare: async (shareId: string, token: string) => {
      const result = await json<{ share: Share }>(`/v1/shares/${shareId}/revoke`, { method: 'POST', token })
      return { share: normalizeShare(result.share) }
    },
    extendShare: async (shareId: string, token: string, additionalSeconds: number) => {
      const result = await json<{ share: Share }>(`/v1/shares/${shareId}/extend`, {
        method: 'POST',
        token,
        json: { additional_seconds: additionalSeconds },
      })
      return { share: normalizeShare(result.share) }
    },

    listItems: (shareId: string, token: string) => json<{ items: Item[] }>(`/v1/shares/${shareId}/items`, { token }),
    deleteItem: (shareId: string, itemId: string, token: string) =>
      discard(`/v1/shares/${shareId}/items/${itemId}`, { method: 'DELETE', token }),
    addTextItem: async (shareId: string, token: string, input: { name: string; text: string }) => {
      const result = await json<{ item: Item; share: Share }>(`/v1/shares/${shareId}/items`, {
        method: 'POST',
        token,
        json: input,
      })
      return { ...result, share: normalizeShare(result.share) }
    },

    createUpload: async (shareId: string, token: string, input: { name: string; size: number; content_type: string }) => {
      const result = await json<{ upload: Upload; location: string }>(`/v1/shares/${shareId}/uploads`, {
        method: 'POST',
        token,
        json: input,
      })
      return { ...result, upload: normalizeUpload(result.upload) }
    },
    listUploads: async (shareId: string, token: string) => {
      const result = await json<{ uploads: Upload[] }>(`/v1/shares/${shareId}/uploads`, { token })
      return { uploads: result.uploads.map(normalizeUpload) }
    },
    getUpload: async (uploadId: string, token: string) => {
      const result = await json<{ upload: Upload }>(`/v1/uploads/${uploadId}`, { token })
      return { upload: normalizeUpload(result.upload) }
    },
    appendUploadChunk: async (
      uploadId: string,
      token: string,
      offset: number,
      chunk: Blob,
      signal?: AbortSignal,
    ): Promise<{ offset: number; length: number }> => {
      const response = await send(`/v1/uploads/${uploadId}`, {
        method: 'PATCH',
        token,
        body: chunk,
        headers: { 'Upload-Offset': String(offset), 'Content-Type': 'application/offset+octet-stream' },
        signal,
      })
      return {
        offset: Number(response.headers.get('Upload-Offset')),
        length: Number(response.headers.get('Upload-Length')),
      }
    },
    completeUpload: async (uploadId: string, token: string, sha256?: string) => {
      const result = await json<{ upload: Upload; item: Item; share: Share }>(
        `/v1/uploads/${uploadId}/complete`,
        { method: 'POST', token, json: sha256 ? { sha256 } : undefined },
      )
      return {
        ...result,
        upload: normalizeUpload(result.upload),
        share: normalizeShare(result.share),
      }
    },
    abortUpload: (uploadId: string, token: string) => discard(`/v1/uploads/${uploadId}`, { method: 'DELETE', token }),

    issueAccessCode: (token: string, requireApproval: boolean) =>
      json<CodeIssue>('/v1/access/codes', { method: 'POST', token, json: { require_approval: requireApproval } }),
    listAccessRequests: async (shareId: string, token: string) => {
      const result = await json<{ requests: AccessRequest[] }>(`/v1/shares/${shareId}/access-requests`, { token })
      return { requests: result.requests.map(normalizeAccessRequest) }
    },
    decideAccessRequest: async (requestId: string, token: string, decision: 'approve' | 'reject') => {
      const result = await json<{ request: AccessRequest }>(`/v1/access/requests/${requestId}/${decision}`, { method: 'POST', token })
      return { request: normalizeAccessRequest(result.request) }
    },
    resolveCode: async (code: string) => {
      const result = await json<{
        share_id: string
        share_status: ResolveResult['share']['status']
        expires_at?: string | null
        code_expires_at: string
        requires_pin: boolean
        requires_approval: boolean
      }>('/v1/access/resolve', { method: 'POST', json: { code } })
      return {
        share: {
          id: result.share_id,
          status: normalizeShareStatus(result.share_status),
          expires_at: result.expires_at ?? null,
        },
        code_expires_at: result.code_expires_at,
        requires_pin: result.requires_pin,
        requires_approval: result.requires_approval,
      }
    },
    requestAccess: async (code: string) => {
      const result = await json<{ request: AccessRequest & { status_token: string } }>('/v1/access/requests', {
        method: 'POST',
        json: { code },
      })
      return { request: normalizeAccessRequest(result.request) }
    },
    getAccessRequestStatus: async (requestId: string, statusToken: string) => {
      const result = await json<{ request: AccessRequest }>(`/v1/access/requests/${requestId}`, { token: statusToken })
      return { request: normalizeAccessRequest(result.request) }
    },
    claimAccess: (code: string, pin?: string) =>
      json<RecipientSession>('/v1/access/claim', { method: 'POST', json: pin ? { code, pin } : { code } }),

    listRecipientItems: (token: string) =>
      json<{ share_id: string; items: Item[] }>('/v1/access/items', { token }),
    claimDownload: (itemId: string, token: string) =>
      json<DownloadClaim>(`/v1/items/${itemId}/download-claims`, { method: 'POST', token }),
    openDownload: (downloadUrl: string, token: string, rangeStart?: number, signal?: AbortSignal) =>
      send(downloadUrl, {
        token,
        headers: rangeStart === undefined ? undefined : { Range: `bytes=${rangeStart}-` },
        signal,
      }),
    completeLease: (leaseId: string, token: string, bytesReceived: number) =>
      json<{ lease: DownloadLease }>(`/v1/downloads/${leaseId}/complete`, {
        method: 'POST',
        token,
        json: { bytes_received: bytesReceived },
      }),
    releaseLease: (leaseId: string, token: string) =>
      discard(`/v1/downloads/${leaseId}`, { method: 'DELETE', token }),
  }
}

export type ApiClient = ReturnType<typeof createApiClient>
