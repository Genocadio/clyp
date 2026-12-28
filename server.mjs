import { spawn } from 'node:child_process'
import crypto from 'node:crypto'
import fs from 'node:fs'
import http from 'node:http'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import express from 'express'
import { WebSocketServer } from 'ws'

const __dirname = path.dirname(fileURLToPath(import.meta.url))
const WEB_DIR = path.join(__dirname, 'frontend', 'out')
const PORT = Number(process.env.PORT) || 3000
const HOST = '0.0.0.0'

// ---------------------------------------------------------------------------
// Helpers: IDs, tokens, Damm check digit, recovery hash
// ---------------------------------------------------------------------------

const BASE32 = 'abcdefghijklmnopqrstuvwxyz234567'
const DAMM_TABLE = [
  [0, 3, 1, 7, 5, 9, 8, 6, 4, 2],
  [7, 0, 9, 2, 1, 5, 4, 8, 6, 3],
  [4, 2, 0, 6, 8, 7, 1, 3, 5, 9],
  [1, 7, 5, 0, 9, 8, 3, 4, 2, 6],
  [6, 1, 2, 3, 0, 4, 5, 9, 7, 8],
  [3, 6, 7, 4, 2, 0, 9, 5, 8, 1],
  [5, 8, 6, 9, 7, 2, 0, 1, 3, 4],
  [8, 9, 4, 5, 3, 6, 2, 0, 1, 7],
  [9, 4, 3, 8, 6, 1, 7, 2, 0, 5],
  [2, 5, 8, 1, 4, 3, 6, 7, 9, 0],
]

function newId(prefix) {
  const bytes = crypto.randomBytes(26)
  let out = ''
  for (let i = 0; i < 26; i++) out += BASE32[bytes[i] & 31]
  return `${prefix}_${out}`
}

function newToken() {
  return `clyp_${crypto.randomBytes(32).toString('base64url')}`
}

function sha256Hex(input) {
  return crypto.createHash('sha256').update(input).digest('hex')
}

function dammCheckDigit(digits) {
  let state = 0
  for (const ch of digits) {
    const d = ch.charCodeAt(0) - 48
    if (d < 0 || d > 9) return null
    state = DAMM_TABLE[state][d]
  }
  return String(state)
}

function dammValid(code) {
  if (!/^\d+$/.test(code)) return false
  let state = 0
  for (const ch of code) state = DAMM_TABLE[state][ch.charCodeAt(0) - 48]
  return state === 0
}

function generateNumericCode(isTaken) {
  for (let i = 0; i < 20; i++) {
    const raw = String(crypto.randomInt(0, 1_000_000)).padStart(6, '0')
    const code = raw + dammCheckDigit(raw)
    if (!isTaken(code)) return code
  }
  return null
}

function computeRecoveryHash(shareId, managementKey, managementExpiresAt) {
  return sha256Hex(['clyp-management-recovery-v1', shareId, managementKey, managementExpiresAt].join('\n'))
}

function bearerToken(req) {
  const auth = String(req.headers.authorization || '').trim()
  const parts = auth.split(/\s+/)
  if (parts.length !== 2 || parts[0].toLowerCase() !== 'bearer') return ''
  return parts[1].trim()
}

function sendError(res, status, code, message) {
  res.setHeader('Cache-Control', 'no-store')
  return res.status(status).json({ error: { code, message } })
}

function iso(ms) {
  return new Date(ms).toISOString()
}

function safeJsonParse(raw) {
  try {
    return JSON.parse(String(raw))
  } catch {
    return null
  }
}

// ---------------------------------------------------------------------------
// In-Memory Stores (Clyp Local Mode)
// ---------------------------------------------------------------------------

const MAX_SHARE_LIFETIME_SEC = 7 * 86_400
const DEFAULT_UPLOAD_WINDOW_MS = 2 * 60 * 60 * 1000
const ROOM_RESERVE_MS = 2 * 60 * 60 * 1000
const ROOM_ACTIVE_MS = 20 * 60 * 1000
const ROOM_TICKET_MS = 30 * 1000
const JOIN_REQUEST_MS = 5 * 60 * 1000
const LEASE_MS = 15 * 60 * 1000

/** @type {Map<string, any>} */
const shares = new Map()
/** @type {Map<string, string>} token -> shareId */
const managementTokens = new Map()
/** @type {Map<string, any>} uploadId -> upload */
const uploads = new Map()
/** @type {Map<string, any>} itemId -> item */
const items = new Map()
/** @type {Map<string, any>} code -> accessCodeRecord */
const accessCodes = new Map()
/** @type {Map<string, any>} requestId -> accessRequest */
const accessRequests = new Map()
/** @type {Map<string, any>} token -> { shareId, expiresAt, permissions } */
const recipientTokens = new Map()
/** @type {Map<string, any>} leaseId -> lease */
const downloadLeases = new Map()

/** @type {Map<string, any>} roomId -> roomState */
const rooms = new Map()
/** @type {Map<string, string>} code -> roomId */
const roomCodes = new Map()
/** @type {Map<string, any>} requestId -> { roomId, record } */
const roomJoinIndex = new Map()
/** @type {Map<string, any>} `${roomId}:${transferId}` -> relayEntry */
const roomRelays = new Map()

function serializeShare(s) {
  refreshShareStatus(s)
  return {
    id: s.id,
    status: s.status,
    created_at: s.createdAt,
    updated_at: s.updatedAt,
    lifetime_seconds: s.lifetimeSeconds,
    upload_deadline: s.uploadDeadline,
    activated_at: s.activatedAt,
    expires_at: s.expiresAt,
    pin_set: Boolean(s.pin),
  }
}

function refreshShareStatus(s) {
  const now = Date.now()
  if (s.status === 'active' && s.expiresAt && Date.parse(s.expiresAt) <= now) {
    s.status = 'expired'
  }
}

function serializeItem(it) {
  return {
    id: it.id,
    share_id: it.shareId,
    name: it.name,
    kind: it.kind,
    content_type: it.contentType,
    size: it.size,
    sha256: it.sha256 || undefined,
    created_at: it.createdAt,
  }
}

function serializeUpload(u) {
  return {
    id: u.id,
    share_id: u.shareId,
    name: u.name,
    content_type: u.contentType,
    size: u.size,
    offset: u.offset,
    status: u.status,
    deadline: u.deadline,
    created_at: u.createdAt,
    updated_at: u.updatedAt,
    completed_at: u.completedAt || undefined,
  }
}

function serializeLease(l) {
  return {
    id: l.id,
    share_id: l.shareId,
    item_id: l.itemId,
    status: l.status,
    created_at: l.createdAt,
    expires_at: l.expiresAt,
    completed_at: l.completedAt || undefined,
    released_at: l.releasedAt || undefined,
  }
}

function activateShareIfPending(share) {
  const now = Date.now()
  if (share.status === 'pending') {
    share.status = 'active'
    share.activatedAt = iso(now)
    share.expiresAt = iso(now + share.lifetimeSeconds * 1000)
    share.updatedAt = iso(now)
  }
}

function requireManagement(req, res, expectedShareId) {
  const token = bearerToken(req)
  if (!token) {
    sendError(res, 401, 'unauthenticated', 'a bearer capability token is required')
    return null
  }
  const shareId = managementTokens.get(token)
  if (!shareId || (expectedShareId && shareId !== expectedShareId)) {
    sendError(res, 403, 'forbidden', 'invalid management token')
    return null
  }
  const share = shares.get(shareId)
  if (!share) {
    sendError(res, 404, 'not_found', 'share not found')
    return null
  }
  refreshShareStatus(share)
  return { share, token }
}

function requireRecipient(req, res) {
  const token = bearerToken(req)
  if (!token) {
    sendError(res, 401, 'unauthenticated', 'a recipient capability token is required')
    return null
  }
  const grant = recipientTokens.get(token)
  if (!grant || Date.parse(grant.expiresAt) <= Date.now()) {
    sendError(res, 403, 'forbidden', 'recipient capability is invalid or expired')
    return null
  }
  const share = shares.get(grant.shareId)
  if (!share) {
    sendError(res, 404, 'not_found', 'share not found')
    return null
  }
  refreshShareStatus(share)
  if (share.status !== 'active') {
    sendError(res, 410, 'content_unavailable', 'this share is no longer available')
    return null
  }
  return { share, grant, token }
}

function isCodeInUse(code) {
  return accessCodes.has(code) || roomCodes.has(code)
}

// ---------------------------------------------------------------------------
// Room Helpers
// ---------------------------------------------------------------------------

function pruneRoom(room) {
  const now = Date.now()
  if (room.closed || Date.parse(room.expiresAt) <= now) {
    closeRoomState(room)
    return false
  }
  for (const rec of room.requests.values()) {
    if (rec.request.status === 'pending' && Date.parse(rec.request.expires_at) <= now) {
      rec.request.status = 'expired'
      notifyJoinWatchers(rec.request.id, { type: 'join_status', request: rec.request }, true)
    }
  }
  return true
}

function serializeRoom(room) {
  return {
    id: room.id,
    code: room.code || undefined,
    mode: room.mode || undefined,
    expires_at: room.expiresAt,
  }
}

function findRoomParticipant(room, token) {
  if (!token) return null
  for (const p of room.participants.values()) {
    if (p.token === token) return p
  }
  return null
}

function pendingRoomRequests(room) {
  const now = Date.now()
  const list = []
  for (const rec of room.requests.values()) {
    if (rec.request.status === 'pending' && Date.parse(rec.request.expires_at) > now) {
      list.push(rec.request)
    }
  }
  return list
}

function broadcastRoomPending(room) {
  const requests = pendingRoomRequests(room)
  for (const p of room.participants.values()) {
    if (p.approved && p.ws && p.ws.readyState === 1) {
      p.ws.send(JSON.stringify({ type: 'join_requests', requests }))
    }
  }
  for (const ws of room.pendingWatchers) {
    if (ws.readyState === 1) {
      ws.send(JSON.stringify({ type: 'join_requests', requests }))
    }
  }
}

function notifyJoinWatchers(requestId, payload, closeAfter = false) {
  const entry = roomJoinIndex.get(requestId)
  if (!entry) return
  for (const ws of entry.watchers) {
    if (ws.readyState === 1) {
      ws.send(JSON.stringify(payload))
      if (closeAfter) {
        try {
          ws.close(1000, 'done')
        } catch {
          // ignore
        }
      }
    }
  }
  if (closeAfter) entry.watchers.clear()
}

function closeRoomState(room) {
  if (room.closed) return
  room.closed = true
  if (room.code && roomCodes.get(room.code) === room.id) {
    roomCodes.delete(room.code)
  }
  rooms.delete(room.id)
  for (const p of room.participants.values()) {
    if (p.ws && p.ws.readyState === 1) {
      try {
        p.ws.send(JSON.stringify({ type: 'peer_status', status: 'room_closed', participant_id: p.id }))
        p.ws.close(1000, 'room_closed')
      } catch {
        // ignore
      }
    }
  }
  for (const ws of room.pendingWatchers) {
    if (ws.readyState === 1) {
      try {
        ws.send(JSON.stringify({ type: 'join_requests', requests: [], error: 'room_unavailable' }))
        ws.close(1000, 'room_unavailable')
      } catch {
        // ignore
      }
    }
  }
  room.pendingWatchers.clear()
  for (const rec of room.requests.values()) {
    notifyJoinWatchers(rec.request.id, { type: 'join_status', error: 'room_unavailable' }, true)
    roomJoinIndex.delete(rec.request.id)
  }
}

