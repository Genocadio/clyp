# Clyp Frontend Plan

**Status:** Planning specification; Phase 0 is open\
**Product:** Clyp Cloud and Clyp Local\
**Frontend target:** Responsive, accountless Next.js static export
**Updated:** 2026-12-09

## 1. Purpose

Plan a small, clear browser application that fully exposes the supported Clyp
backend without making the interface feel like an administration console.
Users should be able to create a share, upload or write content, pass access to
someone else, and manage its lifetime. Recipients should be able to enter a
code or open a link, understand any access requirements, and retrieve content.

The interface should be minimal, responsive, keyboard-operable, accessible,
and honest about what the backend can and cannot do. It should not imply that
direct peer-to-peer or automatic hybrid transfer is production-ready.

This is a plan, not an implementation. There is no frontend source in the
current workspace. The backend describes the frontend as a separate Next.js
static export; confirm the frontend repository and hosting location before
starting implementation.

## 2. Product and design principles

- **One primary action per screen.** Keep the first view focused on creating a
  share or receiving one.
- **Quiet visual design.** Use restrained color, generous spacing, readable
  type, clear grouping, and minimal decoration. Avoid dashboards, dense tables,
  and ornamental animation.
- **Progressive disclosure.** Put common choices first. Place PIN, expiry,
  approval, limits, and advanced transfer settings in a clearly labelled
  optional section.
- **Explain consequences.** Show when content becomes available, when it
  expires, what a PIN or approval request does, and whether bytes are stored on
  the server or intended to travel peer-to-peer.
- **Accessible by default.** Target WCAG 2.2 AA; test with keyboard, screen
  readers, zoom, reduced motion, and touch.
- **No account assumption.** A capability is the user's authority. Treat
  management and recipient tokens like secrets, not as ordinary preferences.
- **Backend is authoritative.** The server enforces permission, expiry, quotas,
  and lifecycle. Frontend checks improve feedback but never replace server
  validation.
- **Graceful network behavior.** Preserve resumable-upload progress where
  possible, make retry states explicit, and never report success until the
  backend confirms it.

## 3. Information architecture

Keep the top-level navigation short:

1. **Create** — add files or text and configure a share.
2. **Receive** — enter a numeric access code or open a share link.
3. **Manage** — open a share using its management link/capability.

Suggested routes:

| Route | Purpose |
|---|---|
| `/` | Simple create/receive entry point. |
| `/create` | Share composer and upload progress. |
| `/s/{shareId}` | Recipient-facing share status, access, and item list. |
| `/receive` | Numeric-code entry and access/approval flow. |
| `/manage` | Management-capability entry when it is not already held in memory. |
| `/manage/{shareId}` | Share status, access options, expiry, and lifecycle controls. |
| `/privacy` | Plain-language explanation of server storage, direct-transfer status, and retention. |
| `/help` | Short operational guidance and supported-browser notes. |

Do not put bearer tokens in route paths, query strings, QR payloads, or browser
history. A share ID or opaque public link may identify a share, but access
authorization must still use the backend capability flow.

A share QR contains only the HTTPS recipient-facing share reference, not a
management capability, recipient capability, PIN, or one-use transfer ticket.
The sender screen also reserves a six-digit code before choosing a delivery
mode. Its QR links to the receive screen with that code; the sender accepts a
receiver's request before a live room is activated. For upload-link mode, the
same reserved code is bound as the share's access code. Codes are unique while
reserved or active and become reusable after their reservation or access code
expires or is closed. Neither QR may contain a management secret.

The backend's dynamic `/s/{share_id}` static-shell fallback is not yet listed as
implemented in [PROGRESS.md](./PROGRESS.md). Until it is available, the static
host must rewrite these paths to the exported application shell and be tested
for direct navigation and refresh.

## 4. Core user journeys

### 4.1 Create and share content

1. Choose one or more files, or choose text/note.
2. Show name, size, and removal controls before upload.
3. Optionally select expiry and PIN; explain that metadata edits are only
   available before the share is activated.
4. Create the share with `POST /v1/shares` when the user chooses the link flow
   by holding Send. The management capability is returned once and kept in
   memory. Start uploading selected files immediately; do not gate upload on
   recovery export.
5. Upload files through resumable sessions, or create text items. Show each
   item's progress and its own retry/error state, and allow more files to be
   added without leaving the upload screen.
6. Confirm completion only after the backend completes the upload/item. Allow
   individual saved items to be deleted.
7. Keep the recipient link, QR code, and numeric access code in a minimized
   share panel at the bottom of the upload screen. Never display a code as
   though it were a permanent credential; show its expiry. A pairing QR may
   encode the short-lived numeric join code, but never the management key.
8. Show the share's remaining lifetime beside the upload heading, updating it
   as the deadline approaches.

Direct-send mode activates the room when the sender chooses Send, then waits
for a receiver to pair and for the sender to approve that request before
transferring files. The sender may add more files while the room remains paired.
After a successful direct transfer, offer an explicit conversion action that
uploads the sender's local files into a share link; show its lifetime and PIN
options, end the direct room, and retain local copies until the share uploads
complete.

#### Activation and partial success

- A new share starts pending. Its selected lifetime begins when the first text
  item or file upload completes; that first completion activates the share.
- Configure PIN and lifetime before starting content uploads. Once activated,
  the backend rejects those metadata changes.
- Treat every file as an independent upload. If some complete and others fail,
  retain successful items, and offer resume/retry or abort for unfinished
  uploads. Do not roll back completed files because another file failed.
- Aborting an unfinished upload and deleting an individual completed item are
  supported. Deleting an item removes only that item; whole-share deletion
  remains a separate action in Manage.
