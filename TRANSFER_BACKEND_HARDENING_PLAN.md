# Clyp Transfer Backend Hardening Plan

**Status:** Implementation in progress; this plan is not a declaration that all
listed work is complete.
**Updated:** 2026-12-08

This plan consolidates the two architecture reviews with the current
implementation. It prioritizes safe recipient admission, correct download
reservation, durable transfer state, complete hybrid fallback, and operational
TURN controls before enabling direct/hybrid transfers broadly.

Fallback startup is bounded by `CLYP_FALLBACK_START_LIFETIME` (default two
minutes). After fallback is declared, the first correlated upload must start
within that deadline; an existing fallback upload remains resumable after it
has been created.

The current implementation status and component boundaries are described in
[TRANSFER_BACKEND_ARCHITECTURE.md](./TRANSFER_BACKEND_ARCHITECTURE.md). The
backend currently has a working server-mediated transfer path and a
single-instance direct-signaling prototype. It does not yet have browser
DataChannel browser delivery and a deployed TURN service remain incomplete.
Transfer sessions, approval state, one-use ticket hashes, hybrid upload
correlation, recipient receipts, and PostgreSQL cross-process notification
fan-out are implemented or partially implemented.

## 1. Decisions to settle before implementation

### 1.1 What does a direct completion represent?

The current implementation creates one metadata-only share item per completed
direct transfer and counts one share download. This matches the earlier
selected behavior, but the item has no server-downloadable bytes. Multiple
recipients can therefore create duplicate, non-downloadable entries in the
share item list.

**Selected:** represent each successful direct delivery as a recipient-scoped
delivery record, not as another reusable share item. Keep share items for
content that the share can actually serve. A delivery record can store transfer
ID, recipient capability ID, declared size/hash, recipient-confirmed status,
timestamps, and route. The server must describe the hash and success as
recipient-attested, never server-verified. This replaces the earlier
metadata-only share-item behavior.

Also define visibility by route:

- **Direct route:** the confirmation/receipt is recipient-scoped; it is not
  content that every share recipient can fetch.
- **Hybrid fallback:** the uploaded server item follows existing share-wide
  item visibility unless product requirements explicitly make it private.

Do not let the representation decision accidentally turn an individual
recipient's direct receipt into a share-wide downloadable item.

### 1.2 What counts against a download limit?

Define a single rule for both delivery routes:

- A server download reserves capacity when the recipient claims a download.
- A direct delivery reserves capacity when an explicitly approved recipient
  binds to the transfer.
- Successful recipient completion commits that reservation once.
- Cancellation, failure, rejection, revocation, and expiry release it.

The shared reservation table covers server download claims and direct
transfers. A recipient request now remains pending without binding or consuming
capacity. Sender approval revalidates the recipient and atomically reserves
capacity, persists recipient binding, and approves the request. The in-memory
Hub is synchronized after commit. Its signaling peers remain process-local, so
this does not make the signaling path multi-instance safe.

### 1.3 What trust does “direct” promise?

WebRTC's DTLS transport encrypts the DataChannel, but the signaling server
relays SDP fingerprints. Without an independent fingerprint check, clients
trust the signaling server to connect them to the intended peer.

**First-release recommendation:** claim server-authenticated peers only. The
backend authorizes the sender and recipient capabilities and relays the
negotiation, but clients trust the signaling service to deliver authentic SDP.
Do not claim protection against a malicious signaling service or verified
human/device identity.

Treat a short authentication string (SAS) derived from DTLS fingerprints as a
later security-reviewed enhancement, not a launch dependency. If added, both
participants must compare/verify it before sending sensitive content, and the
protocol and UX need review for downgrade and mismatch behavior.

Do not describe a recipient-provided SHA-256 as proof of delivery. Both the
declared size and digest are client assertions because the backend never sees
direct bytes.

### 1.4 Approval channel, deadlines, and abuse policy

Use an explicit recipient `POST` to create a pending join request. Notify an
online sender over the authenticated signaling connection with a
`recipient_join_requested` event. If the sender is offline, retain the
time-limited request and expose it through a management-authenticated,
read-only pending-request endpoint. The sender approves or rejects using an
explicit authenticated `POST`. Do not let a `GET` create requests, bind
recipients, or reserve download capacity.

Candidate initial deadlines (make configurable and validate with browser and
load tests):

- Pending sender approval: 2 minutes.
- Negotiation after approval: 90 seconds; ICE candidate traffic alone does not
  extend this deadline.
