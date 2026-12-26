# Clyp Backend

[![Build, Test, and Publish](https://github.com/Genocadio/clyp/actions/workflows/build-and-push.yml/badge.svg)](https://github.com/Genocadio/clyp/actions/workflows/build-and-push.yml)

Go modular monolith for Clyp Cloud and Clyp Local. The Next.js web frontend is
in the sibling `frontend/` directory; every Docker image builds its static
export and serves it from the Go backend at the same origin.

The GitHub Actions workflow runs the full test suite against disposable
PostgreSQL and MinIO services, then runs frontend checks, `go vet`, builds the
Go binaries, and builds the backend image with the static frontend export.
Pushes to `main` and version tags (`v*`) publish
`DOCKERHUB_USERNAME/clyp-backend` to Docker Hub. Configure the repository
secrets `DOCKERHUB_USERNAME` and `DOCKERHUB_TOKEN` with a Docker Hub access
token before enabling image publishing; create the public `clyp-backend`
repository in that Docker Hub account. The publish step stays skipped until
both secrets are set in [GitHub Actions settings](https://github.com/Genocadio/clyp/settings/secrets/actions).

## Layout

```text
cmd/clyp                    HTTP server entry point
cmd/worker                  Background cleanup / expiration worker
internal/config             Environment configuration and limits
internal/http               Middleware, handlers, route assembly
internal/sessions           Share sessions and lifecycle
internal/capabilities       Scoped capability issuance and validation
internal/access             Codes, PINs, approvals, and access claims
internal/uploads            Upload sessions, quotas, and finalization
internal/downloads          Download claims, leases, and quotas
internal/storage            ObjectStorage abstraction (filesystem, S3)
internal/transfers          Server-mediated, WebRTC, and hybrid routing
internal/signaling          WebSocket signaling for direct transfers
internal/encryption         E2EE envelope and segmented encryption
internal/expiration         Expiration sweeps and cleanup tasks
internal/abuse              Rate limiting and abuse reporting
internal/administration     Operator tooling
internal/db                 sqlc-generated PostgreSQL and SQLite code
db/migrations               goose migrations, split per engine
db/queries                  sqlc queries, split per engine
```

## Development

Requires Go 1.27+.

Build the static frontend and run the backend from the monorepo root:

```sh
cd frontend
bun install
bun run build

cd ../backend
go test ./...
CLYP_WEB_DIR=../frontend/out go run ./cmd/clyp
```

The backend serves the static export and API from one origin. The production
container builds both frontend and backend stages and serves the export from
`/app/web`; set `CLYP_WEB_DIR` when running the API outside the container.

Build the image from the monorepo root:

```sh
docker build -f backend/Dockerfile .
```

Docker builds accept `CLYP_BASE_PATH` (default empty) and `CLYP_DEPLOYMENT`
(default `local`) to configure the exported frontend. For a cloud deployment
mounted at `/clyp`, build with:

```sh
docker build \
  --build-arg CLYP_BASE_PATH=/clyp \
  --build-arg CLYP_DEPLOYMENT=cloud \
  -f backend/Dockerfile .
```

The default mode is `local`: SQLite at `data/clyp.db` and filesystem objects
under `data/`. Cloud mode defaults to S3-compatible storage and requires
`CLYP_DATABASE_URL`, `CLYP_CODE_HMAC_KEY`, and the S3 settings below.

### Using local mode from other devices on the same network

At startup, local mode prints the machine's LAN URLs and a QR code (when run in a
terminal), and answers mDNS for `clyp.local`. A phone on the same Wi-Fi can scan
the code and use the laptop as its Clyp server with no internet connection.

Browsers only allow the camera (QR scanning), clipboard and OPFS on HTTPS or
`localhost`, so serve HTTPS for other devices:

```sh
CLYP_TLS_SELF_SIGNED=true CLYP_WEB_DIR=../frontend/out go run ./cmd/clyp
```

Each device shows a certificate warning once; compare the SHA-256 fingerprint the
server prints. To avoid the warning, use a certificate the devices trust (e.g.
`mkcert clyp.local 192.168.1.23`, with the mkcert root installed on the phone) via
`CLYP_TLS_CERT_FILE` and `CLYP_TLS_KEY_FILE`. Guest and hotspot networks that
isolate clients block all of this.

## Configuration

| Variable | Default | Notes |
|---|---|---|
| `CLYP_MODE` | `local` | `cloud` or `local` |
| `CLYP_HTTP_ADDR` | `:8080` | API listen address |
| `CLYP_HTTP_SHUTDOWN_TIMEOUT` | `10s` | Graceful shutdown timeout |
| `CLYP_HTTP_READ_TIMEOUT` | `5m` | Bound on reading one request, body included |
| `CLYP_HTTP_WRITE_TIMEOUT` | `5m` | Bound on writing one response, streamed downloads included |
| `CLYP_TLS_CERT_FILE` / `CLYP_TLS_KEY_FILE` | — | Serve HTTPS directly with this certificate (e.g. from mkcert); set both |
| `CLYP_TLS_SELF_SIGNED` | `false` | Local mode only: serve HTTPS with a self-signed certificate kept in `$CLYP_DATA_DIR/tls/`, renewed when LAN addresses change |
| `CLYP_LAN_ANNOUNCE` | `true` in local mode | Print LAN URLs and a QR code at startup (local mode only) |
| `CLYP_MDNS` | `true` in local mode | Answer mDNS for `<CLYP_MDNS_NAME>.local` and advertise `_http._tcp`/`_https._tcp` (local mode only) |
| `CLYP_MDNS_NAME` | `clyp` | mDNS host label; pick another when two servers share a network |
| `CLYP_HTTP_IDLE_TIMEOUT` | `2m` | Bound on an idle kept-alive connection |
| `CLYP_HTTP_MAX_HEADER_BYTES` | `64KB` | Request header size cap; larger requests get `431` |
| `CLYP_DATA_DIR` | `data` | Local data directory |
| `CLYP_DATABASE_URL` | `data/clyp.db` | Required in cloud mode |
| `CLYP_STORAGE_DRIVER` | `filesystem` locally, `s3` in cloud mode | `filesystem` or `s3` |
| `CLYP_S3_ENDPOINT` | — | S3 endpoint URL, e.g. `https://minio.example.com` |
| `CLYP_S3_BUCKET` | — | Existing bucket; the app does not create buckets |
| `CLYP_S3_ACCESS_KEY` | — | MinIO/S3 access key |
| `CLYP_S3_SECRET_KEY` | — | MinIO/S3 secret key |
| `CLYP_S3_SESSION_TOKEN` | — | Optional temporary credential token |
| `CLYP_S3_REGION` | `us-east-1` | Must match the MinIO/S3 deployment region |
| `CLYP_S3_PRESIGN_DOWNLOADS` | `true` | Redirect downloads to a signed URL served through the app domain at `/s3/`. Set it to `false` to stream every download directly from the API |
| `CLYP_MAX_FILE_SIZE` | `250MB` | Per-file limit |
| `CLYP_MAX_FILES_PER_SHARE` | `20` | Files per share |
| `CLYP_MAX_SHARE_SIZE` | `500MB` | Total share size |
| `CLYP_DEFAULT_SHARE_LIFETIME` | `2h` | Default expiration |
| `CLYP_MAX_SHARE_LIFETIME` | `24h` | Hard maximum |
| `CLYP_UPLOAD_WINDOW` | `1h` | Pending-upload deadline |
| `CLYP_CODE_LENGTH` | `7` | Room and share codes are six random digits plus a Damm check digit, which catches any single mistyped digit or swapped neighbours before a request is sent. `6` (the old setting) is read as `7`; other values are rejected. Six-digit codes issued earlier still resolve until their shares expire |
| `CLYP_CODE_DISCOVERY_LIFETIME` | `10m` | Code discovery window |
| `CLYP_PENDING_ACCESS_LIFETIME` | `5m` | Pending approval window |
| `CLYP_MAX_CONCURRENT_UPLOADS` | `3` | Per share |
| `CLYP_MAX_CONCURRENT_DOWNLOADS` | `5` | Per share |
| `CLYP_MAX_SESSIONS_PER_IP` | `10` | Active transfer sessions one client address may create; counted per process |
| `CLYP_RECIPIENT_CAPABILITY_LIFETIME` | `30m` | Access-claim capability lifetime |
| `CLYP_DOWNLOAD_LEASE_LIFETIME` | `5m` | One logical download |
| `CLYP_CODE_KEY_VERSION` | `1` | HMAC key version for new codes |
| `CLYP_CODE_HMAC_KEY` | generated in local mode | Base64 or hex; required in cloud mode |
| `CLYP_CODE_HMAC_KEY_PREVIOUS` | — | Previous key for rotation overlap |
| `CLYP_STUN_URLS` | — | Comma-separated STUN URLs |
| `CLYP_TURN_URLS` | — | Comma-separated TURN/TURNS URLs; requires shared secret |
| `CLYP_TURN_SHARED_SECRET` | — | Server-only coturn REST secret; minimum 16 characters |
| `CLYP_TURN_CREDENTIAL_LIFETIME` | `10m` | Maximum lifetime for issued TURN credentials |
| `CLYP_CLEANUP_INTERVAL` | `1m` | Worker sweep interval |
| `CLYP_RATE_LIMIT_TRUST_PROXY` | `false` | Honor `X-Forwarded-For` / `X-Real-IP` |
| `CLYP_RATE_LIMIT_RESOLVE_PER_MINUTE` | `30` | Code resolutions per client address |
| `CLYP_RATE_LIMIT_REQUESTS_PER_MINUTE` | `10` | Approval requests per client address |
| `CLYP_RATE_LIMIT_CLAIMS_PER_MINUTE` | `20` | Claims per client address |
| `CLYP_RATE_LIMIT_PER_CODE` | `60` | Attempts per code over its discovery lifetime |
| `CLYP_RATE_LIMIT_PIN_FAILURES` | `5` | Wrong PINs tolerated before delays |
| `CLYP_RATE_LIMIT_PIN_BASE_DELAY` | `1s` | First PIN penalty, doubling thereafter |
| `CLYP_RATE_LIMIT_PIN_MAX_DELAY` | `1m` | PIN penalty cap |
| `CLYP_WORKER_HTTP_ADDR` | `127.0.0.1:8081` | Worker liveness, readiness, and metrics listener; `off` disables it |

Local mode generates an ephemeral code key on start, so codes issued before a
restart stop resolving. Supply `CLYP_CODE_HMAC_KEY` to keep code lookup stable
across restarts.

In cloud mode throttling counters live in the PostgreSQL `attempt_counters`
table, so every API instance shares the same budgets and a restart does not
clear them. If the database cannot be reached, the limiter falls back to an
in-process counter so throttling still works locally. Local mode keeps the
counters in memory. Enable `CLYP_RATE_LIMIT_TRUST_PROXY` only when every
request arrives through a reverse proxy you control; otherwise a client can
forge its forwarded address.

Sizes accept plain byte counts or `KB`, `MB`, `GB`, and `TB` suffixes.

For S3/MinIO, configure the endpoint with an `http://` or `https://` scheme.
Create the bucket before starting the API and worker; the application checks
that it exists but will not create it or change its policy. The credentials
need bucket listing/location access and object read, write, and delete access;
large-object writes also use S3 multipart operations. Upload chunks that line
up with the 16 MiB part grid become S3 parts directly, so completing an upload
only commits the part list. Chunks with other boundaries are stored as small
fragment objects under the reserved `.__clyp-internal/` prefix, joined into
their part at completion, and excluded from normal object listing. Keep bucket
versioning disabled, or configure a version-expiration lifecycle policy:
deleting an object in a versioned bucket can leave older versions stored. Also
add a lifecycle rule that aborts incomplete multipart uploads after a few days,
so a crash cannot leave billed parts behind.

In cloud mode S3 upload metadata changes are guarded by a PostgreSQL advisory
lock per upload, so several API instances can serve chunks for the same file
without losing each other's part records. Chunk bodies still upload in
parallel; only the short metadata sections are serialized. Local filesystem
storage keeps an in-process lock per upload and is meant for one process.

With `CLYP_S3_PRESIGN_DOWNLOADS=true` the download endpoint answers with a
`302` to `/s3/<bucket>/<key>` on the app domain. The API proxies that request
to the S3 endpoint, so the browser stays on the app domain and the bucket
needs no public address, TLS certificate, or CORS rule. The storage server
still checks the signature, and the proxy allows only `GET` and `HEAD`. This is
made for MinIO or S3 on the same server or internal network. Set
`CLYP_S3_PRESIGN_DOWNLOADS=false` to keep every download on the server stream,
where the API reads the bytes from storage and sends them to the client.

The API and worker expose `/healthz` for liveness and `/readyz` for readiness;
readiness checks the database and writable object storage. The worker's
observability listener is loopback-only by default. Both processes expose
Prometheus text metrics at `/metrics`, including request counts and durations;
the worker also reports sweep attempts, failures, last-success time, duration,
and cleanup changes.

## Status

Implemented:

- Share creation with a one-time management capability, management
  authentication, scope checks, close/revoke/extend lifecycle routes, pre-
  activation metadata updates, and deletion that clears uploads, items, download
  leases, approval requests, access codes and capabilities while keeping only the
  `DELETED` share row.
- Item listing for accessible shares through `GET /v1/shares/{id}/items`.
- Inline text and note items through `POST /v1/shares/{id}/items`. They count
  against the share's file and size limits, activate a pending share on their
  first item, and list and download beside file items.
- SQLite (local) and PostgreSQL (cloud) persistence with goose migrations, sqlc,
  and a shared repository conformance suite.
- Filesystem resumable storage with offset/size enforcement, atomic
  finalization, range reads, and cleanup primitives.
- S3-compatible storage for MinIO/cloud with durable resumable chunks, range
  reads, object listing, health checks, and integration tests.
- Resumable upload sessions: create, read, chunk write via `Upload-Offset`,
  complete into an item, and abort; completion activates the share.
- Per-share SHA-256 dedupe: `POST /v1/uploads/{id}/complete` accepts an
  optional `{"sha256": "<64 hex>"}` body from the sender. The hash is stored on
  the item, and when the same share already holds a file item with that hash
  and size, the new item reuses the stored object and the duplicate object is
  removed. Dedupe never spans shares. Deleting one duplicate item keeps the
  object while another item still uses it.
- Numeric access codes with HMAC lookup over a versioned key ring, read-only
  resolution, sender approval requests, PIN verification, and single-use claims
  that issue a share-scoped recipient capability.
- Download claims and leases: one logical download per lease, range-scoped
  streaming as an attachment, completion that counts against the share's
  download limit, and release without counting.
- Cleanup worker sweeping expired shares, stalled pending shares, expired
  approval requests, expired delivery reservations, abandoned in-progress uploads
  (which release the quota they hold), expired access codes, deletions whose
  purge did not finish, and finalized objects no upload session references.
  Expired shares are purged from configured object storage; interrupted purges
  are retried. Sweep metrics distinguish these purges from deletion retries.
- Throttling on the public access endpoints: per-IP attempt budgets for
  resolution, approval requests, and claims, one shared attempt budget per code
  and client, and progressive delays after repeated wrong PINs.

Room-to-room WebRTC DataChannel transfers are implemented in the frontend.
Production runs coturn from `../deploy/cloud/compose.yaml`; the repository does
not include automated internet-distance connectivity checks. Hybrid fallback
is not exposed by the frontend. Cloud mode shares throttling counters and
per-upload S3 locks across API instances, but the live-room hub keeps room
state in memory, so run one API replica while live rooms matter. The backend's
separate direct/hybrid transfer API remains a signaling prototype and records
metadata rather than receiving file bytes. See `../PROGRESS.md` for the full
tracker.

## Production operations

- `../deploy/cloud/compose.yaml` is the production Compose stack for
  `clyp.app`. It pins the image by digest, joins `core-net`, and sets memory and
  CPU limits per service (API 1 GB / 1.5 CPU, worker 512 MB / 0.5 CPU, TURN
  256 MB / 0.5 CPU). Keep the live copy in sync with the server's
  `~/clyp-backend/compose.yaml`.
- `../deploy/nginx/clyp.app.conf` is the nginx site for `clyp.app`. It proxies
  `/` to `127.0.0.1:8083` with WebSocket upgrade, no body limit, and long read
  and send timeouts. `/metrics` is denied from the public internet.
- `../deploy/scripts/clyp-watchdog.sh` checks the public `/healthz`, local API
  `/healthz` and `/readyz`, new API 5xx responses, new worker sweep failures,
  and a stale worker success timestamp. Cron runs it every 2 minutes on the
  host; alerts go to `~/backups/clyp-alerts.log` (log only, no external
  channel configured). It repeats a failing alert at most every 30 minutes and
  alerts at once after recovery and a new failure.
- Database backups run daily at 03:00 through
  `/home/pro/scripts/backup-postgres.sh`. Object storage in MinIO is not backed
  up by that job.

### Direct/hybrid signaling prototype

The backend has a single-process signaling prototype; it is not deployed and
does not move file content. Management callers with the invite permission
create a direct or hybrid session at
`POST /v1/shares/{id}/transfers`. The response contains a short-lived sender
ticket. An authorized recipient first requests approval at
`POST /v1/shares/{id}/transfers/{transferID}/join-requests`. The sender can
poll pending requests at
`GET /v1/shares/{id}/transfers/{transferID}/join-requests`, then approve or
reject one with `POST .../join-requests/{requestID}/approve` or `/reject`.
Requests expire after two minutes, are idempotent per recipient capability,
and are limited to ten per transfer. Approval revalidates the recipient
capability, reserves shared delivery capacity, binds the capability, and
approves the request in one database transaction. Only after approval can the
recipient request a ticket at
`POST /v1/shares/{id}/transfers/{transferID}/recipient-ticket`. The sender can
request a replacement ticket at
`POST /v1/shares/{id}/transfers/{transferID}/sender-ticket`.
Transfer sessions and join requests are persisted in PostgreSQL/SQLite.
Unexpired sessions, approvals, and persisted ticket hashes survive an API
restart. Live ticket maps, WebSocket peers, and signaling payloads do not.
The Hub remains process-local, so this is not multi-instance signaling.

Both participants connect to
`GET /v1/transfers/{transferID}/signal` and send the ticket in the first
WebSocket text frame as `{"type":"authenticate","ticket":"..."}`. Tickets are
single-use, expire after at most 30 seconds, and are not accepted in URLs.
Their SHA-256 hashes and consuming state are durable in PostgreSQL/SQLite.
Cloud mode also fans signaling and lifecycle messages through PostgreSQL
`LISTEN/NOTIFY`; local mode uses an in-process broker. WebSocket peers themselves
remain attached to their API process.
signaling currently relays role-checked offers, answers, and ICE candidates,
tracks transport connection state, and permits sender cancellation or a
transition of a hybrid session into fallback state. A hybrid sender can start
fallback with `POST /v1/shares/{id}/transfers/{transferID}/fallback-upload`;
the endpoint returns or creates the correlated resumable upload and atomically
transfers the existing delivery reservation from direct to server route.
The first fallback upload must start within `CLYP_FALLBACK_START_LIFETIME`
(default two minutes); existing uploads remain resumable.
Lifecycle changes are persisted; a restart restores session metadata but not
live connections or signaling order. Parent capability and share state are
revalidated on connection and for every message.
The in-memory coordinator supports only one API instance.

After a direct transfer, the recipient can call
`POST /v1/shares/{id}/transfers/{transferID}/complete` with the received
SHA-256. The server verifies the recipient capability bound to the session,
commits the direct reservation created during sender approval, stores a
metadata-only direct item, and increments the share's download count once in the
same PostgreSQL/SQLite transaction. Server claims and direct transfers use the
same `delivery_reservations` table and quota accounting. Repeating the request
returns the same item without incrementing the count again. Because the server
never receives direct bytes, the hash is a recipient attestation rather than an
independently verified integrity check. Server-mediated download endpoints do
not attempt to stream direct items.

An authorized sender or recipient can request ICE server configuration from
`GET /v1/shares/{id}/transfers/{transferID}/sender-ice-servers` or
`GET /v1/shares/{id}/transfers/{transferID}/recipient-ice-servers`. The
recipient ICE `GET` is read-only and requires prior sender approval and a
recipient ticket for the bound capability. TURN credentials use the coturn REST
HMAC-SHA1 format and expire no later than either the configured
credential lifetime or the transfer expiry. Create a transfer with
`"relay_only": true` to require TURN; this is rejected unless TURN URLs and a
valid shared secret are configured. These settings issue credentials only:
coturn/STUN provisioning, firewall restrictions, relay quotas, destination
restrictions, health monitoring, and browser connectivity tests remain
operational requirements. Do not expose a TURN server as an unrestricted relay.

The production image supports a configured frontend base path. For a `/clyp/`
deployment, the reverse proxy must strip `/clyp` before forwarding, set
`X-Forwarded-Prefix: /clyp`, and forward WebSocket `Upgrade` and `Connection`
headers for room signaling. Keep the API bound to a private interface behind
the proxy. Set `CLYP_RATE_LIMIT_TRUST_PROXY=true` only when every request
arrives through that trusted proxy.
The matching Nginx example is
[deploy/nginx/server.nexxserve.dev.conf](../deploy/nginx/server.nexxserve.dev.conf).