- A share with no completed items remains pending and is bounded by the
  backend's upload window. Show that deadline and let users restart or delete
  the pending share.

#### Capability and upload recovery

- Do not gate uploads on saving recovery data. After creating a link, begin
  uploading selected files immediately and keep the upload screen open so users
  can add or delete items.
- Keep the active management capability in tab-scoped `sessionStorage` so a
  refresh can reattach to this session. Clear it when the sender ends the
  session; it is scoped to the current tab and is not encrypted from same-origin
  scripts. Never store file bytes in `sessionStorage`.
- For direct rooms, store selected and received file contents in IndexedDB so
  the room can reattach with its files after refresh. Clear them when the
  session ends and expire abandoned room files after the room's 20-minute
  lifetime. Show storage/quota errors and do not claim persistence if a write
  fails.
- While a sender or recipient session is active, hide the global menu and the
  Send/Receive switcher to reserve the screen for the session. Provide an
  explicit End session action; ending a sender share requires confirmation and
  deletes the share and its uploaded items.
- Offer a small, optional **Download recovery file** action on the upload
  screen. It contains the share ID, management capability, management-key
  expiry, and integrity checksum. Never display the capability or share ID as
  copyable values in the creation flow, and never upload the recovery file to
  Clyp.
- Do not persist the capability in `localStorage`, IndexedDB, cookies, URLs, or
  browser history. Tab-scoped `sessionStorage` is the active-session exception;
  it is cleared by End session or when the browser ends that tab session. A
  `.cls` recovery file remains optional and is required to restore the session
  in a later tab.
  Importing it while the share is still accepting uploads returns to the
  upload screen and restores saved item metadata and resumable uploads.
  Expired or otherwise inactive shares open in Manage instead.
- Resuming an unfinished upload still requires selecting the original file.
  Filename and size are preliminary checks, not proof of file identity.
- After browser state is lost, import the saved `.cls` recovery file to restore
  management access. Reselect the original file to resume an unfinished upload;
  filename, size, and last-modified time are preliminary checks, not proof of
  file identity. Do not silently persist the capability in browser storage.
- The current backend does not verify a client fingerprint for ordinary file
  uploads. Add an expected-digest contract and independent server-side content
  verification before describing the upload as integrity-verified. Until that
  exists, file metadata checks cannot guarantee file identity or prove that
  the server stored the correct bytes.
- Fetch the upload's authoritative offset from the backend and verify the
  selected file before resuming; never trust a locally cached offset. Do not
  assume a browser file handle survives a restart.
- If the recovery file is lost or invalid, the API has no capability-recovery
  endpoint. The management-authenticated upload list can restore server-side
  upload metadata after a valid recovery import, but resuming still requires
  selecting the original file. Explain that an inaccessible share remains
  until its server-side expiry/cleanup; do not imply that Clyp or support staff
  can retrieve its key or delete it on the user's behalf.

### 4.2 Receive a share

1. A recipient opens a share link or enters a numeric code.
2. Resolve a code using `POST /v1/access/resolve`; this is read-only and can
   safely support previews without consuming access.
3. Ask for a PIN only when `requires_pin` is true.
4. If approval is required, submit `POST /v1/access/requests`, explain that the
   sender must approve, and show the request expiry. The current API cannot
   list requests for the sender or report a later decision to the recipient;
   do not simulate an in-app approval status or poll claims aggressively.
5. Claim access with `POST /v1/access/claim` after required approval/PIN steps.
   Keep the returned recipient capability private and use it only in the
   `Authorization: Bearer` header.
6. List available items. For server-stored files, claim a download, stream the
   `download_url`, and complete or release the lease according to the outcome.
   Text items should be rendered as text, not executable HTML.
7. Explain when an item is a metadata-only direct receipt. Do not present it as
   a downloadable server-stored file.

**Backend contract gate:** the recipient journey above is the target, but it
cannot be completed with the current route set. `GET /v1/shares/{id}/items` is
currently mounted behind management authorization, and there is no
recipient-authenticated item-list route. Access-code approval also has no
sender-side list endpoint for discovering pending request IDs and no
recipient-side status endpoint for checking a request decision. Add and test
those recipient/management routes before claiming the complete code-to-download
journey is implemented. Until then, the UI must not imply that recipients can
browse items or observe an approval decision through the API.

The proposed access-request API should not treat a request ID as a credential.
One option is a short-lived, read-only request-status capability returned to
the requester, scoped to that request and expiring no later than the request;
the sender list endpoint must be authorized by the share's management
capability. Define safe re-issuance of the status capability if the recipient
repeats an open request after refresh; a request ID alone must never expose
private status. Define throttling and avoid exposing PIN, code, or other
requests. Polling can use bounded backoff; WebSocket notifications are a later
optimization, not a prerequisite for correct status.

Recipient capabilities expire and are not recoverable from the backend. On
refresh or expiry, return the user to the original link/code flow only if the
code is still valid and its claim policy permits it; otherwise ask the sender
for a new code. If an approval was consumed but a claim response was lost, the
recipient may need to request and receive approval again. Do not automatically
persist recipient capabilities.

### 4.3 Manage a share

Show a compact summary: status, expiry, items, access method, and relevant
limits. Provide only actions allowed by the current state and management
capability:

- View share and item metadata.
- Update pre-activation settings, including a PIN.
- Close, revoke, extend, or permanently delete the share.
- Issue and display a numeric access code.
- Approve/reject access requests only after the backend adds a way to list them;
  today the sender endpoints require a request ID that the frontend cannot
  discover.
- Review transfer join requests only when the direct-transfer feature is
  enabled.

Destructive actions need a clear confirmation that names the effect, especially
that delete removes the share content and cannot be undone. Distinguish closing
(ending upload access) from revoking and deleting.

