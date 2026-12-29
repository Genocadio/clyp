# ARCHITECTURE.md — Clyp

## System Overview
```text
Browser Clients (Next.js 16 static export in frontend/out/ served by Go internal/web/)
  ──[HTTPS REST /v1 + Same-Origin WSS]──> Go API (backend/cmd/clyp, chi router)
                                               ├── Shares, Access (codes/PINs), Capabilities, Abuse (PG/local)
                                               ├── Uploads & Proxied Downloads ──> Storage (S3/MinIO + pglock | FS)
                                               ├── Rooms, Nearby & Signaling Hub ──> PG LISTEN/NOTIFY (cloud)
                                               └── Persistence: PostgreSQL (cloud) | SQLite (local)
Separate Worker (backend/cmd/worker) ──────────> Expiration, cleanup & retryable sweeps
```

## Core Subsystems & Invariants
1. **Local vs. Cloud Modes (`internal/config/`, `internal/storage/factory/`)**:
   - **Local mode**: SQLite (`modernc.org/sqlite`) + filesystem storage + in-process rate limits & signaling; zero external infra dependencies.
     Local mode also announces LAN URLs/QR, answers mDNS (`clyp.local`) and can serve HTTPS (`CLYP_TLS_*`) via `internal/lan`; all stdlib, all off in cloud mode.
   - **Cloud mode**: PostgreSQL (`pgx/v5`) + MinIO/S3 + distributed PG upload locks (`internal/storage/pglock`) + shared PG rate limits (`internal/abuse/postgres.go`) + PG `LISTEN/NOTIFY` fan-out for signaling (`internal/signaling/postgres_broker.go`) and Nearby (`internal/nearby/postgres_broker.go`). Note: `internal/rooms` HTTP relay ring buffers stay in-process; `deploy/nginx/` routes `/v1/rooms/<roomID>/...` with consistent hashing (`hash $clyp_room_key consistent`) so multi-replica cloud deployments keep room WS and relay traffic on the same replica.
2. **Three Session Concepts & Durable Accounting**:
   - `sessions.Share`: authorization boundary, expiry, quotas, state, and download count.
   - `uploads.Upload`: resumable server upload metadata, byte offset, status, per-share deduplication, and storage key.
   - `transfers.Session`: short-lived direct/hybrid negotiation state, route, owner, and approved recipient.
   - `delivery_reservations`: durable accounting row for both server download leases and direct transfers. Sender approval locks transfer + share, revalidates recipient capability, reserves a direct row, persists recipient binding, and approves in one DB transaction; direct completion commits reservation, metadata item (SHA-256, no bytes), transfer state, and download count atomically.
3. **Direct Rooms & Signed Proxy Downloads**:
   - QR/code room discovery and PIN-gated WebRTC pairing use WebSocket signaling/relay (`internal/rooms/`, `internal/signaling/`); one-use ticket hashes are persisted and atomically consumed.
   - Join approvals are pushed, not polled: approved, connected members get `join_requests` (the pending list) on the room socket on attach and on every status change; a waiting joiner follows its request on `GET /v1/rooms/join-requests/{id}/events` (WS, first message `{type:"authenticate",status_token}`), closed after a final status. Before activation the reserving host follows `GET /v1/rooms/{id}/join-requests/events` (first message `{type:"authenticate",participant_token}`): pending list pushes, `room_unavailable` on expiry/close. Every request status write goes through `putRequestLocked` (`internal/rooms/join_events.go`); expiry is scheduled with `time.AfterFunc`. Clients fall back to one HTTP status read per reconnect (`frontend/lib/room-join-events.ts`). In-memory, single instance, like the rest of the room hub.
   - Codes are 6 random digits + a Damm check digit (`internal/damm`, `frontend/lib/damm.ts`); typos are rejected client-side. Legacy 6-digit share codes still resolve via `CodeManager.Lookups`.
   - Live-room integrity & telemetry: files <= 64 MiB carry a whole-file SHA-256 (native Web Crypto; the JS `Sha256` is only the no-`crypto.subtle` fallback); larger WebRTC files carry a block root (`frontend/lib/block-hash.ts`, 2 MiB blocks) in `file_end.block_root`, hashed by the sender while sending; offline mode negotiates the same via `hello`. Clients report `transfer_telemetry` (sender `completed`: send time without hashing, `hash_ms`, `channels`, `chunk_bytes`; receiver `received`: time to stored, `write_ms`, `verify_ms`; both `device`/`cores`); new fields must be added to `rooms.TransferTelemetry` first (DisallowUnknownFields). Summarize logs with `bun run report:transfers`; benchmark routes with the opt-in `bun run bench:transfer` (`frontend/bench/README.md`).
   - Live-room E2EE is client-side only (`frontend/lib/room-e2ee.ts`): peers commit-then-reveal ECDH keys (`key_commit` -> `key`), the HTTP relay carries AES-GCM frames + sealed metadata, offers/answers carry a DTLS-fingerprint HMAC (`auth`), and users compare a 7-emoji SAS. The server just forwards these fields; never log or inspect them.
   - Optional zero-knowledge Link-Share E2EE is client-side only (`frontend/lib/share-e2ee.ts`, wire-compatible Go implementation in `backend/internal/sharee2ee/` used by `clyp send`/`clyp get`): when enabled, a random 256-bit key stays in the URL `#k=` fragment (never sent to the server). Files stream chunk-by-chunk as framed `CLYPENC1` AES-256-GCM blobs (sealed original filename/MIME; OPFS-backed streaming decrypt on large browser downloads) and notes as `CLYPENC1.` tokens.
   - Cloud S3 downloads are proxied on the app domain (never exposing raw internal S3 URLs directly where proxying is configured).
4. **Frontend Static Export & Mount Path (`frontend/`)**:
   - Built via `bun run build` to `frontend/out/` and bundled into `backend/Dockerfile` (`/app/web`, overridden locally with `CLYP_WEB_DIR=../frontend/out`).
   - Reads API base URL at runtime (`public/clyp-config.json` / `lib/config/runtime-config.ts`) and supports the `/clyp/` subpath mount behind `deploy/nginx/`.
