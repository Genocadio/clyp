# PROJECT_MAP.md — Clyp

## Backend (`backend/`)
| Path | Responsibility | Key Files |
|---|---|---|
| `cmd/clyp/`, `cmd/worker/` | HTTP/WS API server + `clyp send`/`clyp get` CLI entrypoint, and standalone expiration/cleanup worker | `cmd/clyp/main.go`, `cmd/worker/main.go` |
| `internal/cli/`, `sharee2ee/` | Terminal `clyp send`/`clyp get` client and Go `CLYPENC1` streaming E2EE (wire-compatible with browser) | `cli/{client,send,get}.go`, `sharee2ee/sharee2ee.go` |
| `internal/http/` | Chi routes, HTTP/WS handlers, middleware | `routes/`, `handlers/`, `middleware/` |
| `internal/sessions/`, `shares/` | Share aggregate, items, status lifecycle, quotas & share service | `sessions/{share,item,status}.go`, `shares/service.go` |
| `internal/uploads/`, `downloads/` | Resumable upload orchestration, download leases & proxied downloads | `uploads/upload.go`, `uploads/service/`, `downloads/lease.go`, `downloads/service/` |
| `internal/transfers/` | Direct/hybrid transfer sessions, recipient approval & completion | `transfers/session.go`, `transfers/service.go` |
| `internal/signaling/`, `rooms/`, `nearby/` | WebSocket signaling hub, PG `LISTEN/NOTIFY` brokers (`signaling`, `nearby`), QR/PIN rooms & relay (`rooms` state is in-process; room-keyed consistent-hash sticky routing in `deploy/nginx/`) | `signaling/{hub,postgres_broker,websocket}.go`, `rooms/{hub,join,join_events,signal,relay,websocket}.go`, `nearby/{hub,postgres_broker}.go` |
| `internal/lan/`, `damm/` | Local-mode LAN IP discovery, RFC 6762 mDNS/DNS-SD responder (with NSEC & probing), terminal QR, self-signed TLS (never in cloud mode), Damm check digit | `lan/{addrs,mdns,qr,tls}.go` (wired in `cmd/clyp/lan.go`), `damm/damm.go` |
| `internal/access/`, `capabilities/`, `abuse/` | Share codes, PINs, capability tokens, local & PG-shared rate limits | `access/{code,pin}.go`, `capabilities/capability.go`, `abuse/{limiter,postgres}.go` |
| `internal/storage/` | Filesystem & S3/MinIO adapters, storage factory, PG advisory upload locks | `storage.go`, `factory/`, `filesystem/`, `s3/`, `pglock/` |
| `internal/db/` & `db/migrations/` | Dual PostgreSQL + SQLite repositories and Goose SQL migrations | `internal/db/{postgres,sqlite,repositorytest}/`, `db/migrations/{postgres,sqlite}/` |
| `internal/expiration/`, `turn/`, `metrics/`, `web/`, `config/` | Background sweeps, TURN credentials, metrics, static SPA server, env config | `expiration/runner.go`, `turn/credentials.go`, `web/static.go`, `config/config.go` |

## Frontend (`frontend/`)
| Path | Responsibility | Key Files |
|---|---|---|
| `app/` | Next.js 16 App Router pages (static export) | `page.tsx`, `create/`, `receive/`, `manage/`, `s/`, `help/`, `privacy/`, `offline/` |
| `features/` | Feature-sliced UI & state hooks | `home/`, `create/` (`use-live-room.ts`, `share-session-helpers.ts`, `live-room/` modules: `peer-connection.ts`, `peer-security-controller.ts`, `datachannel-transfer.ts`, `relay-transfer.ts`, `room-header.tsx`, `room-dialogs.tsx`, `room-activity-helpers.ts`), `access/` (incl. E2EE decrypt & download-all ZIP), `manage/`, `uploads/`, `help/`, `offline/` (serverless QR-paired WebRTC) |
| `lib/` | API client, auth/recovery file, runtime config, OPFS/SHA-256 session storage, nearby, ZIP writer, transfer-rate meter, share-target intake | `lib/api/{client,types}.ts`, `lib/auth/recovery-file.ts`, `lib/config/runtime-config.ts`, `lib/session/`, `lib/nearby/` |
| `components/` | Shared layout, providers, Base UI / shadcn primitives | `components/layout/`, `components/ui/`, `components/providers.tsx` |
| `lib/room-e2ee.ts`, `lib/share-e2ee.ts`, `lib/sas.ts`, `lib/offline-signal.ts`, `lib/use-wake-lock.ts`, `lib/dropped-files.ts` | Live-room relay E2EE, streaming link-share E2EE (`CLYPENC1`, `#k=`), emoji SAS, compact offline QR codec, Screen Wake Lock, recursive folder drop | unit tests beside each |
| `public/sw.js`, `public/site.webmanifest` | Service worker: share target + offline shell (only `offline/` and hashed `_next/static`), relative PWA manifest |
| `e2e/` | Playwright multi-origin sharing E2E suite | `playwright.config.ts`, `e2e/` |

## Deploy & Docs
- `backend/Dockerfile` (multi-stage frontend export + static Go API/worker binaries in non-root distroless image)
- `deploy/cloud/`, `deploy/nginx/`, `deploy/scripts/`
- `README.md`, `backend/README.md`, `backend/db/README.md`, `docs/REAL_DEVICE_CHECKLIST.md`

## Do-Not-Read / Heavy Paths
- `frontend/node_modules/`, `frontend/.next/`, `frontend/out/`, `frontend/bun.lock`, `frontend/playwright-report/`, `frontend/test-results/`, `backend/go.sum`, `*.db`, `*.sqlite`
- Large root plans (grep specific heading only—never read in full): `FRONTEND_PLAN.md` (55 KB), `TRANSFER_BACKEND_HARDENING_PLAN.md` (27 KB), `PROGRESS.md` (25 KB), `TRANSFER_BACKEND_ARCHITECTURE.md` (18 KB), `TRANSFER_IMPLEMENTATION_PLAN.md` (13 KB).