// ---------------------------------------------------------------------------
// Express App
// ---------------------------------------------------------------------------

const app = express()
app.disable('x-powered-by')

app.use((req, res, next) => {
  res.setHeader('X-Content-Type-Options', 'nosniff')
  res.setHeader('Referrer-Policy', 'no-referrer')
  if (req.path.startsWith('/v1/rooms')) {
    res.setHeader('X-Clyp-Relay-Chunked', '1')
  }
  next()
})

const jsonParser = express.json({ limit: '2mb' })

// Health
app.get('/healthz', (_req, res) => {
  res.json({ status: 'ok' })
})

app.get('/readyz', (_req, res) => {
  res.json({ status: 'ready' })
})

// ---------------------------------------------------------------------------
// Shares & Lifecycle
// ---------------------------------------------------------------------------

app.post('/v1/shares', jsonParser, (req, res) => {
  const now = Date.now()
  const lifetimeSeconds = Number(req.body?.lifetime_seconds) || 3600
  if (!Number.isFinite(lifetimeSeconds) || lifetimeSeconds <= 0 || lifetimeSeconds > MAX_SHARE_LIFETIME_SEC) {
    return sendError(res, 400, 'invalid_lifetime', 'requested lifetime is not allowed')
  }
  const id = newId('shr')
  const managementToken = newToken()
  const managementExpiresAt = iso(now + Math.max(lifetimeSeconds, 86_400) * 1000)
  const recoveryHash = computeRecoveryHash(id, managementToken, managementExpiresAt)

  const share = {
    id,
    status: 'pending',
    createdAt: iso(now),
    updatedAt: iso(now),
    lifetimeSeconds,
    uploadDeadline: iso(now + DEFAULT_UPLOAD_WINDOW_MS),
    activatedAt: null,
    expiresAt: null,
    pin: '',
    requireApproval: Boolean(req.body?.require_approval),
    managementToken,
    managementExpiresAt,
    recoveryHash,
    itemIds: [],
    uploadIds: [],
  }
  shares.set(id, share)
  managementTokens.set(managementToken, id)

  res.setHeader('Cache-Control', 'no-store')
  return res.status(201).json({
    share: serializeShare(share),
    management_token: managementToken,
    management_token_expires_at: managementExpiresAt,
    recovery_hash: recoveryHash,
  })
})

app.get('/v1/shares/:id', (req, res) => {
  const ctx = requireManagement(req, res, req.params.id)
  if (!ctx) return
  res.setHeader('Cache-Control', 'no-store')
  return res.json({ share: serializeShare(ctx.share) })
})

app.patch('/v1/shares/:id', jsonParser, (req, res) => {
  const ctx = requireManagement(req, res, req.params.id)
  if (!ctx) return
  const { share } = ctx
  const { lifetime_seconds, pin } = req.body ?? {}

  if (lifetime_seconds === undefined && pin === undefined) {
    return sendError(res, 400, 'invalid_request', 'lifetime_seconds or pin is required')
  }
  if (lifetime_seconds !== undefined) {
    const secs = Number(lifetime_seconds)
    if (!Number.isFinite(secs) || secs <= 0 || secs > MAX_SHARE_LIFETIME_SEC) {
      return sendError(res, 400, 'invalid_lifetime', 'lifetime_seconds is out of range')
    }
    share.lifetimeSeconds = secs
    if (share.status === 'active') {
      share.expiresAt = iso(Date.now() + secs * 1000)
    }
  }
  if (pin !== undefined) {
    if (pin === null || pin === '') {
      share.pin = ''
    } else if (typeof pin === 'string' && pin.length >= 4 && pin.length <= 128) {
      share.pin = pin
    } else {
      return sendError(res, 400, 'invalid_pin', 'a PIN must be between 4 and 128 characters')
    }
  }
  share.updatedAt = iso(Date.now())
  res.setHeader('Cache-Control', 'no-store')
  return res.json({ share: serializeShare(share) })
})

app.delete('/v1/shares/:id', (req, res) => {
  const ctx = requireManagement(req, res, req.params.id)
  if (!ctx) return
  const { share } = ctx
  for (const itemId of share.itemIds) items.delete(itemId)
  for (const uploadId of share.uploadIds) uploads.delete(uploadId)
  for (const [code, rec] of accessCodes.entries()) {
    if (rec.shareId === share.id) accessCodes.delete(code)
  }
  managementTokens.delete(share.managementToken)
  shares.delete(share.id)
  res.setHeader('Cache-Control', 'no-store')
  return res.status(204).end()
})

app.post('/v1/shares/:id/recovery', (req, res) => {
  const ctx = requireManagement(req, res, req.params.id)
  if (!ctx) return
  const { share } = ctx
  res.setHeader('Cache-Control', 'no-store')
  return res.json({
    share_id: share.id,
    management_token_expires_at: share.managementExpiresAt,
    recovery_hash: share.recoveryHash,
  })
})

app.post('/v1/shares/:id/detach', jsonParser, (req, res) => {
  const ctx = requireManagement(req, res, req.params.id)
  if (!ctx) return
  const { share } = ctx
  if (!req.body?.recovery_generated && share.status === 'active') {
    const cap = Date.now() + 20 * 60 * 1000
    if (!share.expiresAt || Date.parse(share.expiresAt) > cap) {
      share.expiresAt = iso(cap)
    }
  }
  share.updatedAt = iso(Date.now())
  res.setHeader('Cache-Control', 'no-store')
  return res.json({ share: serializeShare(share) })
})

app.post('/v1/shares/:id/close', (req, res) => {
  const ctx = requireManagement(req, res, req.params.id)
  if (!ctx) return
  ctx.share.status = 'closed'
  ctx.share.updatedAt = iso(Date.now())
  res.setHeader('Cache-Control', 'no-store')
  return res.json({ share: serializeShare(ctx.share) })
})

app.post('/v1/shares/:id/revoke', (req, res) => {
  const ctx = requireManagement(req, res, req.params.id)
  if (!ctx) return
  ctx.share.status = 'revoked'
  ctx.share.updatedAt = iso(Date.now())
  res.setHeader('Cache-Control', 'no-store')
  return res.json({ share: serializeShare(ctx.share) })
})

app.post('/v1/shares/:id/extend', jsonParser, (req, res) => {
  const ctx = requireManagement(req, res, req.params.id)
  if (!ctx) return
  const add = Number(req.body?.additional_seconds)
  if (!Number.isFinite(add) || add <= 0) {
    return sendError(res, 400, 'invalid_extension', 'additional_seconds must be positive')
  }
  const base = ctx.share.expiresAt ? Math.max(Date.parse(ctx.share.expiresAt), Date.now()) : Date.now()
  ctx.share.expiresAt = iso(Math.min(base + add * 1000, Date.now() + MAX_SHARE_LIFETIME_SEC * 1000))
  ctx.share.updatedAt = iso(Date.now())
  res.setHeader('Cache-Control', 'no-store')
  return res.json({ share: serializeShare(ctx.share) })
})

// ---------------------------------------------------------------------------
// Items & Text Notes
// ---------------------------------------------------------------------------

app.get('/v1/shares/:id/items', (req, res) => {
  const ctx = requireManagement(req, res, req.params.id)
  if (!ctx) return
  const list = ctx.share.itemIds.map((id) => items.get(id)).filter(Boolean).map(serializeItem)
  res.setHeader('Cache-Control', 'no-store')
  return res.json({ items: list })
})

app.post('/v1/shares/:id/items', jsonParser, (req, res) => {
  const ctx = requireManagement(req, res, req.params.id)
  if (!ctx) return
  const { share } = ctx
  if (share.status !== 'pending' && share.status !== 'active') {
    return sendError(res, 410, 'share_closed', 'the share is no longer accepting items')
  }
  const text = typeof req.body?.text === 'string' ? req.body.text : ''
  if (!text.trim()) {
    return sendError(res, 400, 'invalid_text', 'text is required')
  }
  const name = typeof req.body?.name === 'string' && req.body.name.trim() ? req.body.name.trim() : 'Note.txt'
  const buf = Buffer.from(text, 'utf8')
  const now = iso(Date.now())
  const item = {
    id: newId('itm'),
    shareId: share.id,
    name,
    kind: 'text',
    contentType: 'text/plain; charset=utf-8',
    size: buf.length,
    sha256: sha256Hex(buf),
    createdAt: now,
    data: buf,
  }
  items.set(item.id, item)
  share.itemIds.push(item.id)
  activateShareIfPending(share)
  res.setHeader('Cache-Control', 'no-store')
  return res.status(201).json({ item: serializeItem(item), share: serializeShare(share) })
})

app.delete('/v1/shares/:id/items/:itemId', (req, res) => {
  const ctx = requireManagement(req, res, req.params.id)
  if (!ctx) return
  const item = items.get(req.params.itemId)
  if (!item || item.shareId !== ctx.share.id) {
    return sendError(res, 404, 'item_not_found', 'item not found')
  }
  items.delete(item.id)
  ctx.share.itemIds = ctx.share.itemIds.filter((id) => id !== item.id)
  res.setHeader('Cache-Control', 'no-store')
  return res.status(204).end()
})

// ---------------------------------------------------------------------------
// Resumable Uploads
// ---------------------------------------------------------------------------

app.post('/v1/shares/:id/uploads', jsonParser, (req, res) => {
  const ctx = requireManagement(req, res, req.params.id)
  if (!ctx) return
  const { share } = ctx
  if (share.status !== 'pending' && share.status !== 'active') {
    return sendError(res, 410, 'share_closed', 'the share is no longer accepting uploads')
  }
  const size = Number(req.body?.size)
  const name = typeof req.body?.name === 'string' ? req.body.name.trim() : ''
  const contentType = typeof req.body?.content_type === 'string' && req.body.content_type
    ? req.body.content_type
    : 'application/octet-stream'
  if (!name || !Number.isFinite(size) || size < 0) {
    return sendError(res, 400, 'invalid_request', 'upload metadata is invalid')
  }
  const now = iso(Date.now())
  const upload = {
    id: newId('upl'),
    shareId: share.id,
    name,
    contentType,
    size,
    offset: 0,
    status: 'in_progress',
    deadline: share.uploadDeadline,
    createdAt: now,
    updatedAt: now,
    completedAt: null,
    chunks: [],
  }
  uploads.set(upload.id, upload)
  share.uploadIds.push(upload.id)
  const location = `/v1/uploads/${upload.id}`
  res.setHeader('Location', location)
  res.setHeader('Cache-Control', 'no-store')
  return res.status(201).json({ upload: serializeUpload(upload), location })
})

app.get('/v1/shares/:id/uploads', (req, res) => {
  const ctx = requireManagement(req, res, req.params.id)
  if (!ctx) return
  const list = ctx.share.uploadIds.map((id) => uploads.get(id)).filter(Boolean).map(serializeUpload)
  res.setHeader('Cache-Control', 'no-store')
  return res.json({ uploads: list })
})

function requireUploadOwner(req, res) {
  const upload = uploads.get(req.params.id)
  if (!upload) {
    sendError(res, 404, 'not_found', 'upload not found')
    return null
  }
  const ctx = requireManagement(req, res, upload.shareId)
  if (!ctx) return null
  return { upload, share: ctx.share }
}