### 4.4 Direct/hybrid transfer — gated capability

The backend allocates a six-digit sender code before a transfer is selected.
Receivers enter or scan that code on `/receive`; the sender sees a pending
request and must accept before the live room is activated. Direct-send uses
that reservation as its room code. Upload-link mode binds the same reserved
code to the share. Active group rooms retain participant approval, rejoin
approval, one-use WebSocket tickets, and targeted peer signaling. The frontend
forms a peer mesh and sends chunked files through WebRTC DataChannels with
backpressure and SHA-256 verification. Reservations, rooms, and code occupancy
for direct transfers are process-local; room signaling is not yet shared
across API instances. TURN provisioning, automatic server fallback, and browser
end-to-end testing across different networks are also outstanding.

When a sender configures a PIN, the backend stores only its Argon2id hash.
Recipients must provide it before creating a room join request; upload-link
recipients use the existing PIN-protected claim flow. An already authorized
participant rejoining with their participant capability still needs sender
approval, but does not re-enter the PIN.

Therefore:

- Treat direct rooms as a single-process capability until room state and
  signaling are coordinated across API instances.
- Do not claim cross-network reliability until TURN is provisioned and tested.
- Do not claim a transfer is complete based only on signaling or a
  recipient-attested hash; the current browser verifies the received file hash
  and acknowledges completion to the sender.
- Preserve the server-mediated upload/download route as the usable baseline.
- Before production rollout, finish shared room coordination, WebSocket
  upgrade/origin validation at the deployment proxy, TURN provisioning and
  restrictions, interrupted-transfer recovery, automatic fallback, and
  multi-browser end-to-end tests.

See [TRANSFER_BACKEND_ARCHITECTURE.md](./TRANSFER_BACKEND_ARCHITECTURE.md) and
[TRANSFER_BACKEND_HARDENING_PLAN.md](./TRANSFER_BACKEND_HARDENING_PLAN.md) for
the current backend boundary.

### 4.5 Cloud and Local deployment behavior

Use one static frontend build with a small, non-secret runtime configuration
served by the deployment. Do not select the backend by probing arbitrary LAN
addresses or by trusting a query-string override.

Default to **same-origin hosting**:

- Serve the app shell and static assets at the deployment's web root.
- Route API requests to the configured same-origin API base. For the current
  Cloud route this is `/clyp`; Clyp Local's default API base is the web root
  (`""`).
- Do not serve the frontend itself under `/clyp`, because that prefix is
  currently reserved for the Cloud API proxy.
- Keep static asset paths and API base paths separate, and test direct route
  navigation/refresh for `/s/{shareId}` and `/manage/{shareId}`.
- Use a separate frontend/API origin only if deployment requires it and the
  backend's CORS and origin allowlists have been explicitly configured.

Example deployment configuration (no credentials or user data):

```json
{ "schemaVersion": 1, "deployment": "cloud", "apiBasePath": "/clyp" }
```

```json
{ "schemaVersion": 1, "deployment": "local", "apiBasePath": "" }
```

Load configuration from a same-origin JSON file with strict schema validation.
Require a known `schemaVersion`, allowed `deployment`, and a relative
same-origin `apiBasePath`; optionally include explicitly named feature flags.
Reject unknown versions, absolute/untrusted API origins, and invalid paths
before making requests. On failure, show a deployment-configuration error and
do not guess a backend or silently switch Cloud/Local. Cache this file as
`no-store` or `no-cache` with revalidation, never with long-lived immutable
asset caching. A deployment can build the same static artifacts and provide
different safe configuration and feature gates at runtime.

Separate static routing from API routing:

- `/clyp/v1/*`, `/clyp/healthz`, and `/clyp/readyz` go to the Cloud backend.
  Unknown `/clyp/v1/*` paths must return an API error (preferably structured
  JSON), never the frontend HTML shell.
- Static app routes including `/s/{shareId}` and `/manage/{shareId}` resolve
  directly to the exported app shell, including on refresh.
- Fingerprinted static assets may use immutable caching. The HTML shell and
  runtime configuration must be revalidated so deployments do not combine
  stale app code with new configuration.
- Keep API errors, API proxy failures, and frontend route fallbacks
  distinguishable in logs and user-safe diagnostics; never disguise an API 404
  as a successful HTML response.

**Cloud:** use the HTTPS deployment hostname, API prefix, and managed static
hosting/reverse proxy. Cloud remains dependent on Internet reachability and
the configured database/object-storage services.

**Local:** the administrator provides or configures the LAN URL/hostname and
serves both the static app and API from that host. Do not promise automatic
device discovery or probe the LAN; the browser is not allowed to enumerate
arbitrary local devices. Explain that Clyp Local requires the local server and
LAN to be reachable, but does not require the Cloud service or Internet. Use a
trusted HTTPS origin (or localhost during development) for secure browser
features; provide clear onboarding if the Local certificate is not trusted.

In both modes, verify `/healthz` for process availability and `/readyz` for
service readiness as part of connection diagnostics. These checks are
diagnostic only and must not expose internal dependency details to other users.

## 5. Frontend code organization

Use the existing Next.js static-export direction. Keep the UI and backend
contract separated so flows can be tested without coupling components to
`fetch` details.

Suggested structure:

```text
frontend/
  app/                       Routes, layouts, metadata, static-shell pages
  features/
    shares/                  Create, status, settings, lifecycle
    uploads/                 File selection, resumable transfer, progress
    items/                   Text items, item list, download actions
    access/                  Code resolution, PIN, approval, claim
    management/              Capability entry, access requests, share actions
    transfers/               Gated WebRTC/signaling experience
  components/
    ui/                      Buttons, fields, dialogs, status, progress
    layout/                  Header, content frame, footer
  lib/
    api/                     Typed API client and endpoint functions
    auth/                    In-memory capability context and redaction helpers
    config/                  API base URL and feature configuration
    errors/                  API error parsing and user-safe messages
    validation/               Client-side form validation
  styles/                    Tokens, global styles, responsive rules
  tests/
    unit/
    integration/
    browser/
```

