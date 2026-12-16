# Clyp Implementation Progress

Last updated: 2026-12-16

Legend: `[x]` complete · `[~]` in progress · `[ ]` not started

## Phase 1 — Cloud MVP Foundation

### Backend scaffold

- [x] `backend/` modular-monolith layout from the architecture baseline
- [x] `backend/cmd/clyp` HTTP server with graceful shutdown
- [x] `backend/cmd/worker` separable cleanup worker entry point
- [x] chi router, request IDs, structured request logging
- [x] Baseline security headers on all responses
- [x] `/healthz` liveness endpoint
- [x] Environment configuration with spec default limits
- [x] Human-readable size configuration (`250MB`, `1.5GB`)
- [x] Multi-stage Dockerfile (static binary, distroless runtime)
- [x] `PROGRESS.md` tracker

### Domain foundations

- [x] Opaque ID generation (`shr_`, `itm_`, `upl_`, …)
- [x] Share status model and allowed state transitions
- [x] Capability kinds, permissions, scoped model types
- [x] Capability token generation and SHA-256 token hashing
- [x] Eight-digit numeric code generation with crypto/rand
- [x] HMAC-SHA256 code lookup values with key versions
- [x] Numeric code validation and rotation-aware lookup
- [x] PIN hashing and verification with Argon2id (PHC encoding)
- [x] Share aggregate + item model (activation, expiry, extension invariants)
- [~] Direct/hybrid lifecycle model, single-instance signaling, metadata-only
  direct items, and idempotent recipient-confirmed download accounting
  (no TURN, browser DataChannel, durable signaling, or automatic fallback)
- [x] Capability issuance/persistence service (atomic with share creation)
- [x] Numeric code persistence and sender approval flow
- [x] PIN protection wiring in HTTP access flows
- [x] Rate limiting and progressive delays for codes, PIN attempts, and claims
- [x] Management vs. recipient capability enforcement

### Storage

- [x] `ObjectStorage` contract (resumable writes, completion, abort, resume)
- [x] Filesystem backend for Clyp Local
- [x] Internal-only object keys with path-traversal rejection
- [x] Upload metadata persisted for restart/resume
- [x] Chunk offset and declared-size enforcement
- [x] Atomic finalization into the object area
- [x] Full and range reads, stat, delete
- [x] Filesystem storage unit tests
- [x] Abandoned-upload cleanup integration with worker
- [x] S3-compatible MinIO backend with resumable chunks, range reads, health
  checks, object listing, and local MinIO integration coverage
- [x] Per-upload locking (PostgreSQL advisory locks across API instances in
  cloud mode; in-process lock for local mode)
- [ ] Storage/database reconciliation on partial failures

### Persistence

- [x] SQLite and PostgreSQL schema
- [x] goose migrations for both engines
- [x] sqlc generation configuration validated
- [x] Domain repository interfaces
- [x] PostgreSQL + SQLite implementations
- [x] Shared repository conformance suite
- [x] Capability persistence (token hashes only) and conformance tests
- [x] Upload-session persistence and conformance tests
- [x] Concurrent optimistic-update conformance test
- [x] Access code and approval request persistence and conformance tests
- [x] Download lease persistence and conformance tests
- [ ] Partial-failure and database/storage divergence tests
- [~] Expiration/cleanup queries with safe claiming (sweeps use conditional updates; no lease claiming yet)

### HTTP API

- [x] `POST /v1/shares` create share + management capability
- [x] `GET /v1/shares/{id}` read status
- [x] `POST /v1/shares/{id}/close|revoke|extend`
- [x] `PATCH`/`DELETE` share metadata and deletion semantics
- [x] `GET /v1/shares/{id}/items` accessible-item listing
- [x] Upload session endpoints (tus-compatible Go implementation)
- [x] Inline text and note items (`POST /v1/shares/{id}/items`)
- [x] Upload-scoped management authorization and cross-share hiding
- [x] Download claims, leases, completion
- [x] Streamed content with single-range support and attachment dispositions
- [x] Numeric code and PIN access endpoints
- [x] Sender approval endpoints
- [x] Transfer create/ticket/cancel/completion endpoints and ticket-authenticated
  WebSocket signaling (PostgreSQL broker; live-room hub state is still per process)