- Transfer inactivity: 2 minutes without meaningful progress.
- Absolute transfer lifetime: 30 minutes or share expiry, whichever comes
  first. Progress may extend an inactivity deadline but never this hard cap.
- Fallback start: 2 minutes after fallback is requested; the ordinary upload
  lifetime/resume policy applies after upload creation.

Progress must be monotonic, rate-limited, and bounded by declared size. Direct
progress is still client-reported and cannot be treated as proof; only the
server upload offset is objectively observed by the backend. Do not allow
heartbeat or candidate messages to keep a stalled transfer alive indefinitely.
Add a bounded signaling progress event carrying the transfer ID implicitly from
the socket, participant role, and monotonic byte count. For direct transfers,
only recipient-reported received-byte progress should refresh the data-idle
deadline; retain the explicit untrusted-attestation status. For fallback
uploads, use the persisted upload offset instead of client progress messages.

Candidate anti-spam budgets to implement and tune from telemetry:

- At most one outstanding join request per transfer.
- Initial tunable limits: 10 transfer creations per IP/minute and 20 per
  management capability/minute; 5 join requests per IP/minute and 3 per
  recipient capability/minute.
- At most 10 pending approval requests per share (also bounded by the current
  active-session limit), with duplicate pending requests coalesced and a
  bounded number of rejected retries per capability.
- At most 5 unauthenticated WebSocket handshakes concurrently per IP, a small
  pre-auth read limit, and the existing five-second authentication deadline.
- Keep per-share and global concurrency caps, but add fair admission or a
  bounded queue so early clients cannot monopolize all process-wide capacity.

These are starting values, not production limits. Document limits in
configuration and tune them from abuse/load tests. Test the existing
120-signaling-messages-per-minute limit with realistic trickled ICE candidates
before treating that rate as a production value.

## 2. P0 — Make recipient admission explicit and reserve capacity

### Current issue

The recipient ICE `GET` is read-only. Recipients now submit a join request,
which the sender can poll and explicitly approve or reject before a reservation
is created and the capability is bound. Requests are short-lived and capped
per transfer. A bearer capability still identifies its holder, not a verified
human or unique physical device, so approval does not independently establish
peer identity.

### Target flow

1. Recipient submits an explicit `POST` join request using the share-scoped
   recipient capability.
2. The backend exposes pending requests at an authenticated sender polling
   endpoint. Transfer and approval records remain available across API restarts.
3. Sender explicitly approves or rejects before the request deadline.
4. Approval validates sender ownership and current share/session/recipient
   authorization.
5. The backend revalidates the recipient capability, reserves shared delivery
   capacity, persists the approved request and recipient binding in one
   transaction, then synchronizes the Hub.
6. Recipient obtains a one-use ticket. ICE configuration retrieval is
   read-only and requires the already-bound capability.
7. Only the approved recipient can establish signaling or request completion.

Implemented API operations:

- `POST .../join-requests` — recipient asks to join.
- `POST .../join-requests/{requestID}/approve` and `/reject` — sender decides.
- `POST .../recipient-ticket` — approved recipient receives a ticket.
- `GET .../recipient-ice-servers` — read-only after binding.

Sender approval controls who may join but does not independently authenticate
the person behind a bearer link. Add fingerprint/SAS verification if the
security claim requires peer identity beyond capability possession.

### Unified reservation model

Use one durable reservation table/abstraction for server download leases and
direct deliveries. Each reservation has a stable reservation ID, share ID,
recipient capability ID, route, status, expiry, and optional transfer/item/
download-lease correlation. Perform bind-and-reserve under a transaction that
locks the share and transfer records.

The same row represents one logical recipient delivery across route changes.
When hybrid fallback starts, transfer the existing reservation from the direct
attempt to its fallback upload/item/download lease; do not release it and
re-reserve capacity. This prevents a race from losing the slot or charging the
same delivery twice. A racing direct bind and server download claim must see
the same effective capacity. The transaction must account for:

- Completed `DownloadsUsed`.
- All active reservations, regardless of route.
- Any applicable concurrent-download limit.

On direct success or completed server download, commit the reservation and
increment `DownloadsUsed` exactly once. On sender/recipient cancellation,
rejection, failure, share revocation, or expiry, release it. A worker must
release abandoned reservations after their deadline. Expose active,
committed, released, and expired-reservation counts as metrics without labels
containing capability or transfer secrets.