Keep the initial app as a modular frontend, not a collection of separately
deployed services. Use serverless/static-compatible code only; the exported
frontend must not depend on Next.js server actions, runtime API routes, or
server-side sessions.

### API client rules

- Centralize URL construction, request IDs (if provided by the client), JSON
  decoding, and structured `{ error: { code, message } }` parsing.
- Add `Authorization: Bearer <capability>` only for the endpoint that needs
  that capability. Do not attach a management token globally to public
  recipient/code requests.
- Treat 401/403/404/410/409/413/429 and network errors as different user states;
  show safe, actionable copy without exposing internal details.
- Respect `Cache-Control: no-store`; never cache capability-bearing responses
  in a service worker or persistent query cache.
- Redact `Authorization`, access codes, PINs, tickets, file contents, and signed
  URLs from logs, telemetry, crash reports, and analytics.
- Load the validated Cloud/Local API base path from the deployment's
  same-origin runtime configuration. Do not trust URL parameters or bake
  backend secrets into frontend bundles.
- Validate all response data at the boundary. Components consume typed domain
  results, not raw `Response` objects.

### Capability handling

Management and recipient tokens are bearer secrets. Keep them in memory and in
tab-scoped `sessionStorage` only while their active session is open, enabling
same-tab refresh reattachment. Clear the stored credentials when the user ends
the session or when the tab session ends. This protects against accidental
cross-tab persistence, not same-origin script access. Do not display the management capability as
copyable text. The user may optionally download a plaintext `.cls` recovery
file. Its checksum detects accidental changes but does not authenticate the
file; the backend remains authoritative for capability validity. No backend
reset or token retrieval flow exists.

Never put capability tokens in local storage, IndexedDB, cookies, URLs,
referrers, logs, analytics, console output, or page titles. The only credential
storage exception is active-session credentials in `sessionStorage`, scoped to
one tab and removed at session end. Direct-room file bytes may be stored in
IndexedDB until session end/expiry, but never store credentials there.
User-initiated copy actions may place a numeric access/join code on the
operating-system clipboard; do not read or persist clipboard contents.
Clipboard and recovery-file actions must be user-initiated and have a visible
success/failure status. Explain that a downloaded recovery file is plaintext.

## 6. Backend feature coverage

Implement and test the frontend against the supported backend contract:

| Product behavior | Backend surface |
|---|---|
| Create share / one-time management capability | `POST /v1/shares` |
| Read and manage share | `GET`, `PATCH`, `DELETE /v1/shares/{id}`; `POST` close/revoke/extend |
| Add text/note | `POST /v1/shares/{id}/items` |
| Delete one saved item | `DELETE /v1/shares/{id}/items/{itemID}` with management authorization |
| File upload | `POST /v1/shares/{id}/uploads`; `PATCH /v1/uploads/{id}`; complete/abort endpoints |
| List in-progress uploads | `GET /v1/shares/{id}/uploads` with management authorization |
| Issue numeric access code | `POST /v1/access/codes` with management authorization |
| Resolve/request/claim code access | `POST /v1/access/resolve`, `/requests`, `/claim` |
| Sender approval | `POST /v1/access/requests/{requestID}/approve` or `/reject`; listing pending requests is not currently exposed |
| Recipient approval status | Not currently exposed; add a status endpoint or another explicit status-delivery mechanism |
| Management item list | `GET /v1/shares/{id}/items` (management authorization) |
| Recipient item list | Not currently exposed; add a recipient-authenticated item-list endpoint |
| Claim and download server item | `POST /v1/items/{itemID}/download-claims`; `GET /v1/downloads/{leaseID}`; complete/release lease |
| Health/readiness | `GET /healthz`, `GET /readyz` (primarily for operators/diagnostics) |
| Direct/hybrid prototype | Transfer and signal endpoints documented in the backend README; keep gated as described above |

The frontend must use the backend's resumable upload offset and lease semantics.
Do not invent a second quota system or directly access MinIO/S3 from the
browser. The browser uploads and downloads through the authenticated API.

### API request and response baseline

The API client should encode these known shapes in typed endpoint functions.
The backend's exact schema is authoritative; add contract tests before using
these operations in production.

