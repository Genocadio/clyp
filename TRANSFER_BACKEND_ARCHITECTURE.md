# Clyp Backend Transfer Architecture

**Status:** Server-mediated transfers are implemented. Direct signaling,
metadata-only completion, and TURN credential issuance are implemented as a
single-instance prototype. Transfer sessions, join requests, recipient binding,
and completion state are durable in PostgreSQL/SQLite. One-use ticket hashes
are persisted and atomically consumed. WebSocket peers and signaling payloads
use PostgreSQL LISTEN/NOTIFY fan-out in cloud mode. Live WebSocket peers remain
process-local and TURN/browser deployment remains incomplete.
**Updated:** 2026-12-08

This document describes how the backend models shares, uploads, downloads,
direct transfers, and hybrid sessions; which state is durable; and what remains
before direct/hybrid transfer is ready for production.

## 1. Architecture at a glance

```text
Management / recipient clients
              |
       HTTPS REST + WSS
              |
       Go API (chi router)
       /        |          \
 Shares &    Upload /    Transfer handlers
 capabilities downloads        |
     |          |          +---+----------------+
     |          |          |                    |
 PostgreSQL/  Postgres/   Signaling Hub       Transfer service
 SQLite       SQLite      in process             |
                  |            |           PostgreSQL/SQLite
             Storage adapter   |           direct-item transaction
                  |        WebSocket
            MinIO / S3       relay only
                                  |
                          sender <-> recipient
                          WebRTC DataChannel
                          (not implemented here)

 Separate worker -> expiration, cleanup, and retryable sweeps
```

The backend is a Go modular monolith, not a set of microservices. HTTP routes
are assembled in `backend/cmd/clyp`; domain services use repository and storage
interfaces. Cloud mode uses PostgreSQL and S3-compatible storage such as
MinIO. Clyp Local uses SQLite and filesystem storage and must not require
PostgreSQL, Redis/Valkey, MinIO, or TURN. The Next.js web app is in `frontend/`.

The [Dockerfile](./backend/Dockerfile) builds static API and worker binaries
into a non-root distroless image. The default container entrypoint runs the
API; the worker is a separate process.

## 2. The backend has three different session concepts

Do not treat these as one record:

| Record | Purpose | Persistence |
|---|---|---|
| Share (`sessions.Share`) | Authorization boundary, expiry, quotas, state, and download accounting. | PostgreSQL or SQLite. |
| Upload (`uploads.Upload`) | Resumable server upload metadata, offset, status, and storage key. | PostgreSQL or SQLite; bytes/manifests are handled by the selected storage adapter. |
| Transfer (`transfers.Session`) | Short-lived direct/hybrid negotiation state, route, file metadata, owner, and approved recipient. | PostgreSQL or SQLite; active rooms and transient signaling state are reconstructed in the in-memory Hub. |

Items are durable share content:

- Server-delivered file items reference object storage; an upload row represents
  their file count and size reservation.
- Text items store text in the database.
- Direct-delivered items store metadata, transfer ID, and recipient-confirmed
  SHA-256, but no file bytes or storage key.
- PostgreSQL and SQLite keep direct-item persistence separate from the existing
  server-file item table.

The `delivery_reservations` table is the durable accounting record for both
server download leases and direct transfers. Server claims reserve a row before
streaming. Sender approval locks the transfer and share records, revalidates the
recipient capability, reserves a direct row, persists the recipient binding,
and marks the request approved in one database transaction. The Hub is then
synchronized from that committed binding. Direct completion commits the
reservation, metadata item, transfer state, and share download count in one
transaction.

## 3. Share-mediated transfer path

This is the reliable, currently implemented path:

1. The sender creates an upload through
   `POST /v1/shares/{id}/uploads`. Management authorization and the upload
   service check share state, file limits, share quotas, and concurrent upload
   capacity.
2. The backend creates upload metadata and reserves quota in a database
   transaction. The storage adapter begins a resumable upload.
3. The sender writes chunks to `PATCH /v1/uploads/{id}` at the expected
   `Upload-Offset`; the upload can be resumed from its persisted offset.