The shared `delivery_reservations` table, migration/backfill, repository
operations, server-claim quota checks, sender-approved direct reservations,
and direct completion commit are implemented. Transfer sessions and join
requests are persisted in PostgreSQL/SQLite. Approval locks the transfer and
share, revalidates the recipient, reserves capacity, stores the binding, and
decides the request atomically. Lifecycle transitions and direct completion
are persisted; startup restores unexpired sessions without tickets or live
peers. Requests expire after two minutes, are idempotent per recipient
capability, and are limited to ten per transfer. Remaining gaps include
multi-instance signaling/ticket coordination, recipient-scoped receipt
persistence, operational reservation metrics, and end-to-end reuse of the row
by hybrid upload/download.

### Acceptance

- Sender receives an explicit approval event or can retrieve pending requests
  through the authenticated read-only endpoint when offline.
- Approval/rejection is explicit, idempotent, and expires at the configured
  deadline; a pending request alone cannot obtain ICE credentials or consume a
  download reservation.
- Two recipients racing for the final allowed download cannot both reserve it.
- A server download claim and direct reservation racing on the same share obey
  the same limit.
- Repeated bind/approve/complete requests are idempotent.
- Rejection, cancellation, revocation, and expiry release the reservation.
- Hybrid fallback transfers the same reservation to the server route without
  double-reserving or double-counting it.
- An ICE configuration `GET` does not mutate transfer or recipient state.
- Direct receipts remain recipient-scoped; fallback server items follow the
  explicitly selected share visibility policy.

## 3. P0 — Stabilize transfer API and lifecycle contracts

### Wire format

Add explicit JSON tags to ticket fields and tests for the actual serialized
responses. The current `Ticket` struct serializes Go field names `Token` and
`ExpiresAt`; change to a stable documented form such as `token` and
`expires_at` before clients depend on it. If any client already uses the
prototype casing, version or explicitly migrate that contract.

Ticket, transfer-creation, and ICE-credential handlers already set
`Cache-Control: no-store`; preserve that behavior and add handler tests so it
cannot regress. Define explicit schemas and error mappings for all transfer
routes, including replacement-ticket behavior, expiry, revocation, WebSocket
close codes, and reconnect with a fresh ticket.

### State model

Use distinct states or events for facts that must not be conflated:

```text
pending
  -> awaiting_sender_approval
  -> recipient_approved / capacity_reserved
  -> signaling
  -> connected
  -> direct_recipient_confirmed

hybrid only:
  signaling/connected
  -> fallback_requested
  -> fallback_upload_created
  -> fallback_uploading
  -> fallback_uploaded
  -> recipient_downloaded
```

Cancellation, rejection, expiry, and failure are terminal outcomes. A direct
route cannot enter fallback. Once a hybrid route has created its server upload,
do not switch it back to direct without a separately designed recovery
protocol. `connected` means transport readiness, not file receipt. A completed
server upload means the server has the file, not that the recipient downloaded
it.

Use distinct deadlines rather than one fixed session TTL:

- **Negotiation deadline:** begins after sender approval; valid candidate
  exchange does not reset it. Extend only on meaningful state progress and
  within a hard maximum.
- **Transfer idle deadline:** refresh on monotonic progress reports, subject to
  rate limits. Direct reports are untrusted client assertions; server upload
  offsets are backend-observed progress.
- **Absolute transfer deadline:** fixed upper bound, capped by share expiry.
- **Fallback-start deadline:** expires and releases the reservation if a
  fallback upload is not created in time.

The candidate defaults in Section 1.4 are starting points, not established
capacity limits. Keep them configurable and tune with real browser transfers.

### Acceptance

- State transitions and terminal/idempotent behavior are table-driven and
  tested.
- Negotiation, inactivity, absolute-lifetime, approval, and fallback-start
  deadlines are independent, progress-aware, and covered by boundary tests.
- Direct and server-mediated accounting semantics are documented separately.
- JSON contract tests cover ticket casing, `no-store`, status/error bodies, and
  expiry/reconnect behavior.

## 4. P0/P1 — Persist minimal transfer state; coordinate replicas deliberately

The Hub remains process-local. A sender on instance A and recipient on
instance B cannot share live room state or receive each other's signaling
messages. Durable transfer, approval, and ticket records are restored or
consumed across restarts, but peers and in-flight message-order state are not.
The per-process limits (1,000 sessions total and 10 per share) are not global
abuse controls.

### Recommended approach

Use the configured PostgreSQL/SQLite store as the authority for the small set
of state that affects authorization, reservations, and completion:

- Transfer ID, share ID, route, lifecycle state, declared metadata, expiry,
  owner capability ID, and approved recipient capability ID are durable.