| Operation | Request | Response / behavior |
|---|---|---|
| Create share | Optional `{"lifetime_seconds": number}` | `201`; `{share, management_token}`. The token is returned once. |
| Update pending share | `PATCH /v1/shares/{id}` with `lifetime_seconds` and/or `pin` | `200`; `{share}`. Reject edits after activation in UI and handle backend conflicts. |
| Create file upload | Current: `{"name": string, "size": number, "content_type": string}`. Proposed: add expected `sha256` after defining verification. | `201`; `{upload, location}`. The response includes upload ID, size, offset, and status. |
| List resumable uploads | Proposed `GET /v1/shares/{id}/uploads` with management bearer token | Return only this share's upload ID, filename, expected size, offset, status, deadline, and creation time; never contents or other-share metadata. Not implemented. |
| Inspect/resume upload | `GET /v1/uploads/{id}` with management bearer token | `{upload}`; use server offset/status, not local progress, as authority. |
| Append upload chunk | `PATCH /v1/uploads/{id}` with `Upload-Offset` and exact chunk body | `204`; response returns `Upload-Offset` and `Upload-Length`. On offset mismatch, reload upload state before retrying. |
| Complete/abort upload | `POST /v1/uploads/{id}/complete` / `DELETE /v1/uploads/{id}` | Complete returns `{upload, item, share}`; abort returns `204`. |
| Add text item | `{"name": string, "text": string}` | `201`; `{item, share}`. |
| Issue access code | `POST /v1/access/codes` with management bearer token | `201`; `{share_id, code, expires_at}`. Plaintext code is shown once. |
| Resolve access code | `{"code": string}` | `200`; share status/expiry, `code_expires_at`, `requires_pin`, and `requires_approval`; resolving does not consume access. |
| Request access | `{"code": string}` | `201` for a new request or `200` for an existing open request; `{request}` with ID, status, and expiry. |
| Read request status | Proposed `GET /v1/access/requests/{requestID}` with a short-lived, read-only request-status capability | Return only this request's state and expiry. A request ID alone must not authorize access. Not implemented. |
| List access requests | Proposed `GET /v1/shares/{id}/access-requests` with management bearer token | Return only requests scoped to this share; support pagination and status/expiry fields. Not implemented. |
| Claim recipient access | `{"code": string, "pin": string}` | `{share_id, capability_token, expires_at, permissions}`. Keep the token in memory only. |
| Claim file download | `POST /v1/items/{itemID}/download-claims` with recipient bearer token | `201`; `{lease, item, download_url}`. One logical download lease is reserved. |
| Download / finish / release | `GET /v1/downloads/{leaseID}`, then complete or `DELETE` lease with recipient bearer token | Stream supports one byte range. Complete records the client's attestation that the full response was received, not permanent disk retention; release frees the slot without counting it. |

Important schemas are still absent: recipient-authenticated item listing,
sender listing of access requests, and recipient approval-request status.
These remain backend prerequisites, not frontend calls to guess at. The
management-authorized `GET /v1/shares/{id}/uploads` route is implemented for
restoring upload metadata after recovery-file import. Also define whether a
claimed code can be used again after a recipient capability expires, and
publish versioned examples for all error codes and authorization failures.

Add a client-provided expected file digest to upload creation only after
defining how the backend independently verifies the finalized object.

There is currently no documented or implemented idempotency-key contract.
Before shipping, define safe behavior when the response is lost after share
creation, upload creation, access claim, or download claim. These operations
may have committed even if the browser did not receive the response. The
frontend must not automatically repeat an ambiguous POST until the backend
provides a tested idempotency/recovery contract; capability creation/claim must
not leave the user with an inaccessible share or consume approval without a
recoverable outcome.

### Upload and download recovery contract

- Keep the server-returned upload ID and file metadata in the optional local
  recovery manifest. On resume, re-authenticate with the management capability,
  reselect the file, use name/size/last-modified as fast preliminary checks,
  recompute its fingerprint, and query the server's upload offset. If the file
  does not match, refuse to append bytes.
- Define a file identity/integrity scheme before MVP completion. Prefer a
  whole-file SHA-256 computed incrementally in a Web Worker with bounded
  memory, persisted only in the opted-in local manifest, and independently
  verified by the backend at finalization. A fingerprint that exists only in
  browser state is useful for file reselection but is not server-side
  integrity verification. Test CPU, battery, and memory use on large files and
  mobile hardware; do not make a client hash a hidden long-running step.
- A browser restart loses in-memory capabilities and file handles. Restore
  management access by importing the `.cls` recovery file, then select the
  original file again to resume. If either is unavailable, explain the
  limitation and let the user abort/restart; do not silently create duplicate
  uploads.
- A completed upload is a completed share item even when another selected
  file failed. Preserve successful items and clearly identify the remaining
  failed/aborted sessions; deletion applies to one saved item at a time.
- Support duplicate filenames without using filenames as item identity. Keep
  upload/item IDs as stable keys; show size and, where available, relative
  folder path to distinguish same-name files. Never silently rename content;
  document and test the backend's duplicate-name behavior.
- Claim one download lease per item. Retry an interrupted range/stream with
  the same lease while it remains valid. Release only when the user cancels;
  after expiry, explain that a new claim is needed. Send completion only after
  the full response has been successfully received and saved. Do not count
  browser cancellation or partial bytes as a successful download.
- Prototype the save strategy for large files before implementation: stream
  to a supported file handle where available, and define a bounded fallback
  for browsers without that capability. Do not buffer a maximum-sized file
  into memory without measuring and documenting the impact.
- Use bounded upload chunks and a small bounded number of concurrent uploads.
  The backend's MinIO guidance recommends reasonably sized chunks (for example
  5 MiB or larger); make this a tested tuning default, not an unconditional
  requirement for every mobile/network situation. Never read a whole large
  file into memory just to upload it.
- Multiple tabs can share an upload ID and race on the same server offset.
  Coordinate same-origin tabs with `navigator.locks` where available and
  `BroadcastChannel` for advisory status; use server offsets and conflict
  responses as authority. If neither mechanism is available, warn and permit
  only one active writer per upload in that tab. Until backend per-upload
  fencing/locking is complete, make a conflicting writer stop and refresh
  rather than retrying stale chunks. Test two tabs and two devices against the
  same upload.

#### Download completion states

Represent a download as separate states instead of a single “saved” boolean:

1. `receiving` — response bytes are arriving.
2. `received` — the complete response body was received and any supported
   integrity check passed.
3. `save_confirmed` — a browser file-save API reports that its write/close
   completed. This is not a guarantee of permanent disk retention.
4. `lease_completed` — the backend accepted the completion request and
   recorded the logical download.

For browsers using a Blob/object-URL fallback, there is no reliable web API
that confirms the user kept the downloaded file. Tell the user the response
was delivered to the browser and point to the browser's download UI; do not
promise permanent saving. The backend completion contract should mean “client
confirmed the full response was received,” not “the file is permanently saved
on disk.” If the stream is cancelled before all bytes arrive, release the
lease; do not complete it.