4. `POST /v1/uploads/{id}/complete` finalizes the object and transactionally
   creates the file item, completes the upload, and activates the share when
   appropriate.
5. An authorized recipient claims a server-route reservation, streams full or
   ranged bytes, then completes or releases it. A completed reservation
   increments the share's download count once.
6. Cleanup workers expire abandoned uploads and shares and retry failed
   storage cleanup.

Storage operations go through the `ObjectStorage` abstraction. Cloud mode
selects S3-compatible MinIO; local mode uses filesystem storage. PostgreSQL
locks the share row for quota reservations; SQLite uses its single-writer
transaction model.

## 4. Direct and hybrid transfer state

### State machine

The lifecycle model defines:

```text
pending -> signaling -> connected -> completed
    \          \           \
     +----------+-----------+--> fallback -> completed
                 \                 (hybrid only)
                  +--> cancelled / failed / expired
```

The model permits completion from `connected` or `fallback`. A direct route
cannot transition to `fallback`; only a hybrid route can. Expiry is enforced
against a short-lived session deadline.

The Hub stores sender/recipient roles, live ticket maps, message-order state,
and local WebSocket peers in memory. Durable session, approval, and ticket
hash records are loaded or consumed from the database. Live peers and
in-flight signaling order are deliberately not restored. Creation is capped at
1,000 active sessions per process and 10 per share. Sessions last at most five
minutes. Tickets last at most 30 seconds; up to three live tickets per role can
be issued. Those are process-local limits, not cluster-wide limits.

### Session creation and participant binding

`POST /v1/shares/{id}/transfers` is management-authorized (`invite` permission).
It accepts a route (`direct` or `hybrid`), file metadata, and optional
`relay_only`. The backend validates metadata and creates a short-lived transfer
session with a sender ticket.

The recipient first requests approval at
`POST /v1/shares/{id}/transfers/{transferID}/join-requests`. The sender polls
pending requests at `GET .../join-requests`, then approves or rejects at
`POST .../join-requests/{requestID}/approve` or `/reject`. Requests expire after
two minutes, are idempotent per recipient capability, and are limited to ten
per transfer. Approval revalidates the recipient capability, reserves delivery capacity,
records the binding and approval transactionally, then synchronizes the local
Hub. Pending requests and transfer state survive an API restart; live peers,
tickets, and signaling payloads do not. The recipient-ticket
`POST` issues a one-use ticket only after that approval. The recipient ICE
configuration `GET` is read-only and requires the approved binding. The
capability token itself is not stored in the Hub; the parent capability is
revalidated when the socket joins and for each signaling message.

The database is authoritative for session lifecycle and recipient approval.
The process-local Hub remains responsible for socket presence and signaling
order. A committed approval is synchronized into that Hub; if synchronization
fails, retrying the idempotent approval restores the local binding. This does
not provide cross-instance signaling or cluster-wide capacity limits.

### Signaling

Both participants connect to
`GET /v1/transfers/{transferID}/signal` using WebSocket. The first text frame
must be:

```json
{ "type": "authenticate", "ticket": "<one-use-ticket>" }
```

Tickets are not accepted in URLs. Signal messages use strict JSON validation:

| Type | Allowed participant | Backend behavior |
|---|---|---|
| `offer` | Sender | Relays one SDP offer to recipient. |
| `answer` | Recipient | Relays one answer after an offer. |
| `candidate` | Either | Relays a bounded ICE candidate after negotiation starts. |
| `transport_connected` | Either | Records participant readiness; Hub reports connected once both peers report readiness after answer exchange. |
| `fallback` | Sender, hybrid only | Persists fallback state and broadcasts status. A separate authenticated POST starts or resumes the correlated upload. |
| `cancel` | Sender | Cancels and broadcasts status. |

Server notifications include `peer_status` (`joined`/`disconnected`) and
`transfer_status` (`connected`, `fallback`, `cancelled`, or `completed`). The
Hub limits signaling to 120 messages per participant per minute; WebSocket
messages, SDP, and candidates have separate size bounds.

If a socket disconnects, a participant may request a new ticket while the
session is active. The ticket is still one-use. The default WebSocket origin
policy is same-origin; separate-origin frontend hosting and reverse-proxy WSS
upgrade configuration have not been deployed.

