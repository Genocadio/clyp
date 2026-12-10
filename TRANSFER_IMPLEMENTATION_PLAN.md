# Clyp Direct and Hybrid Transfer Plan

Updated: 2026-12-08

## Purpose

Keep the existing MinIO-backed upload/download path as the reliable baseline,
then add optional browser-to-browser WebRTC transfer and hybrid fallback. This
plan also records the multi-instance work that must be completed before scaling
the API or worker horizontally.

## Current state

| Area | Status |
|---|---|
| Server-mediated upload/download | Implemented and deployed with PostgreSQL and MinIO; resumable uploads and range downloads are working. |
| Transfer coordination | Lifecycle model and in-memory single-instance coordinator implemented. Direct completion persists a metadata-only item and atomically counts one recipient-confirmed download; sessions and transfer bytes are not persisted. |
| WebSocket signaling | Prototype API and ticket-authenticated relay implemented with race-tested session, role, and message checks. Not deployed; reverse-proxy WebSocket support and frontend origin policy remain unconfigured. |
| STUN/TURN | Backend ICE URL configuration and transfer-scoped short-lived TURN REST credential issuance are implemented. No STUN/TURN service deployment or connectivity validation has been performed. |
| WebRTC client | Implemented in the sibling `frontend/` application; direct-room transfers and share-link uploads are available. |
| Multi-instance readiness | Not ready: upload storage locking and shared throttling are process-local. Cleanup tasks have no explicit worker lease/claim mechanism. |

The frontend product requirements are in [FRONTEND_PLAN.md](./FRONTEND_PLAN.md),
and implementation details are tracked in [PROGRESS.md](./PROGRESS.md) and
[backend/README.md](./backend/README.md).

## Design principles

- Server-mediated transfer remains available; direct transfer is an
  optimization, not a prerequisite.
- A sender who is offline can only transfer content already uploaded to server
  storage.
- WebRTC signaling exchanges connection metadata only. File bytes travel over
  the DataChannel or the existing MinIO-backed path, not through the signaling
  service.
- All routes must preserve share scope, expiry, revocation, recipient
  authorization, quotas, and download accounting.
- Never expose long-lived management or recipient capabilities in WebSocket
  URLs, logs, metrics, or browser-visible diagnostics.
- TURN must require short-lived credentials and must not be an unrestricted
  relay.

## Phase 0 — Define the transfer contract

**Status: In progress.** The lifecycle model, signaling protocol, direct-item
representation, and direct-completion accounting are implemented and tested.
Privacy policy and actual fallback integration remain open.

Initial decisions encoded in the model:

- Sessions are direct or hybrid; the existing server upload/download remains
  the fallback rather than a third session mode.
- Lifecycle states are pending, signaling, connected, fallback, completed,
  cancelled, failed, and expired.
- Direct sessions cannot enter fallback. Hybrid sessions can fall back before
  completion. Completion is allowed only after connection or fallback.
- Expired sessions reject further transitions. Completion, cancellation,
  failure, and expiry are terminal and repeatable where applicable.
- The in-memory model stores session/share IDs, route, state, timestamps, file
  metadata, and the capability/item IDs needed for completion. It does not
  store bearer tokens, SDP, ICE candidates, or file content.

- Direct completion creates a metadata-only share item with recipient-attested
  SHA-256 metadata; the backend cannot independently verify bytes it never
  receives.
- A confirmed direct delivery consumes one share download count, atomically
  with item creation. Retries are idempotent.
- If direct delivery fails, the intended fallback is a fresh server-mediated
  upload from offset zero; the automatic coordinator and binding are not yet
  implemented.
- Privacy defaults, relay-only behavior, and session limits still need review.

**Acceptance:** API and protocol notes describe authorization, state
transitions, fallback semantics, expiry, and accounting before the direct
transfer client is enabled.

## Phase 1 — STUN/TURN service and credential issuance

**Status: Backend configuration and credential issuance implemented; TURN
deployment and operational validation remain.**