The current download endpoint supports a single byte range. Resume with one
valid range on the same lease; do not issue multi-range requests. The backend
completion call records the logical download after the client attests to
receipt; it cannot verify that browser bytes were durably written to disk.
Document this meaning and do not equate it with permanent file retention. Test
partial responses, `Content-Range`, invalid/multiple ranges, retry after
interruption, and lease expiry in supported browsers.

## 7. Responsive and accessible interface

### Layout and interaction

- Start with narrow mobile layouts, then progressively enhance for tablet and
  desktop. Use a readable content width and fluid spacing; do not make core
  flows depend on hover or multiple columns.
- Keep file picking and paste/drop as equivalent options. Drag-and-drop must
  not be the only way to add a file.
- Support touch targets of at least 24 by 24 CSS pixels (prefer 44 by 44 for
  primary controls), with adequate spacing.
- At 200% zoom and narrow viewport widths, the page must reflow without
  horizontal scrolling, lost controls, or clipped dialogs.
- Make upload/download progress visible and textual; do not rely on color or
  animation alone.

### Browser support and feature detection

Proposed baseline: current and previous stable releases of desktop Chrome,
Edge, Firefox, and Safari, plus current and previous iOS Safari and Android
Chrome releases supported by their vendors. Confirm the exact browser/version
policy before implementation and publish it in Help.

Feature-detect optional browser APIs instead of assuming they exist:

- Clipboard API: on an insecure origin, unsupported browser, or denied
  permission, offer a labelled manual-copy fallback and report whether copy
  succeeded.
- File System Access API: use only as an optional large-download save path;
  keep a tested bounded fallback and explain when a browser cannot safely
  handle the requested file size.
- Web Crypto, Web Workers, Web Locks, and `BroadcastChannel`: check support and
  secure-context requirements. A missing optional API must not break basic
  file selection or server-mediated transfer.
- WebRTC/WebSocket: do not expose these until direct-transfer deployment gates
  are satisfied; feature detection alone is not authorization to enable them.

Test large-file memory use, tab suspension, backgrounding, and resume behavior
on representative low-memory mobile devices. Respect browser storage limits:
the recovery manifest stores metadata only, never file bytes.

### Duplicate names and localization

- Allow selection of same-basename files where the backend contract permits
  them. Use item/upload IDs as identity and show size plus folder path or
  disambiguating context; never silently overwrite or rename an item.
- Format file sizes, timestamps, and expiry with locale-aware browser APIs.
  Show an unambiguous date/time and timezone for expiry; a relative countdown
  is supplemental, not the only indication.
- Keep user-facing text externalizable from the start. Test long translated
  labels and right-to-left layout before adding languages; do not localize
  opaque IDs, codes, or backend error identifiers.

### WCAG 2.2 AA baseline

- Use semantic landmarks, one clear page heading, correctly nested headings,
  native buttons/links, and programmatically associated labels and help text.
- All functionality must work with keyboard alone. Preserve visible focus,
  predictable focus order, and focus restoration after dialogs.
- Dialogs must have accessible names, trap focus appropriately, close
  predictably, and return focus to their trigger.
- Announce upload progress changes, approval state, copied-link results, and
  errors through restrained `aria-live`/status regions. Do not announce every
  byte-level progress tick.
- Inline validation must identify the field, explain the issue, and preserve
  entered values. Put a summary at the top when several fields fail.
- Meet text/non-text contrast requirements; pair status colors with labels or
  icons that have accessible names.
- Respect `prefers-reduced-motion`; no essential information may depend on
  animation.
- Use accessible names for icon-only controls, and provide alt text or mark
  decorative imagery as decorative.
- Test file input, QR display, code entry, clipboard actions, expiry warnings,
  and destructive dialogs with keyboard and at least one screen reader.

## 8. Visual system

Keep the system deliberately small:

- A neutral background and surfaces, one primary accent, and semantic colors
  for success, warning, and error.
- A type scale with comfortable body text and clear hierarchy.
- Consistent spacing, borders, radii, focus rings, and button heights defined as
  design tokens.
- A small set of reusable controls: button, text field, PIN/code input,
  checkbox/switch, file picker, progress indicator, status badge, alert,
  confirmation dialog, and item row/card.
- Prefer meaningful labels such as “Copy recipient link” and “Delete share” to
  ambiguous iconography.

Avoid dark patterns, fake urgency, unlabelled icons, decorative gradients that
reduce contrast, and unnecessary success/confetti animations.

## 9. Error, lifecycle, and empty states

Every asynchronous feature needs explicit idle, loading, success, retryable
failure, expired, and unauthorized states as applicable. Examples:

- `410` / expired content: state that the share is no longer available; do not
  repeatedly retry.
- `401` / `403`: ask for the correct capability or explain that the action is
  unavailable; never expose or guess another token.
- `409`: explain that the state changed and offer a safe refresh/retry.
- `413`: explain the configured size limit when available.
- `429`: show a calm retry-later message; do not encourage rapid resubmission.
- Network interruption during upload: show the last acknowledged offset and
  offer resume or abort.
- Download interruption: retain the lease while valid and retry the same
  authorized download; release the lease if the user cancels.
- Empty item list: distinguish a newly created pending share from an expired,
  closed, or deleted share.

Do not render backend error text directly as HTML or assume all failures are
safe to repeat. Use stable error codes for behavior and user-friendly localized
copy for display.

### Required screen states