### Direct success and accounting

The WebRTC file bytes are intended to travel between browsers over a
DataChannel. The backend does not currently implement that DataChannel and
never relays file content through signaling.

After the recipient confirms direct delivery, it calls
`POST /v1/shares/{id}/transfers/{transferID}/complete` with the received
SHA-256. `transfers.Service.CompleteDirect`:

1. Checks the transfer is connected (or an idempotent completed retry), that
   the recipient capability matches the one bound to the session, and that the
   supplied hash matches the sender-declared hash.
2. Locks the persisted transfer and share rows, then finds the active direct
   reservation created during sender approval.
3. Checks share access, file count, per-file size, and
   aggregate share size.
4. Creates a metadata-only direct item, commits the reservation, and increments
   the share's download count in the same database transaction.
5. Uses transfer ID uniqueness for idempotent retries. A retry returns the
   existing item and does not increment the count again.
6. Marks the durable transfer completed in the same transaction, then updates
   the Hub and broadcasts status.

The digest is recipient-attested, not independently verified by the server.
The item cannot be fetched through server download endpoints. Direct and
server-mediated deliveries now reserve from the same quota pool. Recipient
receipts are still represented as metadata-only share items; the selected
recipient-scoped receipt model is not implemented yet.

Transfer lifecycle state and approval requests are durable. A restart restores
unexpired sessions and bindings, but loses tickets, socket presence, and
in-flight signaling order.

### Hybrid fallback: current behavior and gap

The lifecycle model and signaling protocol allow a sender to request fallback
for a hybrid session. The current implementation stops at changing the
in-memory state and notifying peers. It does **not**:

- Create or bind a resumable upload to the transfer ID.
- Start server upload automatically.
- Tie a completed upload item or recipient download lease back to the transfer.
- Mark the fallback transfer completed when server delivery finishes.
- Persist fallback status across process restart.

The intended product policy is to restart a failed direct attempt through the
existing server upload flow from byte zero. Once that server upload has begun,
the existing resumable upload API continues from its persisted offset. This
policy is not yet orchestrated by the backend, so hybrid fallback must not be
reported as complete functionality.

## 5. TURN/STUN backend behavior

Optional configuration:

| Variable | Purpose |
|---|---|
| `CLYP_STUN_URLS` | Comma-separated STUN URLs. |
| `CLYP_TURN_URLS` | Comma-separated TURN/TURNS URLs. |
| `CLYP_TURN_SHARED_SECRET` | Server-only coturn REST shared secret (minimum 16 characters). |
| `CLYP_TURN_CREDENTIAL_LIFETIME` | Credential lifetime cap; defaults to 10 minutes. |

Sender and recipient ICE endpoints return configured ICE servers. TURN
credentials use the coturn REST HMAC-SHA1 scheme; the username includes expiry
and transfer ID. Expiry is the earlier of the configured TTL and transfer
expiry. `relay_only` sessions return `ice_transport_policy: "relay"` and are
rejected at creation unless TURN settings can issue credentials.

This is credential issuance only. No coturn service, firewall/range policy,
connection or bandwidth quotas, private-address destination restrictions, TURN
health monitoring, or network connectivity tests have been deployed. A
short-lived credential does not by itself prevent an unrestricted relay.

## 6. Backend HTTP contract summary

All routes below are under `/v1`.

| Method and route | Authorization | Current purpose |
|---|---|---|
| `POST /shares/{id}/transfers` | Management `invite` | Create direct/hybrid session; returns sender ticket. |
| `POST /shares/{id}/transfers/{transferID}/sender-ticket` | Management `invite` | Issue replacement sender ticket. |
| `POST /shares/{id}/transfers/{transferID}/recipient-ticket` | Recipient `download` | Bind recipient and issue ticket. |
| `GET /shares/{id}/transfers/{transferID}/sender-ice-servers` | Management `invite` | Return sender ICE configuration and temporary TURN credentials. |
| `GET /shares/{id}/transfers/{transferID}/recipient-ice-servers` | Bound recipient `download` | Return ICE configuration without changing transfer state. |
| `DELETE /shares/{id}/transfers/{transferID}` | Creating management capability | Cancel the transfer. |
| `POST /shares/{id}/transfers/{transferID}/complete` | Bound recipient `download` | Persist direct item and count its completion exactly once. |
| `GET /transfers/{transferID}/signal` | One-use ticket in first WSS frame | Relay signaling metadata. |