app.get('/v1/uploads/:id', (req, res) => {
  const ctx = requireUploadOwner(req, res)
  if (!ctx) return
  res.setHeader('Cache-Control', 'no-store')
  return res.json({ upload: serializeUpload(ctx.upload) })
})

app.patch('/v1/uploads/:id', (req, res) => {
  const ctx = requireUploadOwner(req, res)
  if (!ctx) return
  const { upload } = ctx
  res.setHeader('Cache-Control', 'no-store')
  if (upload.status !== 'in_progress') {
    return sendError(res, 409, 'invalid_state', 'upload is not in progress')
  }
  const rawOffset = String(req.headers['upload-offset'] ?? '').trim()
  const offset = Number.parseInt(rawOffset, 10)
  if (!Number.isFinite(offset) || offset < 0) {
    return sendError(res, 400, 'invalid_offset', 'Upload-Offset must be a non-negative integer')
  }
  if (offset !== upload.offset) {
    res.setHeader('Upload-Offset', String(upload.offset))
    return sendError(res, 409, 'offset_mismatch', 'chunk offset does not match the upload')
  }

  const buffers = []
  let received = 0
  req.on('data', (chunk) => {
    buffers.push(chunk)
    received += chunk.length
  })
  req.on('end', () => {
    if (offset + received > upload.size) {
      res.setHeader('Upload-Offset', String(upload.offset))
      return sendError(res, 413, 'chunk_too_large', 'chunk exceeds the declared upload size')
    }
    if (received > 0) {
      upload.chunks.push(Buffer.concat(buffers, received))
      upload.offset += received
    }
    upload.updatedAt = iso(Date.now())
    res.setHeader('Upload-Offset', String(upload.offset))
    res.setHeader('Upload-Length', String(upload.size))
    return res.status(204).end()
  })
  req.on('error', () => {
    if (!res.headersSent) sendError(res, 400, 'incomplete_chunk', 'upload chunk failed')
  })
})

app.post('/v1/uploads/:id/complete', jsonParser, (req, res) => {
  const ctx = requireUploadOwner(req, res)
  if (!ctx) return
  const { upload, share } = ctx
  if (upload.status === 'completed') {
    return sendError(res, 409, 'upload_completed', 'upload is already completed')
  }
  if (upload.offset !== upload.size) {
    return sendError(res, 409, 'upload_incomplete', 'upload is not complete')
  }
  const data = Buffer.concat(upload.chunks, upload.size)
  upload.chunks = []
  const now = iso(Date.now())
  upload.status = 'completed'
  upload.completedAt = now
  upload.updatedAt = now

  const item = {
    id: newId('itm'),
    shareId: share.id,
    name: upload.name,
    kind: 'file',
    contentType: upload.contentType,
    size: upload.size,
    sha256: typeof req.body?.sha256 === 'string' && req.body.sha256 ? req.body.sha256 : sha256Hex(data),
    createdAt: now,
    data,
  }
  items.set(item.id, item)
  share.itemIds.push(item.id)
  activateShareIfPending(share)

  res.setHeader('Cache-Control', 'no-store')
  return res.json({
    upload: serializeUpload(upload),
    item: serializeItem(item),
    share: serializeShare(share),
  })
})

app.delete('/v1/uploads/:id', (req, res) => {
  const ctx = requireUploadOwner(req, res)
  if (!ctx) return
  ctx.upload.status = 'aborted'
  ctx.upload.chunks = []
  ctx.upload.updatedAt = iso(Date.now())
  res.setHeader('Cache-Control', 'no-store')
  return res.status(204).end()
})

// ---------------------------------------------------------------------------
// Access Codes, Requests, Claims & Downloads
// ---------------------------------------------------------------------------

app.post('/v1/access/codes', jsonParser, (req, res) => {
  const ctx = requireManagement(req, res)
  if (!ctx) return
  const { share } = ctx
  if (typeof req.body?.require_approval === 'boolean') {
    share.requireApproval = req.body.require_approval
  }
  const code = generateNumericCode(isCodeInUse)
  if (!code) return sendError(res, 503, 'code_unavailable', 'could not generate access code')
  const expiresAt = share.expiresAt || iso(Date.now() + share.lifetimeSeconds * 1000)
  accessCodes.set(code, {
    code,
    shareId: share.id,
    expiresAt,
    requiresApproval: share.requireApproval,
  })
  res.setHeader('Cache-Control', 'no-store')
  return res.status(201).json({
    share_id: share.id,
    code,
    expires_at: expiresAt,
    requires_approval: share.requireApproval,
  })
})

function lookupAccessCode(rawCode) {
  const code = String(rawCode || '').trim()
  if (!code) return null
  const record = accessCodes.get(code)
  if (!record) return null
  if (Date.parse(record.expiresAt) <= Date.now()) {
    accessCodes.delete(code)
    return null
  }
  const share = shares.get(record.shareId)
  if (!share) return null
  refreshShareStatus(share)
  return { record, share }
}

app.post('/v1/access/resolve', jsonParser, (req, res) => {
  const found = lookupAccessCode(req.body?.code)
  if (!found) return sendError(res, 404, 'code_unavailable', 'the code is invalid, expired, or revoked')
  const { record, share } = found
  res.setHeader('Cache-Control', 'no-store')
  return res.json({
    share_id: share.id,
    share_status: share.status,
    expires_at: share.expiresAt,
    code_expires_at: record.expiresAt,
    requires_pin: Boolean(share.pin),
    requires_approval: Boolean(share.requireApproval),
  })
})

app.post('/v1/access/requests', jsonParser, (req, res) => {
  const found = lookupAccessCode(req.body?.code)
  if (!found) return sendError(res, 404, 'code_unavailable', 'the code is invalid, expired, or revoked')
  const { share } = found
  if (!share.requireApproval) {
    return sendError(res, 409, 'approval_not_required', 'this share does not require approval')
  }
  const now = Date.now()
  const request = {
    id: newId('req'),
    share_id: share.id,
    code: found.record.code,
    status: 'pending',
    created_at: iso(now),
    expires_at: iso(now + JOIN_REQUEST_MS),
    status_token: newToken(),
  }
  accessRequests.set(request.id, request)
  res.setHeader('Cache-Control', 'no-store')
  return res.status(201).json({ request })
})

app.get('/v1/access/requests/:requestId', (req, res) => {
  const request = accessRequests.get(req.params.requestId)
  const token = bearerToken(req)
  if (!request || !token || request.status_token !== token) {
    return sendError(res, 404, 'request_not_found', 'approval request not found')
  }
  res.setHeader('Cache-Control', 'no-store')
  const { status_token: _hidden, ...pub } = request
  return res.json({ request: pub })
})

app.get('/v1/shares/:id/access-requests', (req, res) => {
  const ctx = requireManagement(req, res, req.params.id)
  if (!ctx) return
  const list = []
  for (const r of accessRequests.values()) {
    if (r.share_id === ctx.share.id) {
      const { status_token: _hidden, ...pub } = r
      list.push(pub)
    }
  }
  res.setHeader('Cache-Control', 'no-store')
  return res.json({ requests: list })
})

app.post('/v1/access/requests/:requestId/:decision', (req, res) => {
  const ctx = requireManagement(req, res)
  if (!ctx) return
  const decision = req.params.decision
  if (decision !== 'approve' && decision !== 'reject') {
    return sendError(res, 400, 'invalid_request', 'invalid decision')
  }
  const request = accessRequests.get(req.params.requestId)
  if (!request || request.share_id !== ctx.share.id) {
    return sendError(res, 404, 'request_not_found', 'approval request not found')
  }
  if (request.status !== 'pending') {
    return sendError(res, 409, 'invalid_state', 'the approval request is not in a decidable state')
  }
  request.status = decision === 'approve' ? 'approved' : 'rejected'
  request.decided_at = iso(Date.now())
  res.setHeader('Cache-Control', 'no-store')
  const { status_token: _hidden, ...pub } = request
  return res.json({ request: pub })
})

app.post('/v1/access/claim', jsonParser, (req, res) => {
  const found = lookupAccessCode(req.body?.code)
  if (!found) return sendError(res, 404, 'code_unavailable', 'the code is invalid, expired, or revoked')
  const { share } = found
  if (share.status !== 'active') {
    return sendError(res, 410, 'content_unavailable', 'this share is no longer available')
  }
  if (share.pin) {
    const pin = typeof req.body?.pin === 'string' ? req.body.pin : ''
    if (!pin) return sendError(res, 401, 'pin_required', 'this share requires a PIN')
    if (pin !== share.pin) return sendError(res, 403, 'invalid_pin', 'the PIN is not correct')
  }
  if (share.requireApproval) {
    let approved = null
    for (const r of accessRequests.values()) {
      if (r.share_id === share.id && r.status === 'approved') {
        approved = r
        break
      }
    }
    if (!approved) return sendError(res, 403, 'approval_required', 'request sender approval before claiming')
    approved.status = 'consumed'
  }
  const capabilityToken = newToken()
  const expiresAt = share.expiresAt || iso(Date.now() + 3600 * 1000)
  const permissions = ['download']
  recipientTokens.set(capabilityToken, { shareId: share.id, expiresAt, permissions })
  res.setHeader('Cache-Control', 'no-store')
  return res.json({
    share_id: share.id,
    capability_token: capabilityToken,
    expires_at: expiresAt,
    permissions,
  })
})

app.get('/v1/access/items', (req, res) => {
  const ctx = requireRecipient(req, res)
  if (!ctx) return
  const list = ctx.share.itemIds.map((id) => items.get(id)).filter(Boolean).map(serializeItem)
  res.setHeader('Cache-Control', 'no-store')
  return res.json({ share_id: ctx.share.id, items: list })
})

app.post('/v1/items/:itemId/download-claims', (req, res) => {
  const ctx = requireRecipient(req, res)
  if (!ctx) return
  const item = items.get(req.params.itemId)
  if (!item || item.shareId !== ctx.share.id) {
    return sendError(res, 404, 'not_found', 'item not found')
  }
  const now = Date.now()
  const lease = {
    id: newId('lse'),
    shareId: ctx.share.id,
    itemId: item.id,
    status: 'active',
    createdAt: iso(now),
    expiresAt: iso(now + LEASE_MS),
    completedAt: null,
    releasedAt: null,
  }
  downloadLeases.set(lease.id, lease)
  res.setHeader('Cache-Control', 'no-store')
  return res.status(201).json({
    lease: serializeLease(lease),
    item: serializeItem(item),
    download_url: `/v1/downloads/${lease.id}`,
  })
})