| Screen / state | Required behavior |
|---|---|
| Create, empty | Offer file selection and text entry; no share or capability exists yet. |
| Create, preflight | Show selected files and metadata; allow removal/reordering before share creation; explain server-side limits without presenting client checks as authoritative. |
| Link creation | Holding Send creates the share and immediately opens the upload screen; recovery export is optional. |
| Upload, pending | Show each file's acknowledged server offset and state. First completed item changes the share to active and locks pre-activation settings. |
| Upload, partial success | Preserve completed files; let each unfinished file resume/retry or abort. Allow deletion of individual saved items. |
| Upload, recovery | Reattach automatically after a same-tab refresh. After the tab ends, import `.cls` to restore management access; reselect the original file to resume unfinished uploads. |
| Code resolution | Display returned share status/expiry and exact `code_expires_at`; keep unknown/expired/revoked code copy uniform when the backend does. |
| PIN required/invalid | Ask only when `requires_pin`; retain the code, clear the PIN after rejection, and respect throttling/retry timing. |
| Approval requested | Show the returned request expiry and that the sender must act. Until list/status endpoints exist, do not claim the app can observe a later decision. |
| Recipient access | Hold the capability in memory; show expiry based on the response. On refresh/expiry, return to the code/link flow rather than silently restoring a token. |
| Download, receiving | Show bytes received and lease expiry. Retry interrupted single-range requests with the same lease while valid. |
| Download, cancelled/interrupted | If the user cancels, release the lease without counting it. If the network fails, keep it available for retry until expiry; do not mark partial content complete. |
| Download, received/save | Distinguish full response received from a browser save confirmation. A save API close may confirm that the browser accepted the write, but never promise permanent disk retention. |
| Download, lease complete/expired | Complete the lease only after the full response is received under the backend contract; on expiry, explain that a new claim is required. |
| Manage, destructive action | Identify the exact operation and effect. Whole-share deletion is separate from individual saved-item deletion on the upload screen. |
| Cloud/Local unavailable | Distinguish an unreachable host from backend not-ready status. For Local, explain that the configured LAN server must be reachable; do not silently fall back to Cloud. |

### Journey acceptance criteria

- **Create:** a definitive validation/rejection error creates no share. Holding
  Send for link creation opens the upload screen and starts uploads without
  requiring recovery export. A timeout after request submission is an unknown
  outcome; do not auto-create another share until idempotent retry is supported.
- **Multi-file upload:** one file may complete while another fails; the UI
  retains both truthful states, resumes from the server offset, and never
  duplicates a completed item on retry.
- **Recovery:** a same-tab refresh reattaches to the active upload session.
  After the tab ends, importing a valid `.cls` file restores the upload screen
  when the share is still valid. Resuming an unfinished upload requires
  selecting the original file; missing/invalid recovery data or an expired
  share produces a clear non-destructive explanation.
- **Access approval:** resolution does not consume access. Request expiry,
  code expiry, PIN errors, throttling, approval pending, rejection, and claim
  success are distinct UI states where the API exposes them. Do not infer
  approval from elapsed time.
- **Download:** interruption and cancellation do not count as completion.
  Complete/release calls are retried or reconciled only under tested backend
  idempotency rules; the user can retry a still-valid lease without claiming
  another slot. A complete backend lease means the client confirmed the full
  response was received; it does not prove permanent storage on the recipient's
  device.
- **Cloud/Local:** the same app artifact uses validated deployment config;
  Cloud uses its configured API prefix, Local uses its local server, and
  neither deployment silently switches to the other.

## 10. Delivery phases and acceptance

### Phase 0 — Contract and deployment readiness

- Build the frontend as a static export in CI and include it in the backend
  image. The backend serves the app and API from the same origin. Keep Cloud API
  prefix and Clyp Local root routing as deployment configuration.
- Define and test versioned request/response/error contracts for every MVP
  endpoint. Include auth scope, cache behavior, expiry, retry/idempotency, and
  rate-limit behavior.
- Define safe response-loss/idempotency behavior for share creation, upload
  creation, access claim, and download claim before enabling automatic POST
  retries.
- Add the missing recipient item-list endpoint and the access-request list /
  status behavior required for recipients and senders to complete the access
  approval flow. Document authorization and expiry semantics for each.
- Keep optional local file-fingerprint metadata separate from the `.cls`
  capability recovery file; do not persist management capabilities in browser
  storage.
- Specify code re-claim rules, partial multi-file failure behavior, upload
  activation/expiry, duplicate-name behavior, upload fingerprint verification,
  and download lease completion/release semantics.
- Decide multi-tab/multi-device upload coordination before advertising safe
  concurrent resume. Define the browser-save meaning of a completed lease.
- Define the browser support/version policy, optional-API fallbacks, QR payload,
  clipboard-denial behavior, localization conventions, and large-file memory
  budget. Confirm same-name file handling in the backend.
- Agree how the static host serves deep links and proxies API paths. Defer
  WebSocket paths until the direct-transfer deployment gates are met.
- Do not enable a separate origin until CORS/origin policy is explicit.

**Exit:** Cloud/Local runtime configuration is defined; recovery and lifecycle
decisions and response-loss behavior are documented; API contracts and
required list/status routes exist; deep-link/proxy behavior is testable.

### Phase 1 — Accessible server-mediated MVP

- Implement create, file upload/resume, text items, share status and management,
  recipient code/link entry, PIN/approval, item list, and server download.
- Add token-aware API client, structured errors, expiry states, and clipboard
  actions.
- Keep capabilities out of URLs and telemetry.
- Validate responsive/accessibility requirements at the same time as each flow.

**Exit:** after the missing recipient routes are implemented, browser tests
cover the full create → upload/text → recipient access → download →
expiry/delete lifecycle; keyboard and screen-reader review has no blocking
issues.

### Phase 2 — Abuse/privacy and product polish

- Add privacy/retention explanations, safe error messages, and explicit
  confirmation for destructive actions.