- Hashed one-use tickets, role, expiry, and consumed state.
- Recipient join/approval state and direct-download reservation.
- Upload correlation and completion record for hybrid fallback.

Do not persist SDP, ICE candidate traffic, file bytes, or plaintext bearer
tokens. Use transactional locking or versioned conditional updates for
recipient binding, ticket consumption, reservation, completion, and
cancellation.

Ticket hashes and upload correlation are now persisted. Use Redis/Valkey only
where it provides an operational benefit, such as
cross-instance WebSocket fan-out and short-lived presence. PostgreSQL remains
the authority for durable sessions, authorization, and the unified reservation
table; ticket consumption will also be durable once implemented. Consider
Postgres `LISTEN/NOTIFY` or transfer-ID routing only after measuring the
operational trade-offs; sticky routing alone does not provide durable state or
reliable revocation propagation.

This is a narrower design than storing all transfer state in a cache, while
still avoiding the requirement that both peers land on the same API instance.
Keep Clyp Local independent of Redis/Valkey.

### Abuse controls

Add transfer-specific per-IP and per-capability creation/join budgets in
addition to the per-share and global caps. Anonymous share creation means
per-share caps alone do not prevent an attacker from filling a process-wide
session limit across many shares. Ensure fair admission and expose aggregate
capacity/rejection metrics.

Also define a short unauthenticated WebSocket deadline, a small pre-auth read
limit, and a per-IP connection cap. The current implementation has a five
second authentication read deadline and message-size limits; add and test the
per-IP connection budget. Test the 120-message-per-minute limit with real
browser ICE candidate patterns before treating that number as a production
limit.

### Acceptance

- Cross-instance ticket consumption and recipient binding are atomic.
- Peers attached to different API instances can signal and receive lifecycle
  status.
- Revocation and share closure stop all instances from accepting the session.
- Restart recovery preserves or safely expires reservations and transfer
  state.
- Load tests prove one share or many cheap shares cannot monopolize all slots.

## 5. P1 — Complete hybrid fallback orchestration

The `fallback` WebSocket message persists fallback state and broadcasts it.
A management-authorized `POST /v1/shares/{id}/transfers/{transferID}/fallback-upload`
starts or resumes the correlated resumable upload and transfers the existing
delivery reservation to the server route. Browser restart behavior and the
separate transfer/upload deadline are still being completed.

### Target behavior

1. Either participant may request fallback when the direct path fails.
   The sender must still be online or return with the source file to start an
   upload; a recipient cannot upload bytes it does not possess. If the sender
   is offline and no server copy exists, report that fallback is unavailable.
2. The backend validates the session is hybrid, active, approved, and not
   already committed to another route.
3. The sender starts a fresh, correlated resumable upload at byte zero. The
   existing delivery reservation is transferred to the fallback route rather
   than released and re-created. After upload creation, the route is
   irrevocably server-mediated; ordinary chunk resumes continue from the
   stored offset.
4. Upload completion records `fallback_uploaded`, not recipient delivery.
5. Recipient download-lease completion records `recipient_downloaded` and
   commits the applicable share accounting exactly once.
6. Cancellation, upload abort, expiry, and browser restart have explicit
   outcomes. Bound the time allowed to start fallback; release the existing
   reservation if that deadline expires. Define a separate inactivity and
   maximum lifetime for a fallback upload.

Keep the transfer-to-upload and transfer-to-item/download correlation durable.
Use idempotent keys so retries cannot create multiple items or count multiple
downloads. If the sender reloads and loses its browser file handle, require
file reselection; do not imply that the backend can recreate local source
bytes.

For large files, define whether the sender computes a full digest before
transfer or uses an incremental hashing strategy during upload/send. Keep the
recipient's final digest verification, but account for the latency and browser
support of the chosen implementation.

### Acceptance

Test signaling timeout, ICE failure, sender suspension, recipient fallback
request, sender returning after reload, zero-byte restart, upload interruption
and resume, cancellation during fallback, expired fallback deadlines, and
exactly-once recipient completion.

## 6. P1 — Operate TURN safely, not just issue credentials

The backend issues time-bounded TURN REST credentials and supports a
relay-only policy. No actual TURN service is provisioned or connectivity-tested.

Before enabling relay mode:

- Require a high-entropy secret (recommend at least 32 random bytes), keep it
  out of source control/logs, and define a rotation plan with safe overlap.
- Configure TURN allocation, connection, bandwidth, and per-credential
  quotas.
- Block loopback, private, link-local, multicast, and other prohibited
  destinations at the TURN service/firewall, not only in the API.