`POST /shares/{id}/transfers` expects a JSON body shaped like:

```json
{
  "route": "hybrid",
  "relay_only": false,
  "file": {
    "name": "archive.zip",
    "content_type": "application/zip",
    "size": 123456,
    "sha256": "<64 hexadecimal characters>"
  }
}
```

Direct completion expects `{ "sha256": "<recipient-computed hash>" }`. Error
responses use the backend's structured `{ "error": { "code", "message" } }`
shape. Tickets serialize as `token` and `expires_at`.

## 7. Security, limits, and operational boundary

- Management and recipient capabilities remain share-scoped. The Hub stores
  capability IDs and token hashes, not plaintext bearer tokens.
- Ticket tokens are short-lived and one-use; never put them in URLs or logs.
- Signal data is strict, size-limited, role-checked, rate-limited, and
  revalidated against the parent capability.
- Share access, quotas, transfer lifecycle, and direct-item/download accounting
  are checked or persisted in database transactions; socket presence and
  signaling order remain process-local.
- `/healthz` is liveness; `/readyz` checks database and storage. Request,
  sweep, and worker observability are implemented separately from transfer
  state.
- Do not add API replicas until shared session/ticket state and cross-instance
  WebSocket fan-out exist. Also address shared throttling, upload mutation
  locking, worker claims, and storage/database reconciliation.
- No running containers, ports, reverse proxy, or production service settings
  were changed for this implementation.

## 8. Backend completion plan

### A. Make transfer state multi-instance safe

- Transfer sessions, approval requests, route, expiry, lifecycle, and recipient
  binding are durable in PostgreSQL/SQLite and recovered on process startup.
- Persist only one-use ticket hashes, then consume them atomically and enforce
  role/session limits across replicas.
- Add Redis/Valkey coordination and cross-instance signaling fan-out, with
  PostgreSQL authoritative for durable transfer and share records.
- Ensure capability revocation and share termination invalidate tickets and
  active participants across replicas.

### B. Complete hybrid-to-server orchestration

- Add a fallback operation that atomically changes session route state and
  creates a transfer-to-upload correlation.
- Restrict fallback to hybrid sessions, authorized sender, and active share.
- Start a fresh upload at byte zero after direct failure; preserve ordinary
  resumability thereafter.
- Track upload completion separately from recipient download completion.
- Complete/cancel the transfer and account against the correct route exactly
  once; define restart and retry behavior for partial failures.

### C. Finish TURN operations

- Provision a maintained TURN service and configure relay port/firewall policy.
- Configure server-side quotas and deny private, loopback, link-local, and
  otherwise prohibited relay destinations.
- Add TURN health/capacity metrics and alerts.
- Test short-lived credentials, direct connectivity, relay-only connectivity,
  credential expiry, and denied destinations against the actual service.

### D. Verify backend behavior end to end

- Add failure-injection tests for database/storage partial failures and
  reconciliation.
- Test concurrent completion, cancellation, revocation, expiry, and fallback
  requests against PostgreSQL.
- Test two API replicas with peers on different instances and verify ticket
  consumption, signaling, status delivery, and restart recovery.
- Load-test configured session, upload, download, and relay limits before
  increasing deployment scale.

## 9. Current verification

The implementation was validated with:

- `cd backend && go test -race ./...`
- `cd backend && go vet ./...`
- `cd backend && go build ./cmd/clyp ./cmd/worker`

PostgreSQL conformance tests are conditional on `CLYP_TEST_DATABASE_URL`.
TURN connectivity was not tested because no TURN service was provisioned.

## References

- [Transfer implementation plan](./TRANSFER_IMPLEMENTATION_PLAN.md)
- [Backend README and configuration](./backend/README.md)
- [Frontend product and deployment plan](./FRONTEND_PLAN.md)