- Test quotas, code expiry, PIN, approval/rejection, cancellation, and network
  retry against the deployed API.
- Add optional language and theme support only if they do not compromise
  accessibility or static simplicity.

**Exit:** no known route bypasses backend authorization; errors and
capability-handling behavior have automated coverage.

### Phase 3 — Direct transfer, only after backend gates

- Implemented: preallocated sender codes, receiver-side code entry/QR, sender
  approval before room activation, code binding for upload links, participant
  rejoin approval, ticket-authenticated signaling, peer-targeted WebRTC mesh
  connections, bounded DataChannel chunks, progress, and received-file digest
  checks.
- Remaining: shared room state/signaling for multiple API instances, TURN
  deployment and verification, server-mediated fallback, and robust retry or
  resume after interrupted file delivery.
- Test browser refresh, tab suspension, room expiry, multiple simultaneous
  peers, different networks, and failure halfway through a transfer.

**Exit:** browser integration tests demonstrate actual multi-peer byte transfer
and verified recovery; status and accounting agree with the backend. The
current room prototype is not a production-readiness exit.

### Phase 4 — Static deployment and operations

- Build a reproducible static export in the backend image with immutable asset
  caching and uncacheable HTML/runtime configuration. Keep sensitive API
  responses uncacheable.
- Serve the app and API from the backend origin with a validated runtime
  configuration and backend deep-link fallback for share and manage URLs. Add
  WebSocket upgrade forwarding only when direct transfer is approved.
- Configure a restrictive Content Security Policy compatible with the
  application; avoid unsafe inline scripts where practical.
- Verify production TLS, health/readiness, upload-size/time limits, CORS/origin
  behavior, and error reporting without capturing secrets or file content.
- Exercise Cloud from an external network and Local with Internet disconnected
  but the LAN server available. Verify trusted HTTPS behavior for secure
  browser features.

**Exit:** deep links and refresh work, security headers are reviewed, and
production smoke tests cover the real frontend/API origin.

## 11. Test strategy

- **Unit:** form validation, response parsing, token redaction, lifecycle
  mapping, retry decisions, and progress calculations.
- **Component/accessibility:** labels, keyboard behavior, focus handling,
  screen-reader status announcements, and contrast checks.
- **Integration:** typed API client against backend test fixtures or a disposable
  backend stack, including authorization and structured error cases.
- **Browser E2E:** creation, resumable upload, text item, code resolution,
  approval, PIN, recipient claim, download, expiry, and deletion.
- **Network cases:** offline transition, timeout, retry, `429`, upload
  interruption/resume after refresh and browser restart, missing capability or
  recovery manifest, partial multi-file success, partial download, expired
  code/capability/lease, and approval request expiry.
- **Concurrency:** two tabs and two devices attempting to resume the same
  upload; stale `Upload-Offset`, duplicate filenames, duplicate create/claim
  requests, and idempotent retry after a dropped response.
- **Deployment:** unknown API paths do not return the static shell; deep links
  do; immutable assets and runtime config use different cache policies; invalid
  or mismatched runtime config fails closed.
- **Browser and security:** clipboard denial, missing optional APIs, QR
  payloads without management credentials, large-file memory limits, and
  storage/permission failure during file save.
- **Manual assistive review:** keyboard-only, VoiceOver on macOS/iOS, and at
  least one Windows screen reader/browser combination before broad release.

Do not use production shares or real user files in automated tests. Use
disposable test data and verify cleanup.

## 12. Known backend and deployment gates

Frontend implementation must not hide these current limitations:

- There is no capability-recovery endpoint, recipient item-list endpoint, or
  access-request list/status endpoint. Recovery depends on the user's `.cls`
  file, and the UI must gate unavailable recipient/approval journeys until the
  needed contracts are implemented.
- Ordinary server-uploaded files do not currently have a client-provided
  fingerprint that is independently verified by the backend.
- Per-upload cross-instance/multi-client write locking is not complete. A
  browser lock is advisory and does not replace backend fencing.
- Individual saved items can be deleted from an active share.
- Automatic hybrid fallback is not complete.
- Room and participant state is process-local; multi-instance room signaling
  is not implemented.
- STUN/TURN has not been provisioned and connectivity-tested for direct rooms.
- Direct file retries after interruption and server fallback are not
  implemented.
- The `/s/{share_id}` static-shell fallback is planned, not yet complete.
- A separate frontend origin requires explicit allowed-origin configuration;
  signaling also needs proxy WebSocket upgrade support before deployment.
- The backend currently limits upload size, share quotas, active lifetimes, and
  concurrent upload/download slots; surface server responses rather than
  duplicating these as hardcoded UI guarantees.

Track backend work in [PROGRESS.md](./PROGRESS.md) and the transfer-specific
gates in [TRANSFER_IMPLEMENTATION_PLAN.md](./TRANSFER_IMPLEMENTATION_PLAN.md).
The backend API and deployment configuration are described in
[backend/README.md](./backend/README.md).

## 13. Definition of frontend MVP complete

The MVP is complete when a user can, without an account:

1. Create a share and understand its management capability.
2. Add text or upload files with visible, resumable progress.
3. Share a recipient link or numeric code safely.
4. Complete PIN and approval steps when configured.
5. List and download authorized server-stored content.
6. Manage expiry and lifecycle actions without confusing close, revoke, and
   delete.
7. Recover an interrupted upload by importing the optional `.cls` recovery
   file and reselecting the original file.
8. Complete the same tasks on mobile, by keyboard, and with assistive
   technology.

The UI accurately reflects backend limits and transfer modes, never leaks
capabilities or content through URLs/logs/telemetry, and does not advertise
unfinished direct-transfer behavior as available.