- [x] TURN URL/secret configuration, short-lived authenticated REST credentials,
  and relay-only policy (coturn runs in production on UDP/TCP 3478; no automated
  internet-distance connectivity test)
- [~] Request validation and error model (share and upload endpoints covered; broader API pending)
- [x] Management capability middleware and scope checks
- [x] Rate limiting middleware (per-IP budgets and proxy-aware client identity)

### Access and lifecycle

- [x] GET/POST idempotency rules for scanner-safe links
- [x] One-time access and download slot atomic reservations (download slots and the download limit are committed with the lease under the share's row lock)
- [x] Expiration activation on upload completion
- [x] Revocation/expiration deny access immediately (upload and download paths covered)
- [x] Cleanup worker tasks: shares, requests, leases, abandoned uploads, expired codes, orphaned objects, and deletion retries
- [ ] Security event records (no secrets or content)

### Deployment and operations

- [x] Docker Compose for cloud stack (`deploy/cloud/compose.yaml`, with memory and CPU limits)
- [x] Reverse proxy configuration (nginx `clyp.app`; `deploy/nginx/clyp.app.conf`)
- [ ] Embedded static frontend (`go:embed`)
- [ ] Dynamic `/s/{share_id}` static-shell fallback
- [ ] CSP for static export
- [ ] Content isolation domain configuration
- [ ] Abuse reporting and takedown workflows
- [ ] SBOM and signed release artifacts

### Added 2026-12-16

- [x] Shared PostgreSQL rate limiter for cloud mode (`attempt_counters` table,
  in-process fallback during database outage)
- [x] Cross-instance per-upload lock for S3 upload metadata (PostgreSQL advisory
  locks)
- [x] Per-share SHA-256 upload dedupe (upload completion accepts `sha256`;
  identical files in one share share one stored object; frontend sends the hash)
- [x] Health watchdog script and cron on the production host (log-file alerts)
- [x] Container memory and CPU limits on the production host
- [x] Production Compose, nginx config, and watchdog script tracked under `deploy/`

## Next up

1. Implement automatic hybrid fallback, binding it to resumable uploads and
   restarting at offset zero after a failed direct attempt.
2. Provision and restrict STUN/TURN; test direct and relay-only connectivity
   and confirm the TURN service cannot be used as an unrestricted relay.
3. Implement the browser DataChannel client and end-to-end direct/fallback
   tests in the separate frontend workspace.
4. Implement automatic hybrid fallback, binding transfers to resumable uploads
   and preserving cancellation/completion status across routes.
5. Add shared signaling coordination, per-upload locking, shared throttling
   (Valkey), worker claims/leases, and storage/database reconciliation before
   horizontal scaling.
6. Configure explicit frontend origin and reverse-proxy WebSocket support
   before deployment; then handle frontend static hosting and `/s/{id}`.

The transfer lifecycle model is in `backend/internal/transfers/session.go`; the
signaling hub is in `backend/internal/signaling` and uses a PostgreSQL broker in
cloud mode. Live rooms (`backend/internal/rooms`) keep room state in one API
process, so the cloud deployment runs one API replica for now. The earlier
full-suite validation predates signaling; current validation is recorded below
after the latest changes.

## Decisions and notes

- Module path: `clyp.app/backend`.
- Default deployment mode is `local` for zero-dependency development; cloud
  requires `CLYP_DATABASE_URL`, `CLYP_CODE_HMAC_KEY`, and configured S3 storage.
- SQLite uses the pure-Go `modernc.org/sqlite` driver so Clyp Local remains a
  single static binary.
- Database migrations and queries stay split per engine; do not force identical
  SQL or locking strategies.
- SQLite runs with a single pooled connection (single-writer model). Concurrency
  invariants use conditional updates on `version`, not row locks.
- PostgreSQL conformance tests require `CLYP_TEST_DATABASE_URL` and create an
  isolated schema per subtest; they skip cleanly when the variable is unset.
- Cloud mode defaults to S3-compatible storage. Set `CLYP_S3_ENDPOINT`,
  `CLYP_S3_BUCKET`, `CLYP_S3_ACCESS_KEY`, and `CLYP_S3_SECRET_KEY`; buckets are
  provisioned externally and must permit bucket listing/location, object
  read/write/delete, and multipart writes. The MinIO adapter keeps the
  multipart upload and its manifests under `.__clyp-internal/`.
- A combined `backend/internal/db.Repository` composes domain repositories so share
  creation and capability issuance commit in one transaction.
- Capabilities persist only a SHA-256 token hash. Plaintext management tokens
  are returned once from `POST /v1/shares` and never logged.
- Management routes require `Authorization: Bearer <management token>`. The
  middleware resolves the capability, checks the required permission, and hides
  shares whose id does not match the authenticated capability.
- Sensitive responses set `Cache-Control: no-store`; unauthorized responses add
  `WWW-Authenticate: Bearer`.
- `PATCH /v1/shares/{id}` changes the selected lifetime only before activation;
  active shares use the explicit extend action so the hard maximum stays
  authoritative. Unknown or empty patch bodies are rejected.
- `DELETE /v1/shares/{id}` moves the share to `DELETED` immediately, then deletes
  uploads/items metadata and attempts physical object cleanup. Object cleanup
  runs before row deletion so a failed pass can be retried while storage keys
  remain recorded. The metadata transaction removes every row belonging to the
  share: download leases, uploads, items, approval requests, access codes and
  capabilities. Only the `DELETED` share row is kept, so a repeat call is a no-op
  at the service level and a token minted for a deleted share stops
authenticating.
- `GET /v1/shares/{id}/items` requires an accessible share and returns metadata
  only; terminal or expired shares return `410 content_unavailable`.
- `WriteChunk` returns the advanced upload handle. This refines the conceptual
  interface so callers cannot drift from the persisted upload offset.
- Resumable uploads are implemented as Go endpoints with tus-shaped semantics
  (`Upload-Offset` header and `PATCH` chunks) rather than adopting `tusd`, so
  Clyp authorization, quota, lifecycle, and storage rules stay authoritative.
  Deferred length is rejected; declared size is mandatory.
- Upload sessions persist their own lifecycle (`IN_PROGRESS`, `COMPLETED`,
  `ABORTED`) and a generated storage key. Completion writes the inner item,
  marks the upload completed, and activates the share in one transaction.
- A share activates on its first completed upload. Its selected lifetime is
  stored on the share at creation and applied at activation. A later explicit
  "finish setup" signal could refine multi-file activation semantics.
- Completion retries share-version conflicts so two uploads finishing at the
  same time can both become items instead of one losing its finalized object.
- Filesystem chunk failures truncate the data file back to the persisted offset
  so a short or interrupted chunk can be retried at the same `Upload-Offset`.
- Upload quotas, upload slots, and download slots are reserved inside a
  transaction that locks the share row, so racing creates serialize instead of
  overshooting. SQLite relies on its single-writer pool rather than row locks;
  PostgreSQL uses `SELECT … FOR UPDATE`.
- A reserved upload counts against the share's file count and size quota from
  creation, not completion, so an abandoned upload holds capacity until it is
  aborted or swept by the cleanup worker.
- Filesystem layout: `<data>/objects/<key>` for finalized objects and
  `<data>/uploads/<upload-id>/` for in-progress uploads. Finalization is an
  atomic rename within the same filesystem.
- Upload writes are currently serialized per storage instance; per-upload
  locking is a follow-up before load testing.
- Code HMAC keys and PIN parameters are implemented as injectable primitives but
  are not yet wired into configuration or HTTP access flows.

## Verification

- After the signaling prototype was added: `cd backend && go test -race ./...`,
  `go vet ./...`, and `go build ./cmd/clyp ./cmd/worker` pass. PostgreSQL-specific
  conformance is gated by `CLYP_TEST_DATABASE_URL`.
- Signaling tests cover one-use/scoped and expiring tickets, role checks,
  capacity, duplicate and out-of-order negotiation, hybrid fallback, direct
  fallback rejection, reconnects, capability revalidation, same-origin
  enforcement, and real WebSocket offer/answer/status exchange.
- Signaling is not deployed. No running containers, ports, Nginx config, or
  production services were changed for this implementation.
- Direct-completion implementation validation: `cd backend && go test ./...`,
  `go vet ./...`, and `go build ./cmd/clyp ./cmd/worker` pass. The PostgreSQL conformance
  package skips unless `CLYP_TEST_DATABASE_URL` is set.
- Direct completion and TURN credential issuance validation: full
  `cd backend && go test -race ./...`, `go vet ./...`, and API/worker builds pass. PostgreSQL
  integration coverage remains conditional on `CLYP_TEST_DATABASE_URL`; no
  running containers, ports, reverse proxy, or server services were changed.
- `cd backend && go vet ./...` passes.
- `cd backend && go test -race ./...` passes.
- Repository conformance now covers access codes, approval requests, and
  download leases on both engines (PostgreSQL still gated on
  `CLYP_TEST_DATABASE_URL`).
- Throttling is covered at three levels: limiter windows and progressive
  delays, per-IP middleware behavior, and an end-to-end `429` with
  `Retry-After` on `/v1/access/resolve`.
- Text sharing is covered at three levels: service tests for activation, quotas,
  and invalid input; handler tests for the response shape and error mapping;
  and an end-to-end flow that creates a text item, lists it, claims access, and
  downloads it as an attachment.
- SQLite migrations apply idempotently and the shared conformance suite passes,
  including capability and upload persistence plus foreign-key enforcement.
- PostgreSQL conformance is gated on `CLYP_TEST_DATABASE_URL`. It passes against
  a local PostgreSQL 17 container (`postgres:17-alpine`), and the `-race` suite
  was run with the variable set so both engines were exercised.
- The server was also run in `cloud` mode against PostgreSQL and exercised end to
  end over HTTP: share creation, resumable upload, upload completion, text item,
  PIN + approval access, recipient claim, full and ranged downloads, restart
  persistence, throttling, deletion, revoke, abort, and cross-share hiding.
  Racing creates were measured on PostgreSQL with 8 parallel requests against
  limits of 2: exactly 2 uploads and exactly 2 download leases were granted.
- Smoke test: `/healthz` returns `200`; `POST /v1/shares` returns `201` with a
  share id and one-time management token; an over-maximum lifetime returns
  `400`. Management routes return `401` without a token, `404` for a share the
  capability does not own, and `409` for lifecycle actions that the current
  state does not allow. Request logs contain no tokens or content.
- Upload smoke test: create an upload, write a chunk with `Upload-Offset`,
  resume/read metadata, complete it into an item, and observe the share become
  `ACTIVE`; abort a second upload and confirm `409 upload_aborted` on reuse;
  cross-share upload access returns `404`. Responses carry
  `Cache-Control: no-store`; tokens and content stay out of logs.
- Metadata/deletion smoke test: patch a pending share's lifetime, upload and
  list its item, confirm patching an active share conflicts, delete the share,
  and observe `410 content_unavailable` for items while repeated deletion stays
  idempotent and finalized objects are removed. Tokens and content stay out of
  logs.

## Change log

- 2026-12-16 — Production hardening. Cloud mode now shares rate-limit counters
  across API instances through PostgreSQL (`attempt_counters` table), with an
  in-process fallback if the database is unreachable. S3 upload metadata
  changes take a per-upload PostgreSQL advisory lock so multiple instances do
  not overwrite each other's parts. Upload completion accepts an optional
  SHA-256; when the same share already holds a file item with that hash and
  size, the new item reuses the stored object and the duplicate object is
  removed (dedupe is per share only; deleting one duplicate keeps the object
  for the other). The frontend hashes files before completing an upload.
  Production runs memory and CPU limits per container, and a cron watchdog
  checks public and local health, new 5xx responses, and worker sweep health,
  writing alerts to `~/backups/clyp-alerts.log`.
- 2026-12-15 — Signed S3 downloads now go through the app domain at `/s3/`.
  The API proxies `GET` and `HEAD` to the S3 endpoint and restores the storage
  `Host` header, so the signature still checks. Path-style bucket addressing is
  enabled. MinIO can stay internal with no public address, TLS certificate, or
  CORS rule.
- 2026-12-15 — A correct PIN on an active room now approves the guest without
  sender action. Inactive rooms still wait for sender approval.
- 2026-12-15 — The options button moved back into the send pill, left of Send.
- 2026-12-14 — S3 uploads now stream straight into a multipart upload. A chunk
  that starts on a part boundary and fills whole 16 MiB parts becomes one S3
  part, so completing an upload only commits the part list and moves no data.
  Chunks with other boundaries are kept as small fragment objects and joined
  into their part at completion. Completion lists and checks the parts before
  it commits. Added a benchmark for upload, finalize, and download on both the
  filesystem and S3 backends.
- 2026-12-14 — S3 downloads can redirect to a signed bucket URL, so file bytes
  do not pass through the API twice. `GET /v1/downloads/{id}` answers `302`
  when the backend signs URLs, and the filesystem backend keeps streaming the
  bytes itself. `CLYP_S3_PRESIGN_DOWNLOADS` turns it off for buckets a browser
  cannot reach.
- 2026-12-08 — Added the S3-compatible storage adapter for MinIO. Cloud mode now
  selects it by default and requires explicit bucket credentials; local mode
  keeps filesystem storage. Resumable chunks and manifests persist in the
  bucket, final objects stream through S3 multipart upload as needed, and range
  reads, listing, health checks, abort, and cleanup are covered by a MinIO
  integration test.
- 2026-12-08 — Text sharing: `POST /v1/shares/{id}/items` stores inline text or
  notes as an item. Text is admitted like an upload — it draws on the share's
  file count and size quota, activates a pending share on its first item, and
  lists and downloads beside file items — by sharing the upload service's quota
  and activation path. Upload quotas now also count text items. Added service,
  handler, and end-to-end tests.
- 2026-12-08 — Atomic capacity reservations: upload creation re-checks the
  share's file count, concurrent-upload count, and size quota inside a
  transaction that locks the share row, and download claims reserve their slot
  and download-limit check the same way, so racing creates cannot overshoot.
  Added concurrency tests that fail against the previous read-then-write
  ordering.
- 2026-12-08 — Throttling review: the limiter caps penalties with an explicit
  overflow guard instead of a fixed doubling bound and names how long failure
  streaks are retained, the access service owns a default limiter so no path
  branches on a missing one, and `NewThrottle` rejects a nil limiter at
  construction. Added tests for penalty saturation and pruning of idle streaks.
- 2026-12-08 — Access throttling: an in-process attempt limiter with fixed
  windows and progressive delays, per-IP middleware for code resolution,
  approval requests, and claims, a shared per-code, per-client budget across
  those entry points, and PIN backoff keyed by code and client. `CLYP_RATE_LIMIT_TRUST_PROXY`
  gates forwarded-header client identity. Added limiter, middleware, handler,
  and end-to-end tests.
- 2026-12-08 — Access and download modules: numeric code issuance with HMAC key
  versions, read-only code resolution, sender approval requests, PIN-gated
  claims, and recipient capability issuance; download claims, lease-scoped
  streaming with single-range support, completion with download accounting, and
  release. Added PostgreSQL adapters for access and download persistence,
  conformance coverage for both engines, an end-to-end HTTP test, PIN
  configuration through `PATCH /v1/shares/{id}`, and a cleanup worker that
  expires shares, cancels stalled uploads, and retires expired requests and
  leases.
- 2026-12-08 — Backend scaffold created.
- 2026-12-08 — Domain primitives implemented: IDs, lifecycle statuses,
  capability tokens, HMAC numeric codes with key rotation, and Argon2id PIN
  hashing, all with tests.
- 2026-12-08 — Filesystem storage implemented: resumable uploads with persisted
  metadata, offset/size enforcement, atomic completion, abort/resume, full and
  range reads, stat, delete, traversal protection, and tests.
- 2026-12-08 — Persistence implemented: share aggregate and item model,
  repository contracts with transactions, SQLite/PostgreSQL goose migrations,
  sqlc query generation, both repository adapters, and a shared conformance
  suite with optimistic-concurrency coverage. SQLite suite passes; PostgreSQL
  suite runs when `CLYP_TEST_DATABASE_URL` is set.
- 2026-12-08 — Capability persistence and atomic share creation: capability
  schema/repositories (token hashes only), share service issuing the management
  capability in the same transaction, and `POST /v1/shares`. Server startup now
  opens SQLite (local) or PostgreSQL (cloud), applies migrations, and mounts the
  creation endpoint.
- 2026-12-08 — Management authentication and share lifecycle endpoints: bearer
  management-token middleware with permission and share-scope checks, plus
  `GET /v1/shares/{id}` and `POST /v1/shares/{id}/close|revoke|extend` backed by
  optimistic-version updates. Added middleware, service, and handler tests.
- 2026-12-08 — Resumable upload sessions: upload persistence and conformance
  tests, upload service enforcing share state, deadlines, quotas, and chunk
  offsets, and tus-shaped HTTP endpoints for create/read/write/complete/abort.
  Completion creates the item, marks the upload completed, and activates the
  share with a stored lifetime in one transaction; upload routes re-authenticate
  and hide cross-share ids. Fixed filesystem short-chunk rollback and added
  upload middleware, handler, service, and smoke coverage.
- 2026-12-08 — Cleanup worker completion: the sweeps now also abort abandoned
  in-progress uploads (releasing the quota they hold from creation), delete
  expired access codes, retry deletions whose purge did not finish, and remove
  finalized objects no upload session references. Storage aborts run before the
  row is marked so a failed attempt retries, deletions run through the shares
  service, and object reconciliation is skipped for backends that cannot list
  objects. Added per-sweep tests, shared conformance coverage for the new
  lookups, and worker wiring with the new stats.
- 2026-12-08 — Deletion purges access artifacts: `DELETE /v1/shares/{id}` now
  removes the share's download leases, approval requests, access codes and
  capabilities in the same transaction as uploads and items, so no rows for the
  share survive except the `DELETED` share record. Previously those rows were
  left behind forever, because a `DELETED` share never matches the expiry sweep.
  Added a service test asserting no rows remain and conformance coverage for
  `DeleteCodesByShare`.
- 2026-12-08 — Share metadata and deletion: `PATCH /v1/shares/{id}` updates the
  requested lifetime before activation, `DELETE /v1/shares/{id}` revokes/cancels
  and marks the share `DELETED` before removing item/upload metadata and
  finalized objects, and `GET /v1/shares/{id}/items` lists accessible items.
  Added service, handler, route-permission, and smoke coverage; deletion is
  idempotent and item listing returns `410` for inaccessible shares.