app.get('/v1/downloads/:leaseId', (req, res) => {
  const ctx = requireRecipient(req, res)
  if (!ctx) return
  const lease = downloadLeases.get(req.params.leaseId)
  if (!lease || lease.shareId !== ctx.share.id) {
    return sendError(res, 404, 'not_found', 'download not found')
  }
  const item = items.get(lease.itemId)
  if (!item) return sendError(res, 410, 'content_unavailable', 'this content is no longer available')

  const data = item.data
  const total = data.length
  const etag = `"${item.id}-${total}"`
  res.setHeader('ETag', etag)
  res.setHeader('Content-Type', item.contentType || 'application/octet-stream')
  res.setHeader('Cache-Control', 'no-store')
  res.setHeader('Accept-Ranges', 'bytes')
  res.setHeader('Content-Disposition', `attachment; filename="${item.name.replace(/["\\\r\n]/g, '_')}"`)

  const rangeHeader = typeof req.headers.range === 'string' ? req.headers.range.trim() : ''
  if (rangeHeader.startsWith('bytes=')) {
    const [rawStart, rawEnd] = rangeHeader.slice(6).split('-')
    const start = rawStart === '' ? Math.max(0, total - Number(rawEnd)) : Number(rawStart)
    const end = rawEnd === '' || rawEnd === undefined ? total - 1 : Math.min(total - 1, Number(rawEnd))
    if (!Number.isFinite(start) || !Number.isFinite(end) || start < 0 || start >= total || end < start) {
      res.setHeader('Content-Range', `bytes */${total}`)
      return sendError(res, 416, 'invalid_range', 'the requested range is not satisfiable')
    }
    const slice = data.subarray(start, end + 1)
    res.setHeader('Content-Range', `bytes ${start}-${end}/${total}`)
    res.setHeader('Content-Length', String(slice.length))
    return res.status(206).send(slice)
  }

  res.setHeader('Content-Length', String(total))
  return res.status(200).send(data)
})

app.post('/v1/downloads/:leaseId/complete', (req, res) => {
  const ctx = requireRecipient(req, res)
  if (!ctx) return
  const lease = downloadLeases.get(req.params.leaseId)
  if (!lease || lease.shareId !== ctx.share.id) {
    return sendError(res, 404, 'not_found', 'download not found')
  }
  lease.status = 'completed'
  lease.completedAt = iso(Date.now())
  res.setHeader('Cache-Control', 'no-store')
  return res.json({ lease: serializeLease(lease), share: serializeShare(ctx.share) })
})

app.delete('/v1/downloads/:leaseId', (req, res) => {
  const ctx = requireRecipient(req, res)
  if (!ctx) return
  const lease = downloadLeases.get(req.params.leaseId)
  if (!lease || lease.shareId !== ctx.share.id) {
    return sendError(res, 404, 'not_found', 'download not found')
  }
  lease.status = 'released'
  lease.releasedAt = iso(Date.now())
  res.setHeader('Cache-Control', 'no-store')
  return res.json({ lease: serializeLease(lease) })
})

// ---------------------------------------------------------------------------
// Live Rooms & HTTP Relay
// ---------------------------------------------------------------------------

app.post('/v1/rooms', (_req, res) => {
  const code = generateNumericCode(isCodeInUse)
  if (!code) return sendError(res, 429, 'room_capacity', 'room capacity has been reached')
  const now = Date.now()
  const roomId = newId('rom')
  const participantId = newId('par')
  const participantToken = newToken()
  const host = {
    id: participantId,
    token: participantToken,
    approved: true,
    connected: false,
    ws: null,
  }
  const room = {
    id: roomId,
    code,
    mode: '',
    autoApproveFirst: false,
    pin: '',
    hostId: participantId,
    active: false,
    closed: false,
    expiresAt: iso(now + ROOM_RESERVE_MS),
    participants: new Map([[participantId, host]]),
    tickets: new Map(),
    requests: new Map(),
    pendingWatchers: new Set(),
    upgradeRequesterId: '',
  }
  rooms.set(roomId, room)
  roomCodes.set(code, roomId)
  res.setHeader('Cache-Control', 'no-store')
  return res.status(201).json({
    room: serializeRoom(room),
    participant_id: participantId,
    participant_token: participantToken,
  })
})

function requireRoomParticipant(req, res, { requireActive = false, requireApproved = true } = {}) {
  const room = rooms.get(req.params.roomId)
  if (!room || !pruneRoom(room)) {
    sendError(res, 404, 'room_unavailable', 'room is unavailable')
    return null
  }
  if (requireActive && !room.active) {
    sendError(res, 410, 'room_expired', 'room is no longer active')
    return null
  }
  const member = findRoomParticipant(room, bearerToken(req))
  if (!member || (requireApproved && !member.approved)) {
    sendError(res, 403, 'forbidden', 'room is not available to this participant')
    return null
  }
  return { room, member }
}

app.post('/v1/rooms/:roomId/activate', jsonParser, (req, res) => {
  const ctx = requireRoomParticipant(req, res)
  if (!ctx) return
  const { room, member } = ctx
  if (member.id !== room.hostId) {
    return sendError(res, 403, 'forbidden', 'only the room host can activate the room')
  }
  const rawMode = typeof req.body?.mode === 'string' && req.body.mode ? req.body.mode : 'session'
  const autoApproveFirst = rawMode === 'direct_session'
  const mode = autoApproveFirst ? 'session' : rawMode
  if (mode !== 'session' && mode !== 'quick_send') {
    return sendError(res, 400, 'invalid_request', 'mode must be session, quick_send, or direct_session')
  }
  if (!room.active) {
    room.active = true
    room.mode = mode
    room.autoApproveFirst = autoApproveFirst
    room.expiresAt = iso(Date.now() + ROOM_ACTIVE_MS)
    if (mode === 'quick_send' || autoApproveFirst) {
      let approvedGuests = 0
      for (const p of room.participants.values()) {
        if (p.id !== room.hostId && p.approved) approvedGuests++
      }
      const now = Date.now()
      for (const rec of room.requests.values()) {
        if (approvedGuests > 0) break
        if (rec.request.status !== 'pending' || Date.parse(rec.request.expires_at) <= now) continue
        const guest = room.participants.get(rec.participantId)
        if (!guest) continue
        rec.request.status = 'approved'
        rec.request.mode = mode
        guest.approved = true
        room.autoApproveFirst = false
        approvedGuests++
        notifyJoinWatchers(rec.request.id, { type: 'join_status', request: rec.request }, true)
      }
      broadcastRoomPending(room)
    }
  }
  res.setHeader('Cache-Control', 'no-store')
  return res.json({ room: serializeRoom(room) })
})

app.post('/v1/rooms/:roomId/upgrade', jsonParser, (req, res) => {
  const ctx = requireRoomParticipant(req, res, { requireActive: true })
  if (!ctx) return
  const { room, member } = ctx
  const action = typeof req.body?.action === 'string' && req.body.action ? req.body.action : 'request'
  let upgraded = room.mode === 'session'
  if (action === 'request') {
    if (room.mode !== 'session') {
      const otherConnected = Array.from(room.participants.values()).filter(
        (other) => other.id !== member.id && other.connected,
      )
      if (otherConnected.length === 0 || (room.upgradeRequesterId && room.upgradeRequesterId !== member.id)) {
        room.mode = 'session'
        room.upgradeRequesterId = ''
        upgraded = true
        for (const p of room.participants.values()) {
          if (p.ws && p.ws.readyState === 1) {
            p.ws.send(JSON.stringify({ type: 'peer_status', status: 'session_upgraded', participant_id: member.id }))
          }
        }
      } else {
        room.upgradeRequesterId = member.id
        for (const other of otherConnected) {
          if (other.ws && other.ws.readyState === 1) {
            other.ws.send(JSON.stringify({ type: 'peer_status', status: 'session_upgrade_requested', participant_id: member.id }))
          }
        }
      }
    }
  } else if (action === 'approve') {
    room.mode = 'session'
    room.upgradeRequesterId = ''
    upgraded = true
    for (const p of room.participants.values()) {
      if (p.ws && p.ws.readyState === 1) {
        p.ws.send(JSON.stringify({ type: 'peer_status', status: 'session_upgraded', participant_id: member.id }))
      }
    }
  } else if (action === 'reject') {
    room.upgradeRequesterId = ''
    for (const other of room.participants.values()) {
      if (other.id !== member.id && other.ws && other.ws.readyState === 1) {
        other.ws.send(JSON.stringify({ type: 'peer_status', status: 'session_upgrade_declined', participant_id: member.id }))
      }
    }
  } else {
    return sendError(res, 400, 'invalid_request', 'upgrade action must be request, approve, or reject')
  }
  res.setHeader('Cache-Control', 'no-store')
  return res.json({ room: serializeRoom(room), upgraded })
})

app.patch('/v1/rooms/:roomId/pin', jsonParser, (req, res) => {
  const ctx = requireRoomParticipant(req, res)
  if (!ctx) return
  const pin = req.body?.pin
  if (typeof pin !== 'string') {
    return sendError(res, 400, 'invalid_request', 'PIN must be provided as 4 to 8 digits, or empty to disable')
  }
  if (pin !== '' && !/^\d{4,8}$/.test(pin)) {
    return sendError(res, 400, 'invalid_pin', 'PIN must contain 4 to 8 digits')
  }
  ctx.room.pin = pin
  res.setHeader('Cache-Control', 'no-store')
  return res.status(204).end()
})

app.delete('/v1/rooms/:roomId/reservation', (req, res) => {
  const ctx = requireRoomParticipant(req, res)
  if (!ctx) return
  closeRoomState(ctx.room)
  return res.status(204).end()
})

app.post('/v1/rooms/:roomId/close', (req, res) => {
  const ctx = requireRoomParticipant(req, res)
  if (!ctx) return
  closeRoomState(ctx.room)
  return res.status(204).end()
})

app.post('/v1/rooms/:roomId/leave', (req, res) => {
  const ctx = requireRoomParticipant(req, res, { requireApproved: false })
  if (!ctx) return
  const { room, member } = ctx
  for (const [token, ticket] of room.tickets.entries()) {
    if (ticket.participantId === member.id) room.tickets.delete(token)
  }
  for (const rec of room.requests.values()) {
    if (rec.participantId === member.id && rec.request.status === 'pending') {
      rec.request.status = 'rejected'
      notifyJoinWatchers(rec.request.id, { type: 'join_status', request: rec.request }, true)
    }
  }
  member.connected = false
  const leavingWs = member.ws
  member.ws = null
  room.participants.delete(member.id)
  if (leavingWs && leavingWs.readyState === 1) {
    try {
      leavingWs.close(1000, 'left')
    } catch {
      // ignore
    }
  }

  const connectedRemaining = Array.from(room.participants.values()).filter((other) => other.connected)
  if (connectedRemaining.length <= 1) {
    for (const other of connectedRemaining) {
      if (other.ws && other.ws.readyState === 1) {
        try {
          other.ws.send(JSON.stringify({ type: 'peer_status', status: 'left', participant_id: member.id }))
        } catch {
          // ignore
        }
      }
    }
    closeRoomState(room)
    return res.status(204).end()
  }

  if (member.id === room.hostId) {
    connectedRemaining.sort((a, b) => a.id.localeCompare(b.id))
    room.hostId = connectedRemaining[0].id
  }
  for (const other of connectedRemaining) {
    if (other.ws && other.ws.readyState === 1) {
      other.ws.send(JSON.stringify({ type: 'peer_status', status: 'left', participant_id: member.id }))
    }
  }
  return res.status(204).end()
})

app.post('/v1/rooms/:roomId/bind-link', jsonParser, (req, res) => {
  const mgmt = requireManagement(req, res)
  if (!mgmt) return
  const room = rooms.get(req.params.roomId)
  if (!room || !pruneRoom(room)) {
    return sendError(res, 404, 'room_unavailable', 'room is unavailable')
  }
  const participantToken = typeof req.body?.participant_token === 'string' ? req.body.participant_token : ''
  const member = findRoomParticipant(room, participantToken)
  if (!member || !member.approved) {
    return sendError(res, 403, 'forbidden', 'room participant token is invalid')
  }
  const code = room.code
  closeRoomState(room)
  const expiresAt = mgmt.share.expiresAt || iso(Date.now() + mgmt.share.lifetimeSeconds * 1000)
  accessCodes.set(code, {
    code,
    shareId: mgmt.share.id,
    expiresAt,
    requiresApproval: mgmt.share.requireApproval,
  })
  res.setHeader('Cache-Control', 'no-store')
  return res.status(201).json({
    share_id: mgmt.share.id,
    code,
    expires_at: expiresAt,
  })
})