- Configure TLS/UDP/TCP listeners and relay port ranges deliberately.
- Add health/capacity metrics and alerts.
- Validate direct, TURN-relayed, relay-only, expired-credential, and prohibited
  destination behavior against the real service.

The declared file size does not limit actual peer or relay bytes. Enforce
bandwidth and allocation limits at TURN. If application-level end-to-end
encryption becomes a product requirement, decide whether hashes identify
plaintext or ciphertext; a plaintext hash can reveal known-file fingerprints.

Do not claim relay-only privacy or unrestricted-relay protection until those
operational tests pass.

## 7. P1 — Define direct-content safety and retention

Direct content bypasses server upload scanning and server-side content
inspection. The recipient must treat received bytes as a download, not render
untrusted HTML/SVG or other active content on the application origin. Any
preview must use a suitably isolated/sandboxed content origin and explicit
content policy.

Decide whether direct delivery metadata is a share item or a delivery record
as described in Section 1.1. Whichever model is selected:

- Verify share deletion removes direct metadata, reservations, ticket records,
  and delivery records in both PostgreSQL and SQLite.
- Verify expiry/revocation immediately blocks access and that cleanup removes
  retained metadata according to the product retention policy.
- Add conformance tests for deletion and sweeps; do not rely only on object
  storage cleanup tests.

## 8. P2 — Complete integration and release gates

### Tests

- Configure CI with `CLYP_TEST_DATABASE_URL` so PostgreSQL tests actually run;
  keep SQLite conformance enabled as well.
- Add two-engine races for download reservations, approval/binding,
  completion, cancellation, and expiry.
- Add restart and failure-injection tests around database commit, Hub/Redis
  notification, upload finalization, and storage cleanup.
- Run two API instances with clients connected to different replicas.
- Test browser signaling and TURN behavior with representative ICE candidate
  rates; verify actual WSS proxy upgrades and explicit origin allowlists.
- Test Clyp Local concurrency/failure behavior with SQLite and filesystem
  storage.

### Wider product/deployment alignment

- Confirm whether cloud storage is MinIO, another S3-compatible provider such
  as R2/B2, or a configurable adapter choice; record provider-specific
  integration and egress assumptions.
- Record backend-proxied download egress in the cloud cost model.
- Document that the Go upload API is tus-shaped (`Upload-Offset`/`PATCH`) and
  specify which tus semantics it does or does not implement.
- Link the existing capability transport, approval flow, share state machine,
  content-domain, upload-size, and legal/abuse requirements from the broader
  architecture docs.
- Gate broad direct/hybrid rollout behind the product's launch requirements,
  including abuse reporting/takedown handling, legal pages, and content
  isolation where applicable. Keep the prototype disabled or limited until
  those controls are in place.

## 9. Recommended implementation order

1. **Confirm product semantics:** direct item versus recipient-scoped delivery
   record and visibility; server-authenticated first-release trust claim;
   recipient approval channel; unified reservation and download-count rules;
   negotiation, progress, and absolute deadlines.
2. **Fix API contract and admission:** explicit JSON tags, explicit POST
   recipient request/approval/binding, read-only ICE GET, and recipient
   reservation with release/commit behavior.
3. **Persist minimal authoritative state:** PostgreSQL transfer/ticket/
   reservation state, with atomic transitions; add Redis/Valkey fan-out only
   for cross-instance socket delivery/presence.
4. **Finish hybrid orchestration:** bind fallback uploads and recipient
   download completion to the transfer ID with deadlines and idempotency.
5. **Harden abuse/content/turn operations:** fair per-IP/capability budgets,
   pre-auth socket limits, content handling policy, TURN restrictions and
   monitoring.
6. **Run integration gates:** PostgreSQL + SQLite races, multi-instance tests,
   browser/WebRTC/TURN tests, and launch-gate review before rollout.

## 10. Completion criteria

The transfer backend is ready for production consideration only when:

- Recipient binding requires explicit authorization and cannot consume a
  download slot via GET/prefetch.
- Direct and server downloads reserve the same configured share capacity
  atomically; all reservations commit or release exactly once.
- The persisted state survives API restart and works when peers connect to
  different replicas.
- Hybrid fallback creates a correlated upload and reaches a truthful terminal
  state only after the recipient completes the server download.
- Direct delivery is clearly identified as recipient-attested; peer trust and
  content-safety claims match the implementation.
- TURN relay limits, destination restrictions, expiry, health, and connectivity
  have been tested against the deployed service.
- CI exercises both database engines, failure recovery, races, and the
  multi-instance path.