- Select and deploy a managed TURN service or a maintained `coturn` instance;
  document DNS, TLS, UDP/TCP ports, relay port ranges, firewall rules, and
  health checks.
- Backend configuration now accepts STUN/TURN URLs, a server-only TURN REST
  shared secret, and a credential lifetime. Authenticated sender and recipient
  endpoints issue transfer-scoped TURN REST HMAC credentials, expiring at the
  earlier of that lifetime or the transfer expiry.
- A `relay_only` transfer option is returned in session metadata, selects
  `ice_transport_policy: relay`, and is rejected unless TURN is configured.
- Restrict relay use with short expirations, connection/bandwidth limits, and
  server-side destination protections. Do not allow arbitrary proxying to
  private/internal networks.
- Support relay-only ICE policy for privacy-sensitive transfers, while making
  clear that TURN relays traffic and has bandwidth cost.
- Add TURN health/capacity metrics and operational alerts before enabling it
  for general use.

**Acceptance:** backend configuration and credential-generation tests pass.
Still required: provision and restrict a TURN service, test authorized,
expired, and unauthorized use against it, validate direct and relay-only
connectivity, and ensure the server is not an unrestricted relay.

## Phase 2 — Backend signaling

**Status: Implemented prototype; integration and product semantics remain.**

Implemented in `backend/internal/signaling` and the transfer HTTP handlers:

- In-memory direct/hybrid sessions, scoped one-use 30-second WebSocket tickets,
  ticket consumption, per-share/session/ticket caps, expiry pruning, and
  reconnect after disconnect.
- WebSocket first-frame ticket authentication; same-origin default policy;
  offer, answer, and ICE relay with role/order/size/rate validation; parent
  capability/share revalidation at connection and for each message.
- Cancellation, connected state, hybrid fallback state, ping/pong, and
  disconnect notifications.
- Recipient-confirmed direct completion persists a metadata-only item and
  counts once; this records an attestation, not a server-verified transfer.
- Race-tested Hub, handler-route permission, capability revalidation, and live
  WebSocket coverage.

The Hub is deliberately process-local. No WebSocket reverse-proxy changes or
deployment have been made. The endpoint must not be enabled with a separate
frontend origin until an explicit origin allowlist is configured.

Remaining:

- Add a shared broker before multiple API instances.
- Finalize and document the versioned message contract, candidate/peer
  readiness behavior, and reconnect semantics.
- Decide whether rate limits need per-IP and candidate-count limits in addition
  to the current per-peer message and payload caps.
- Add explicit WebSocket proxy upgrade configuration and a controlled frontend
  origin policy before deployment.
- Integrate connection status with the eventual transfer coordinator and
  automatic hybrid fallback behavior.

**Acceptance:** remaining proxy/origin, shared-coordination, and transfer
semantics are resolved; tests cover unauthorized and cross-share joins,
expired/revoked transfers, duplicate/out-of-order messages, oversized frames,
disconnect/reconnect, and stale-session cleanup.

## Phase 3 — WebRTC client

**Status: Not started; frontend source is outside the current workspace.**

- Locate or add the separate Next.js frontend repository before implementation.
- Build the browser flow for pairing, `RTCPeerConnection`, signaling, ICE
  selection, and a DataChannel.
- Transfer file chunks with backpressure, bounded memory, progress reporting,
  cancellation, and integrity verification. Handle page suspension and
  temporary disconnects without claiming success prematurely.
- Expose a clear transfer mode and privacy explanation, including that direct
  ICE may reveal network addresses to the peer and relay-only mode uses TURN.
- Keep the existing server upload/download experience as the fallback and
  preserve its authorization and lifecycle rules.

**Acceptance:** browser tests verify successful same-network and remote direct
transfers, relay-only transfers, cancellation, disconnect, reconnect, and file
integrity. Tests must run in supported desktop and mobile browsers.

## Phase 4 — Hybrid route selection and fallback

**Status: Not implemented.** The lifecycle model allows hybrid fallback, but
there is no endpoint that binds a fallback to an upload or drives the server
transfer flow.