app.post('/v1/rooms/join-requests', jsonParser, (req, res) => {
  const code = String(req.body?.code || '').trim()
  if (code.length !== 7 || !dammValid(code)) {
    return sendError(res, 400, 'invalid_room_code', 'room code is invalid')
  }
  const roomId = roomCodes.get(code)
  const room = roomId ? rooms.get(roomId) : null
  if (!room || !pruneRoom(room)) {
    return sendError(res, 404, 'room_unavailable', 'room is unavailable')
  }
  if (room.pin) {
    const pin = typeof req.body?.pin === 'string' ? req.body.pin : ''
    if (!pin) return sendError(res, 401, 'pin_required', 'this room requires a PIN')
    if (pin !== room.pin) return sendError(res, 403, 'pin_invalid', 'the PIN is not correct')
  }
  const now = Date.now()
  const participantId = newId('par')
  const participantToken = newToken()
  const statusToken = newToken()
  const requesterName = typeof req.body?.requester_name === 'string' ? req.body.requester_name.trim().slice(0, 32) : ''
  let approvedGuests = 0
  for (const p of room.participants.values()) {
    if (p.id !== room.hostId && p.approved) approvedGuests++
  }
  const autoApprove = room.active && approvedGuests === 0 && (room.mode === 'quick_send' || room.autoApproveFirst)
  if (autoApprove) room.autoApproveFirst = false
  const request = {
    id: newId('req'),
    room_id: room.id,
    status: autoApprove ? 'approved' : 'pending',
    mode: room.mode || 'session',
    requester_name: requesterName || undefined,
    created_at: iso(now),
    expires_at: iso(now + JOIN_REQUEST_MS),
  }
  const participant = {
    id: participantId,
    token: participantToken,
    approved: autoApprove,
    connected: false,
    ws: null,
  }
  room.participants.set(participantId, participant)
  const record = { request, participantId, statusToken }
  room.requests.set(request.id, record)
  roomJoinIndex.set(request.id, { roomId: room.id, record, watchers: new Set() })
  if (!autoApprove) broadcastRoomPending(room)

  res.setHeader('Cache-Control', 'no-store')
  return res.status(202).json({
    request,
    status_token: statusToken,
    participant_token: participantToken,
  })
})

app.get('/v1/rooms/join-requests/:requestId', (req, res) => {
  const entry = roomJoinIndex.get(req.params.requestId)
  const token = bearerToken(req)
  if (!entry || !token || entry.record.statusToken !== token) {
    return sendError(res, 404, 'join_not_found', 'join request is unavailable')
  }
  const room = rooms.get(entry.roomId)
  if (room) pruneRoom(room)
  res.setHeader('Cache-Control', 'no-store')
  return res.json({ request: entry.record.request })
})

app.post('/v1/rooms/:roomId/rejoin-requests', (req, res) => {
  const ctx = requireRoomParticipant(req, res, { requireApproved: false })
  if (!ctx) return
  const { room, member } = ctx
  const now = Date.now()
  const statusToken = newToken()
  const request = {
    id: newId('req'),
    room_id: room.id,
    status: member.approved ? 'approved' : 'pending',
    mode: room.mode || 'session',
    created_at: iso(now),
    expires_at: iso(now + JOIN_REQUEST_MS),
  }
  const record = { request, participantId: member.id, statusToken }
  room.requests.set(request.id, record)
  roomJoinIndex.set(request.id, { roomId: room.id, record, watchers: new Set() })
  if (request.status === 'pending') broadcastRoomPending(room)
  res.setHeader('Cache-Control', 'no-store')
  return res.status(202).json({ request, status_token: statusToken })
})

app.get('/v1/rooms/:roomId/join-requests', (req, res) => {
  const ctx = requireRoomParticipant(req, res)
  if (!ctx) return
  res.setHeader('Cache-Control', 'no-store')
  return res.json({ requests: pendingRoomRequests(ctx.room) })
})

app.post('/v1/rooms/:roomId/join-requests/:requestId/:decision', (req, res) => {
  const ctx = requireRoomParticipant(req, res)
  if (!ctx) return
  const { room } = ctx
  const decision = req.params.decision
  if (decision !== 'approve' && decision !== 'reject') {
    return sendError(res, 400, 'invalid_request', 'invalid decision')
  }
  const rec = room.requests.get(req.params.requestId)
  if (!rec) return sendError(res, 404, 'join_not_found', 'join request is unavailable')
  if (rec.request.status !== 'pending') {
    return sendError(res, 409, 'join_conflict', 'join request is no longer pending')
  }
  rec.request.status = decision === 'approve' ? 'approved' : 'rejected'
  const member = room.participants.get(rec.participantId)
  if (decision === 'approve') {
    if (!room.active) {
      room.active = true
      room.mode = room.mode || 'session'
      room.expiresAt = iso(Date.now() + ROOM_ACTIVE_MS)
    }
    rec.request.mode = room.mode
    if (member) member.approved = true
  } else if (member) {
    room.participants.delete(member.id)
  }
  notifyJoinWatchers(rec.request.id, { type: 'join_status', request: rec.request }, true)
  broadcastRoomPending(room)
  res.setHeader('Cache-Control', 'no-store')
  return res.json({ request: rec.request })
})

app.get('/v1/rooms/:roomId/participants', (req, res) => {
  const ctx = requireRoomParticipant(req, res)
  if (!ctx) return
  const participants = []
  for (const p of ctx.room.participants.values()) {
    if (p.approved) participants.push({ id: p.id })
  }
  res.setHeader('Cache-Control', 'no-store')
  return res.json({ participants })
})

app.delete('/v1/rooms/:roomId/participants/:participantId', (req, res) => {
  const ctx = requireRoomParticipant(req, res)
  if (!ctx) return
  const { room } = ctx
  const target = room.participants.get(req.params.participantId)
  if (!target) return sendError(res, 404, 'participant_unavailable', 'participant not found')
  target.connected = false
  const targetWs = target.ws
  target.ws = null
  room.participants.delete(target.id)
  if (targetWs && targetWs.readyState === 1) {
    try {
      targetWs.send(JSON.stringify({ type: 'peer_status', status: 'removed', participant_id: target.id }))
      targetWs.close(1000, 'removed')
    } catch {
      // ignore
    }
  }
  const connectedRemaining = Array.from(room.participants.values()).filter((other) => other.connected)
  if (connectedRemaining.length <= 1) {
    closeRoomState(room)
    return res.status(204).end()
  }
  for (const other of connectedRemaining) {
    if (other.ws && other.ws.readyState === 1) {
      other.ws.send(JSON.stringify({ type: 'peer_status', status: 'removed', participant_id: target.id }))
    }
  }
  return res.status(204).end()
})

app.post('/v1/rooms/:roomId/ticket', (req, res) => {
  const ctx = requireRoomParticipant(req, res, { requireActive: true })
  if (!ctx) return
  const { room, member } = ctx
  const token = newToken()
  const expiresAt = iso(Math.min(Date.now() + ROOM_TICKET_MS, Date.parse(room.expiresAt)))
  room.tickets.set(token, { participantId: member.id, expiresAt })
  res.setHeader('Cache-Control', 'no-store')
  return res.status(201).json({ ticket: { token, expires_at: expiresAt } })
})

app.get('/v1/rooms/:roomId/ice-servers', (req, res) => {
  const ctx = requireRoomParticipant(req, res)
  if (!ctx) return
  res.setHeader('Cache-Control', 'no-store')
  return res.json({ ice_servers: [] })
})

// HTTP Relay for live rooms (live streaming with bounded memory window & backpressure)
const MAX_RELAYS_PER_ROOM = 6
const MAX_RELAY_FILE_BYTES = 10 * 1024 * 1024 * 1024 // 10 GiB
const RELAY_WINDOW_BYTES = 1 * 1024 * 1024 // 1 MiB max unread buffer ahead of receiver
const RELAY_RETAIN_TAIL_BYTES = 256 * 1024 // keep 256 KiB tail behind reader for brief reconnects
const RELAY_APPEAR_WAIT_MS = 15_000
const RELAY_JOIN_WAIT_MS = 20_000
const RELAY_STALL_TIMEOUT_MS = 20_000
const RELAY_TRANSFER_ID_RE = /^[A-Za-z0-9._-]{1,128}$/

/** @type {Map<string, Set<() => void>>} */
const relayAppearWaiters = new Map()

function wakeRelayAppearWaiters(key) {
  const waiters = relayAppearWaiters.get(key)
  if (!waiters) return
  relayAppearWaiters.delete(key)
  for (const wake of waiters) wake()
}

function waitForRelayToAppear(key, timeoutMs, signalReq) {
  const existing = roomRelays.get(key)
  if (existing) return Promise.resolve(existing)
  return new Promise((resolve) => {
    let settled = false
    const onWake = () => {
      if (settled) return
      settled = true
      clearTimeout(timer)
      signalReq.off('close', onClose)
      const set = relayAppearWaiters.get(key)
      if (set) {
        set.delete(onWake)
        if (set.size === 0) relayAppearWaiters.delete(key)
      }
      resolve(roomRelays.get(key) || null)
    }
    const onClose = () => onWake()
    const timer = setTimeout(onWake, timeoutMs)
    let set = relayAppearWaiters.get(key)
    if (!set) {
      set = new Set()
      relayAppearWaiters.set(key, set)
    }
    set.add(onWake)
    signalReq.once('close', onClose)
  })
}

function countActiveRoomRelays(roomId) {
  let count = 0
  for (const entry of roomRelays.values()) {
    if (entry.roomId === roomId && (entry.status === 'waiting' || entry.status === 'streaming')) {
      count++
    }
  }
  return count
}

function clearRelayTimers(entry) {
  if (entry.stallTimer) {
    clearTimeout(entry.stallTimer)
    entry.stallTimer = null
  }
  if (entry.joinTimer) {
    clearTimeout(entry.joinTimer)
    entry.joinTimer = null
  }
}

function trimRelayChunks(entry) {
  if (entry.chunks.length === 0) return
  const retainFrom = entry.reader
    ? Math.min(entry.reader.cursor, Math.max(0, entry.written - RELAY_RETAIN_TAIL_BYTES))
    : 0
  while (entry.chunks.length > 0) {
    const first = entry.chunks[0]
    if (first.start + first.buf.length <= retainFrom) {
      entry.chunks.shift()
    } else {
      break
    }
  }
  entry.windowStart = entry.chunks.length > 0 ? entry.chunks[0].start : entry.written
}

function updateRelayBackpressure(entry) {
  if (!entry.putReq || entry.putEnded || entry.chunkEnded || entry.status === 'done' || entry.status === 'failed') return
  const unread = entry.written - (entry.reader ? entry.reader.cursor : 0)
  const shouldPause = unread >= RELAY_WINDOW_BYTES || Boolean(entry.reader && entry.reader.pausedForDrain)
  const shouldResume = unread <= RELAY_WINDOW_BYTES / 2 && (!entry.reader || !entry.reader.pausedForDrain)
  if (shouldPause && !entry.putPaused) {
    entry.putPaused = true
    entry.putReq.pause()
  } else if (shouldResume && entry.putPaused) {
    entry.putPaused = false
    entry.putReq.resume()
  }
}

function finishRelayFailure(entry, putStatus = 502, message = 'relay transfer failed') {
  if (entry.status === 'done' || entry.status === 'failed') return
  entry.status = 'failed'
  clearRelayTimers(entry)
  if (entry.reader) {
    const readerRes = entry.reader.res
    entry.reader = null
    try {
      if (!readerRes.headersSent) {
        sendError(readerRes, 502, 'relay_failed', message)
      } else if (!readerRes.writableEnded) {
        readerRes.destroy()
      }
    } catch {
      // ignore
    }
  }
  if (!entry.putSettled && entry.putRes) {
    entry.putSettled = true
    const putRes = entry.putRes
    entry.putReq = null
    entry.putRes = null
    try {
      if (!putRes.headersSent) {
        sendError(putRes, putStatus, 'relay_failed', message)
      } else if (!putRes.writableEnded) {
        putRes.end()
      }
    } catch {
      // ignore
    }
  }
  entry.chunks = []
  setTimeout(() => {
    if (roomRelays.get(entry.key) === entry) roomRelays.delete(entry.key)
  }, 15_000).unref()
}

function finishRelaySuccess(entry) {
  if (entry.status === 'done' || entry.status === 'failed') return
  entry.status = 'done'
  clearRelayTimers(entry)
  if (entry.reader) {
    const readerRes = entry.reader.res
    entry.reader = null
    try {
      if (!readerRes.writableEnded) readerRes.end()
    } catch {
      // ignore
    }
  }
  if (!entry.putSettled && entry.putRes) {
    entry.putSettled = true
    const putRes = entry.putRes
    entry.putReq = null
    entry.putRes = null
    try {
      putRes.setHeader('Cache-Control', 'no-store')
      if (!putRes.headersSent) {
        putRes.status(204).end()
      } else if (!putRes.writableEnded) {
        putRes.end()
      }
    } catch {
      // ignore
    }
  }
  entry.chunks = []
  setTimeout(() => {
    if (roomRelays.get(entry.key) === entry) roomRelays.delete(entry.key)
  }, 30_000).unref()
}

function bumpRelayStallTimer(entry) {
  if (entry.status === 'done' || entry.status === 'failed') return
  if (entry.stallTimer) clearTimeout(entry.stallTimer)
  entry.stallTimer = setTimeout(() => {
    finishRelayFailure(entry, 504, 'relay stalled: no bytes moved in time')
  }, RELAY_STALL_TIMEOUT_MS)
  entry.stallTimer.unref?.()
}

function flushRelayReader(entry) {
  if (entry.status === 'done' || entry.status === 'failed') return
  const reader = entry.reader
  if (!reader || reader.pausedForDrain) return
  if (reader.res.destroyed || reader.res.writableEnded) return

  for (let i = 0; i < entry.chunks.length; i++) {
    const chunk = entry.chunks[i]
    const chunkEnd = chunk.start + chunk.buf.length
    if (chunkEnd <= reader.cursor) continue
    const sliceOffset = Math.max(0, reader.cursor - chunk.start)
    const slice = sliceOffset > 0 ? chunk.buf.subarray(sliceOffset) : chunk.buf
    const ok = reader.res.write(slice)
    reader.cursor += slice.length
    if (reader.cursor > entry.read) entry.read = reader.cursor
    bumpRelayStallTimer(entry)
    if (!ok) {
      reader.pausedForDrain = true
      updateRelayBackpressure(entry)
      reader.res.once('drain', () => {
        if (entry.reader !== reader) return
        reader.pausedForDrain = false
        flushRelayReader(entry)
      })
      trimRelayChunks(entry)
      return
    }
  }

  trimRelayChunks(entry)
  updateRelayBackpressure(entry)

  if (entry.chunked && entry.chunkEnded && !entry.chunkFinal && !entry.putSettled && entry.putRes) {
    const unread = entry.written - reader.cursor
    if (!reader.pausedForDrain && unread <= RELAY_WINDOW_BYTES / 2) {
      entry.putSettled = true
      const putRes = entry.putRes
      entry.putReq = null
      entry.putRes = null
      try {
        putRes.setHeader('Cache-Control', 'no-store')
        if (!putRes.headersSent) putRes.status(204).end()
      } catch {
        // ignore
      }
    }
  }

  if (entry.putEnded && entry.reader === reader && !reader.pausedForDrain && reader.cursor >= entry.written) {
    finishRelaySuccess(entry)
  }
}

app.put('/v1/rooms/:roomId/relay/:transferId', (req, res) => {
  const ctx = requireRoomParticipant(req, res, { requireActive: true })
  if (!ctx) return
  const { room, member } = ctx
  const transferId = String(req.params.transferId || '')
  if (!RELAY_TRANSFER_ID_RE.test(transferId)) {
    return sendError(res, 400, 'invalid_request', 'invalid transfer id')
  }
  const isChunked = String(req.query.chunk || '') === '1'
  const isFinal = !isChunked || String(req.query.final ?? '1') !== '0'
  const targetId = String(req.query.to || '').trim()
  const offset = Number.parseInt(String(req.query.offset || '0'), 10)
  const chunkOffsetRaw = req.query.chunk_offset !== undefined ? String(req.query.chunk_offset) : String(offset)
  const chunkOffset = Number.parseInt(chunkOffsetRaw, 10)
  const declaredSizeRaw = isChunked ? (req.query.size || '0') : (req.query.size || req.headers['content-length'] || '0')
  const declaredSize = Number.parseInt(String(declaredSizeRaw), 10)
  if (
    !Number.isFinite(offset) ||
    offset < 0 ||
    !Number.isFinite(chunkOffset) ||
    chunkOffset < 0 ||
    !Number.isFinite(declaredSize) ||
    declaredSize < 0 ||
    declaredSize > MAX_RELAY_FILE_BYTES
  ) {
    res.setHeader('Connection', 'close')
    return sendError(res, 400, 'invalid_request', 'invalid relay offset or size')
  }
  const key = `${room.id}:${transferId}`
  const existing = roomRelays.get(key)

  let entry
  if (isChunked && existing && (existing.status === 'waiting' || existing.status === 'streaming')) {
    if (!existing.chunked) {
      res.setHeader('Connection', 'close')
      return sendError(res, 409, 'relay_conflict', 'relay transfer is not chunked')
    }
    if (existing.senderId !== member.id) {
      res.setHeader('Connection', 'close')
      return sendError(res, 403, 'forbidden', 'not authorized to append to this relay transfer')
    }
    if (existing.putReq) {
      res.setHeader('Connection', 'close')
      return sendError(res, 409, 'relay_busy', 'previous relay chunk is still in progress')
    }
    const expectedOffset = existing.offset + existing.written
    if (chunkOffset !== expectedOffset) {
      res.setHeader('Connection', 'close')
      res.setHeader('X-Relay-Offset', String(expectedOffset))
      return sendError(res, 409, 'relay_offset_mismatch', 'chunk offset does not match relay stream position')
    }
    entry = existing
    entry.putReq = req
    entry.putRes = res
    entry.putPaused = false
    entry.putSettled = false
    entry.chunkEnded = false
    entry.chunkFinal = isFinal
    bumpRelayStallTimer(entry)
  } else {
    if (isChunked && chunkOffset !== offset) {
      res.setHeader('Connection', 'close')
      return sendError(res, 400, 'invalid_request', 'initial chunk offset must match relay offset')
    }
    if (existing && (existing.status === 'waiting' || existing.status === 'streaming')) {
      finishRelayFailure(existing, 409, 'relay superseded')
    }
    if (countActiveRoomRelays(room.id) >= MAX_RELAYS_PER_ROOM) {
      res.setHeader('Connection', 'close')
      return sendError(res, 429, 'too_many_relays', 'too many concurrent relay transfers in room')
    }

    entry = {
      key,
      roomId: room.id,
      transferId,
      senderId: member.id,
      targetId,
      offset,
      size: declaredSize,
      written: 0,
      read: 0,
      status: 'waiting',
      chunks: [],
      windowStart: 0,
      chunked: isChunked,
      chunkFinal: isFinal,
      chunkEnded: false,
      putReq: req,
      putRes: res,
      putPaused: false,
      putEnded: false,
      putSettled: false,
      reader: null,
      stallTimer: null,
      joinTimer: null,
    }
    roomRelays.set(key, entry)
    wakeRelayAppearWaiters(key)

    entry.joinTimer = setTimeout(() => {
      if (!entry.reader && entry.status !== 'done' && entry.status !== 'failed') {
        finishRelayFailure(entry, 504, 'receiver did not attach to relay in time')
      }
    }, RELAY_JOIN_WAIT_MS)
    entry.joinTimer.unref?.()
    bumpRelayStallTimer(entry)
  }

  req.on('data', (chunk) => {
    if (entry.status === 'failed' || entry.status === 'done' || entry.putReq !== req) return
    if (!chunk || chunk.length === 0) return
    const buf = Buffer.isBuffer(chunk) ? chunk : Buffer.from(chunk)
    if (entry.written + buf.length > MAX_RELAY_FILE_BYTES) {
      finishRelayFailure(entry, 413, 'relay file too large')
      return
    }
    entry.chunks.push({ start: entry.written, buf })
    entry.written += buf.length
    bumpRelayStallTimer(entry)
    if (entry.reader) {
      flushRelayReader(entry)
    } else {
      updateRelayBackpressure(entry)
    }
  })

  req.on('end', () => {
    if (entry.status === 'failed' || entry.status === 'done' || entry.putReq !== req) return
    entry.chunkEnded = true
    if (!entry.chunked || entry.chunkFinal) {
      entry.putEnded = true
    }
    if (entry.reader) {
      flushRelayReader(entry)
    }
  })

  req.on('aborted', () => {
    if (entry.putReq === req && !entry.chunkEnded && !entry.putEnded) {
      finishRelayFailure(entry, 499, 'sender aborted relay upload')
    }
  })

  req.on('close', () => {
    if (entry.putReq === req && !entry.chunkEnded && !entry.putEnded && entry.status !== 'done' && entry.status !== 'failed') {
      finishRelayFailure(entry, 499, 'sender disconnected during relay upload')
    }
  })

  req.on('error', () => {
    if (entry.putReq === req) {
      finishRelayFailure(entry, 502, 'relay upload error')
    }
  })
})

app.get('/v1/rooms/:roomId/relay/:transferId/status', (req, res) => {
  const ctx = requireRoomParticipant(req, res)
  if (!ctx) return
  const transferId = String(req.params.transferId || '')
  if (!RELAY_TRANSFER_ID_RE.test(transferId)) {
    return sendError(res, 400, 'invalid_request', 'invalid transfer id')
  }
  const key = `${ctx.room.id}:${transferId}`
  const entry = roomRelays.get(key)
  if (!entry) return sendError(res, 404, 'not_found', 'relay transfer not found')
  if (entry.targetId && ctx.member.id !== entry.targetId && ctx.member.id !== entry.senderId) {
    return sendError(res, 403, 'forbidden', 'not authorized for this relay transfer')
  }
  res.setHeader('Cache-Control', 'no-store')
  return res.json({
    transfer_id: entry.transferId,
    status: entry.status,
    offset: entry.offset + entry.read,
    read: entry.read,
    written: entry.written,
    size: entry.size,
  })
})