- Add a transfer coordinator that chooses direct WebRTC only when both peers
  are online and policy permits it; use server storage for offline recipients,
  unavailable peers, failed ICE negotiation, or explicit server-only choice.
- Represent the selected route and its lifecycle on a transfer session without
  changing the existing share authorization boundary.
- Define fallback checkpoints and idempotency so a partial direct transfer
  cannot produce duplicate or incorrectly completed items.
- On fallback, use the existing resumable upload and download APIs. Only mark a
  transfer complete after the receiver confirms the full content and the
  backend commits the appropriate completion/accounting state.
- Report progress, route changes, cancellation, and terminal failure in a way
  that does not expose access tokens or sensitive ICE details.

**Acceptance:** automated tests cover sender offline, receiver offline,
signaling timeout, ICE failure, TURN fallback, direct interruption, server
upload resume, cancellation during fallback, and exactly-once completion and
download accounting.

## Phase 5 — Multi-instance readiness

**Status: Not started; keep the current single API/worker deployment until the
required coordination is implemented and tested.**

- Replace process-local S3 upload mutation locking with per-upload distributed
  coordination or an equivalent conditional/fencing design. Concurrent writes
  to the same upload must not corrupt chunk manifests or offsets.
- Add shared throttling and short-lived coordination with Valkey for rate-limit
  state, signaling presence, and cross-instance WebSocket fan-out. PostgreSQL
  remains authoritative for durable share/access state.
- Add explicit database-backed claims/leases for cleanup work before running
  multiple workers. Existing conditional/idempotent sweeps are useful, but do
  not provide exclusive work ownership.
- Add recovery/reconciliation behavior and failure-injection tests for
  PostgreSQL/MinIO partial failures, interrupted finalization, and deletion
  retries.
- Verify that signaling tickets and active sessions work when peers connect to
  different API replicas.
- Add multi-replica integration/load tests, per-instance metrics, and alerts for
  signaling failures, TURN usage, stuck transfers, sweep failures, and storage
  errors.

**Acceptance:** two or more API replicas and workers pass concurrent upload,
download, signaling, revocation, and cleanup tests without exceeding quotas,
losing chunks, duplicating completed transfers, or leaving unrecoverable
storage/database divergence.

## Progress log

- 2026-12-08: Added the transfer lifecycle model and focused tests. Targeted
  race tests and vet passed; full `go test -race ./...`, `go vet ./...`, and
  API/worker builds passed. No signaling, TURN, or frontend behavior is
  implemented yet.
- 2026-12-08: Added the single-instance signaling Hub, ticket-authenticated
  WebSocket relay, transfer endpoints, capability revalidation, and focused
  race-tested coverage. `go test -race ./...`, `go vet ./...`, and API/worker
  builds pass. The signaling endpoint is not deployed; TURN, client
  DataChannels, content transfer/accounting, and multi-instance coordination
  remain outstanding.
- 2026-12-08: Added metadata-only direct items, atomic/idempotent recipient
  completion and download accounting, relay-only session metadata, STUN/TURN
  configuration, and authenticated short-lived TURN REST credential endpoints.
  `go test -race ./...`, `go vet ./...`, and API/worker builds pass. TURN
  provisioning, fallback-to-upload binding, frontend DataChannels, and shared
  multi-instance coordination remain outstanding. No live services were
  changed.

## Suggested delivery order

1. Provision and lock down TURN/STUN, then validate direct and relay-only
   connections with temporary credentials.
2. Bind hybrid fallback to resumable uploads, restart failed direct transfers
   from byte zero, and track cancellation and recipient completion.
3. Implement the browser DataChannel client and direct/fallback end-to-end
   tests in the frontend workspace.
4. Configure explicit frontend origins and WebSocket proxying before rollout.
5. Implement shared signaling/upload/throttle/worker coordination and pass
   multi-replica tests before increasing instance counts.

Phases 1–4 can initially run on the current single API instance. Multi-instance
signaling fan-out and shared throttling become mandatory before horizontal
scaling, not prerequisites for a single-instance direct-transfer prototype.