app.get('/v1/rooms/:roomId/relay/:transferId', async (req, res) => {
  const ctx = requireRoomParticipant(req, res, { requireActive: true })
  if (!ctx) return
  const transferId = String(req.params.transferId || '')
  if (!RELAY_TRANSFER_ID_RE.test(transferId)) {
    return sendError(res, 400, 'invalid_request', 'invalid transfer id')
  }
  const key = `${ctx.room.id}:${transferId}`
  const entry = await waitForRelayToAppear(key, RELAY_APPEAR_WAIT_MS, req)
  if (req.destroyed || res.destroyed) return
  if (!entry || entry.status === 'failed') {
    return sendError(res, 404, 'not_found', 'relay transfer not found')
  }
  if (entry.targetId && ctx.member.id !== entry.targetId) {
    return sendError(res, 403, 'forbidden', 'not authorized for this relay transfer')
  }
  if (entry.reader) {
    res.setHeader('X-Relay-Offset', String(entry.offset + entry.reader.cursor))
    return sendError(res, 409, 'relay_busy', 'relay reader already attached')
  }
  const requestedOffset = Number.parseInt(String(req.query.offset || '0'), 10)
  if (!Number.isFinite(requestedOffset) || requestedOffset < 0) {
    return sendError(res, 400, 'invalid_request', 'invalid relay offset')
  }
  const relOffset = Math.max(0, requestedOffset - entry.offset)
  if (relOffset < entry.windowStart) {
    res.setHeader('X-Relay-Offset', String(entry.offset + entry.windowStart))
    return sendError(res, 410, 'relay_offset_gone', 'relay offset already sent')
  }
  if (relOffset > entry.written) {
    res.setHeader('X-Relay-Offset', String(entry.offset + entry.written))
    return sendError(res, 409, 'relay_offset_future', 'relay offset is ahead of sender')
  }

  if (entry.joinTimer) {
    clearTimeout(entry.joinTimer)
    entry.joinTimer = null
  }
  entry.status = 'streaming'
  const reader = {
    req,
    res,
    cursor: relOffset,
    pausedForDrain: false,
  }
  entry.reader = reader
  bumpRelayStallTimer(entry)

  res.status(relOffset > 0 ? 206 : 200)
  res.setHeader('Content-Type', 'application/octet-stream')
  res.setHeader('Cache-Control', 'no-store')
  res.setHeader('X-Accel-Buffering', 'no')
  res.setHeader('X-Relay-Offset', String(entry.offset + relOffset))
  if (entry.size > 0 && relOffset <= entry.size) {
    res.setHeader('Content-Length', String(entry.size - relOffset))
  } else if (entry.putEnded && entry.written >= relOffset) {
    res.setHeader('Content-Length', String(entry.written - relOffset))
  }
  res.flushHeaders()

  req.on('close', () => {
    if (entry.reader !== reader) return
    if (res.writableEnded) return
    entry.reader = null
    updateRelayBackpressure(entry)
    // Allow brief window for receiver to reconnect and resume from the retained tail.
    if (entry.status !== 'done' && entry.status !== 'failed') {
      entry.joinTimer = setTimeout(() => {
        if (!entry.reader && entry.status !== 'done' && entry.status !== 'failed') {
          finishRelayFailure(entry, 502, 'receiver disconnected')
        }
      }, 10_000)
      entry.joinTimer.unref?.()
    }
  })

  flushRelayReader(entry)
})

// ---------------------------------------------------------------------------
// Static Frontend Export Serving (matches backend/internal/web/static.go)
// ---------------------------------------------------------------------------

const MIME_TYPES = {
  '.html': 'text/html; charset=utf-8',
  '.js': 'application/javascript; charset=utf-8',
  '.mjs': 'application/javascript; charset=utf-8',
  '.css': 'text/css; charset=utf-8',
  '.json': 'application/json; charset=utf-8',
  '.webmanifest': 'application/manifest+json; charset=utf-8',
  '.svg': 'image/svg+xml',
  '.png': 'image/png',
  '.jpg': 'image/jpeg',
  '.jpeg': 'image/jpeg',
  '.ico': 'image/x-icon',
  '.txt': 'text/plain; charset=utf-8',
  '.woff2': 'font/woff2',
  '.woff': 'font/woff',
}

function resolveStaticFile(rawPath) {
  const clean = path.posix.normalize('/' + (rawPath || '/')).replace(/^\/+/, '')
  const candidates = []
  if (!clean) {
    candidates.push('index.html')
  } else if (path.posix.extname(clean)) {
    candidates.push(clean)
  } else {
    candidates.push(path.posix.join(clean, 'index.html'), `${clean}.html`)
    if (clean.startsWith('s/') && !clean.slice(2).includes('/')) {
      candidates.push('s/index.html')
    }
    if (clean.startsWith('manage/') && !clean.slice(7).includes('/')) {
      candidates.push('manage/index.html')
    }
  }
  for (const rel of candidates) {
    const full = path.resolve(WEB_DIR, rel)
    if (!full.startsWith(WEB_DIR)) continue
    try {
      const stat = fs.statSync(full)
      if (stat.isFile()) return { full, rel, status: 200 }
    } catch {
      // try next candidate
    }
  }
  const notFound = path.resolve(WEB_DIR, '404.html')
  if (fs.existsSync(notFound)) return { full: notFound, rel: '404.html', status: 404 }
  return null
}

let frontendBuildProcess = null
let frontendBuildFailed = false

function hasFrontendBuild() {
  return fs.existsSync(path.join(WEB_DIR, 'index.html'))
}

function ensureFrontendBuild() {
  if (hasFrontendBuild() || frontendBuildProcess) return
  frontendBuildFailed = false
  console.log('Frontend static export missing; building frontend in background...')
  const child = spawn('npm', ['run', 'build:frontend'], {
    cwd: __dirname,
    stdio: 'inherit',
  })
  frontendBuildProcess = child
  child.on('exit', (code) => {
    frontendBuildProcess = null
    if (code === 0 && hasFrontendBuild()) {
      frontendBuildFailed = false
      console.log('Frontend static export ready.')
    } else {
      frontendBuildFailed = true
      console.error(`Frontend build exited with code ${code ?? 'unknown'}.`)
    }
  })
  child.on('error', (err) => {
    frontendBuildProcess = null
    frontendBuildFailed = true
    console.error('Failed to spawn frontend build:', err)
  })
}

const BOOTSTRAP_HTML = `<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8" />
  <meta name="viewport" content="width=device-width, initial-scale=1" />
  <meta http-equiv="refresh" content="2" />
  <title>Starting Clyp…</title>
  <style>
    body { margin: 0; min-height: 100vh; display: grid; place-items: center; font-family: system-ui, -apple-system, sans-serif; background: #f3f5f8; color: #1f2937; }
    .card { text-align: center; padding: 24px 32px; border-radius: 16px; background: #ffffff; box-shadow: 0 4px 20px rgba(0,0,0,0.06); }
    p { margin: 8px 0 0; font-size: 14px; color: #6b7280; }
  </style>
</head>
<body>
  <div class="card">
    <strong>Starting Clyp…</strong>
    <p>Preparing interface, reloading automatically.</p>
  </div>
</body>
</html>`

app.use((req, res) => {
  if (req.method === 'POST' && path.posix.normalize('/' + req.path) === '/share-target') {
    const location = req.path.endsWith('/') ? '../create/?shared=failed' : 'create/?shared=failed'
    res.setHeader('Location', location)
    return res.status(303).end()
  }
  if (req.path === '/v1' || req.path.startsWith('/v1/')) {
    return sendError(res, 404, 'not_found', 'endpoint not found')
  }
  if (req.method !== 'GET' && req.method !== 'HEAD') {
    res.setHeader('Allow', 'GET, HEAD')
    return res.status(405).send('method not allowed')
  }
  const resolved = resolveStaticFile(req.path)
  if (!resolved) {
    if (!hasFrontendBuild()) {
      ensureFrontendBuild()
      if (!frontendBuildFailed) {
        res.setHeader('Content-Type', 'text/html; charset=utf-8')
        res.setHeader('Cache-Control', 'no-store')
        return res.status(200).send(BOOTSTRAP_HTML)
      }
    }
    return res.status(404).send('Frontend build missing. Run npm run build:frontend.')
  }
  const ext = path.extname(resolved.full).toLowerCase()
  res.setHeader('Content-Type', MIME_TYPES[ext] || 'application/octet-stream')
  if (
    resolved.rel === 'clyp-config.json' ||
    resolved.rel === 'sw.js' ||
    resolved.rel === 'site.webmanifest' ||
    resolved.rel.endsWith('.html')
  ) {
    res.setHeader('Cache-Control', 'no-cache')
  } else if (resolved.rel.startsWith('_next/static/')) {
    res.setHeader('Cache-Control', 'public, max-age=31536000, immutable')
  }
  return res.status(resolved.status).sendFile(resolved.full)
})

// ---------------------------------------------------------------------------
// WebSockets: Nearby Presence + Live Room Signaling & Join Events
// ---------------------------------------------------------------------------

const ADJECTIVES = ['Amber', 'Azure', 'Cedar', 'Coral', 'Crisp', 'Cyan', 'Ember', 'Fern', 'Frost', 'Jade', 'Maple', 'Mint', 'Opal', 'Pine', 'River', 'Sage', 'Silver', 'Slate', 'Solar', 'Teal']
const NOUNS = ['Badger', 'Crane', 'Deer', 'Falcon', 'Finch', 'Fox', 'Hawk', 'Heron', 'Lynx', 'Otter', 'Owl', 'Puffin', 'Raven', 'Robin', 'Seal', 'Swan', 'Swift', 'Tiger', 'Whale', 'Wren']

/** @type {Map<string, { info: any, ws: import('ws').WebSocket, clientId: string, alive: boolean }>} */
const nearbyClients = new Map()
const NEARBY_PING_INTERVAL_MS = 15_000

function parseUA(ua = '') {
  const lower = ua.toLowerCase()
  const device_type = /ipad|tablet/.test(lower)
    ? 'tablet'
    : /mobile|android|iphone/.test(lower)
      ? 'phone'
      : 'desktop'
  const browser = lower.includes('edg/')
    ? 'Edge'
    : lower.includes('firefox')
      ? 'Firefox'
      : lower.includes('chrome')
        ? 'Chrome'
        : lower.includes('safari')
          ? 'Safari'
          : 'Browser'
  return { device_type, browser }
}

function peersFor(excludeId, excludeClientId = '') {
  const list = []
  for (const [id, client] of nearbyClients.entries()) {
    if (id === excludeId) continue
    if (excludeClientId && client.clientId && client.clientId === excludeClientId) continue
    if (client.ws.readyState !== 1) continue
    list.push(client.info)
  }
  return list
}

function broadcastNearbyPeers(skipId = '') {
  for (const [id, client] of nearbyClients.entries()) {
    if (id === skipId || client.ws.readyState !== 1) continue
    client.ws.send(JSON.stringify({ type: 'peers', peers: peersFor(id, client.clientId) }))
  }
}

setInterval(() => {
  let evicted = false
  for (const [id, client] of nearbyClients.entries()) {
    if (client.ws.readyState !== 1 || !client.alive) {
      nearbyClients.delete(id)
      evicted = true
      try {
        client.ws.terminate()
      } catch {
        // ignore
      }
      continue
    }
    client.alive = false
    try {
      client.ws.ping()
    } catch {
      nearbyClients.delete(id)
      evicted = true
    }
  }
  if (evicted) broadcastNearbyPeers()
}, NEARBY_PING_INTERVAL_MS).unref()

function handleNearbyWS(ws, req, url) {
  const id = newId('dev')
  const preferred = String(url.searchParams.get('name') || '')
    .replace(/[^A-Za-z0-9 _-]/g, '')
    .trim()
    .slice(0, 32)
  const clientId = String(url.searchParams.get('client') || '')
    .replace(/[^A-Za-z0-9_-]/g, '')
    .trim()
    .slice(0, 64)

  // Replace any stale socket from the same browser tab immediately so a session never sees itself.
  if (clientId) {
    for (const [existingId, existing] of nearbyClients.entries()) {
      if (existing.clientId === clientId) {
        nearbyClients.delete(existingId)
        try {
          existing.ws.close(1000, 'replaced')
        } catch {
          try {
            existing.ws.terminate()
          } catch {
            // ignore
          }
        }
      }
    }
  }

  const name = preferred || `${ADJECTIVES[crypto.randomInt(ADJECTIVES.length)]} ${NOUNS[crypto.randomInt(NOUNS.length)]}`
  const { device_type, browser } = parseUA(req.headers['user-agent'])
  const info = { id, name, device_type, browser, status: 'available', scope: 'lan' }
  const entry = { info, ws, clientId, alive: true }
  nearbyClients.set(id, entry)

  ws.on('pong', () => {
    entry.alive = true
  })

  ws.send(JSON.stringify({ type: 'welcome', self: info, peers: peersFor(id, clientId) }))
  broadcastNearbyPeers(id)

  ws.on('message', (raw) => {
    entry.alive = true
    const msg = safeJsonParse(raw)
    if (!msg || typeof msg.type !== 'string') return
    if (msg.type === 'status') {
      if (msg.status === 'available' || msg.status === 'busy' || msg.status === 'in_room') {
        info.status = msg.status
        info.room_code = msg.status === 'in_room' && typeof msg.room_code === 'string' ? msg.room_code : undefined
        broadcastNearbyPeers(id)
      }
    } else if (msg.type === 'invite' && typeof msg.to === 'string') {
      if (msg.to === id) return
      const target = nearbyClients.get(msg.to)
      if (!target || target.ws.readyState !== 1 || (clientId && target.clientId === clientId)) {
        ws.send(JSON.stringify({ type: 'invite_error', to: msg.to, message: 'That device is no longer nearby.' }))
        return
      }
      if (target.info.status !== 'available') {
        ws.send(JSON.stringify({ type: 'invite_error', to: msg.to, message: `${target.info.name} is busy right now.` }))
        return
      }
      target.ws.send(JSON.stringify({
        type: 'invite',
        from: id,
        from_name: info.name,
        from_device_type: info.device_type,
        mode: msg.mode,
        code: msg.code,
        file_count: Number(msg.file_count) || 0,
      }))
    } else if (msg.type === 'invite_response' && typeof msg.to === 'string') {
      if (msg.to === id) return
      const target = nearbyClients.get(msg.to)
      if (target && target.ws.readyState === 1) {
        target.ws.send(JSON.stringify({
          type: 'invite_response',
          from: id,
          from_name: info.name,
          accepted: Boolean(msg.accepted),
        }))
      }
    }
  })

  const cleanup = () => {
    if (nearbyClients.get(id) === entry) {
      nearbyClients.delete(id)
      broadcastNearbyPeers()
    }
  }

  ws.on('close', cleanup)
  ws.on('error', cleanup)
}

/** @type {Map<import('ws').WebSocket, { alive: boolean }>} */
const roomSockets = new Map()
const ROOM_PING_INTERVAL_MS = 20_000

setInterval(() => {
  for (const [ws, state] of roomSockets.entries()) {
    if (ws.readyState !== 1 || !state.alive) {
      roomSockets.delete(ws)
      try {
        ws.terminate()
      } catch {
        // ignore
      }
      continue
    }
    state.alive = false
    try {
      ws.ping()
    } catch {
      roomSockets.delete(ws)
    }
  }
}, ROOM_PING_INTERVAL_MS).unref()

function trackRoomSocket(ws) {
  const state = { alive: true }
  roomSockets.set(ws, state)
  ws.on('pong', () => {
    state.alive = true
  })
  ws.on('message', () => {
    state.alive = true
  })
  const untrack = () => roomSockets.delete(ws)
  ws.on('close', untrack)
  ws.on('error', untrack)
}

function handleRoomSignalWS(ws, roomId) {
  trackRoomSocket(ws)
  let attachedRoom = null
  let attachedMember = null

  const authTimer = setTimeout(() => {
    if (!attachedMember) ws.close(1008, 'ticket authentication required')
  }, 5000)

  ws.on('message', (raw) => {
    const msg = safeJsonParse(raw)
    if (!msg || typeof msg.type !== 'string') {
      ws.close(1008, 'invalid signaling message')
      return
    }
    if (!attachedMember) {
      clearTimeout(authTimer)
      if (msg.type !== 'authenticate' || typeof msg.ticket !== 'string') {
        ws.close(1008, 'ticket authentication required')
        return
      }
      const room = rooms.get(roomId)
      if (!room || !pruneRoom(room)) {
        ws.close(1008, 'room unavailable')
        return
      }
      const ticket = room.tickets.get(msg.ticket)
      if (!ticket || Date.parse(ticket.expiresAt) <= Date.now()) {
        ws.close(1008, 'invalid or expired ticket')
        return
      }
      room.tickets.delete(msg.ticket)
      const member = room.participants.get(ticket.participantId)
      if (!member || !member.approved) {
        ws.close(1008, 'unauthorized')
        return
      }
      attachedRoom = room
      attachedMember = member
      member.connected = true
      member.ws = ws

      ws.send(JSON.stringify({ type: 'peer_status', status: 'joined', participant_id: member.id }))
      for (const other of room.participants.values()) {
        if (other.id !== member.id && other.connected && other.ws && other.ws.readyState === 1) {
          ws.send(JSON.stringify({ type: 'peer_status', status: 'joined', participant_id: other.id }))
          other.ws.send(JSON.stringify({ type: 'peer_status', status: 'joined', participant_id: member.id }))
        }
      }
      ws.send(JSON.stringify({ type: 'join_requests', requests: pendingRoomRequests(room) }))
      return
    }

    if (msg.type === 'transfer_telemetry') return
    if (typeof msg.to !== 'string' || !msg.to) return
    const target = attachedRoom.participants.get(msg.to)
    if (target && target.connected && target.ws && target.ws.readyState === 1) {
      target.ws.send(JSON.stringify({ ...msg, from: attachedMember.id }))
    }
  })

  const cleanup = () => {
    clearTimeout(authTimer)
    if (!attachedRoom || !attachedMember) return
    if (attachedMember.ws === ws) {
      attachedMember.connected = false
      attachedMember.ws = null
      for (const other of attachedRoom.participants.values()) {
        if (other.connected && other.ws && other.ws.readyState === 1) {
          other.ws.send(JSON.stringify({ type: 'peer_status', status: 'disconnected', participant_id: attachedMember.id }))
        }
      }
    }
  }
  ws.on('close', cleanup)
  ws.on('error', cleanup)
}

function handleJoinEventsWS(ws, requestId) {
  trackRoomSocket(ws)
  let entry = null
  const authTimer = setTimeout(() => {
    if (!entry) ws.close(1008, 'authentication required')
  }, 5000)

  ws.once('message', (raw) => {
    clearTimeout(authTimer)
    const msg = safeJsonParse(raw)
    if (!msg || msg.type !== 'authenticate' || typeof msg.status_token !== 'string') {
      ws.close(1008, 'authentication required')
      return
    }
    const found = roomJoinIndex.get(requestId)
    if (!found || found.record.statusToken !== msg.status_token) {
      ws.send(JSON.stringify({ type: 'join_status', error: 'join_not_found' }))
      ws.close(1000, 'join_not_found')
      return
    }
    entry = found
    ws.send(JSON.stringify({ type: 'join_status', request: found.record.request }))
    if (found.record.request.status !== 'pending') {
      ws.close(1000, 'done')
      return
    }
    found.watchers.add(ws)
  })

  const cleanup = () => {
    clearTimeout(authTimer)
    if (entry) entry.watchers.delete(ws)
  }
  ws.on('close', cleanup)
  ws.on('error', cleanup)
}

function handlePendingEventsWS(ws, roomId) {
  trackRoomSocket(ws)
  let watchedRoom = null
  const authTimer = setTimeout(() => {
    if (!watchedRoom) ws.close(1008, 'authentication required')
  }, 5000)

  ws.once('message', (raw) => {
    clearTimeout(authTimer)
    const msg = safeJsonParse(raw)
    if (!msg || msg.type !== 'authenticate' || typeof msg.participant_token !== 'string') {
      ws.close(1008, 'authentication required')
      return
    }
    const room = rooms.get(roomId)
    if (!room || !pruneRoom(room)) {
      ws.send(JSON.stringify({ type: 'join_requests', requests: [], error: 'room_unavailable' }))
      ws.close(1000, 'room_unavailable')
      return
    }
    const member = findRoomParticipant(room, msg.participant_token)
    if (!member || !member.approved) {
      ws.send(JSON.stringify({ type: 'join_requests', requests: [], error: 'forbidden' }))
      ws.close(1000, 'forbidden')
      return
    }
    watchedRoom = room
    room.pendingWatchers.add(ws)
    ws.send(JSON.stringify({ type: 'join_requests', requests: pendingRoomRequests(room) }))
  })

  const cleanup = () => {
    clearTimeout(authTimer)
    if (watchedRoom) watchedRoom.pendingWatchers.delete(ws)
  }
  ws.on('close', cleanup)
  ws.on('error', cleanup)
}

// ---------------------------------------------------------------------------
// HTTP + WebSocket Server Bootstrap
// ---------------------------------------------------------------------------

const server = http.createServer(app)
const wss = new WebSocketServer({ noServer: true })

server.on('upgrade', (req, socket, head) => {
  const url = new URL(req.url || '/', `http://${req.headers.host || 'localhost'}`)
  const pathname = url.pathname

  if (pathname === '/v1/nearby/ws') {
    wss.handleUpgrade(req, socket, head, (ws) => handleNearbyWS(ws, req, url))
    return
  }

  let match = pathname.match(/^\/v1\/rooms\/([^/]+)\/signal$/)
  if (match) {
    const roomId = decodeURIComponent(match[1])
    wss.handleUpgrade(req, socket, head, (ws) => handleRoomSignalWS(ws, roomId))
    return
  }

  match = pathname.match(/^\/v1\/rooms\/join-requests\/([^/]+)\/events$/)
  if (match) {
    const requestId = decodeURIComponent(match[1])
    wss.handleUpgrade(req, socket, head, (ws) => handleJoinEventsWS(ws, requestId))
    return
  }

  match = pathname.match(/^\/v1\/rooms\/([^/]+)\/join-requests\/events$/)
  if (match) {
    const roomId = decodeURIComponent(match[1])
    wss.handleUpgrade(req, socket, head, (ws) => handlePendingEventsWS(ws, roomId))
    return
  }

  socket.destroy()
})

server.listen(PORT, HOST, () => {
  console.log(`Clyp server listening on http://${HOST}:${PORT}`)
  ensureFrontendBuild()
})
