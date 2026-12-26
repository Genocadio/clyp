# AGENTS.md — Clyp Operating Contract

File-sharing monorepo: Go 1.27 modular monolith (`backend/`: API + worker, `chi/v5`, WebSockets, PostgreSQL/SQLite via Goose, MinIO/S3 or filesystem) + Next.js 16 / React 19 / TypeScript / Bun static-exported web app (`frontend/`).

## 1. Non-Negotiable Invariants
1. **Local vs. Cloud Parity**: Local mode uses SQLite + local filesystem and must **never** require PostgreSQL, Redis, MinIO, or TURN. Cloud mode uses PostgreSQL + S3/MinIO + PG advisory upload locks (`storage/pglock`), shared PG rate limits (`abuse/postgres.go`), and PG `LISTEN/NOTIFY` signaling (`signaling/postgres_broker.go`).
2. **Three Distinct Session Records**: Never conflate `sessions.Share` (auth/quotas/expiry), `uploads.Upload` (resumable upload state/offset/storage key), and `transfers.Session` (short-lived direct/hybrid negotiation & recipient binding).
3. **Durable Accounting & Security**: Preserve `delivery_reservations` accounting, transactional sender approval & direct completion, one-use transfer ticket hashes, capability/PIN checks, per-share upload deduplication, and signed S3 proxy downloads on the app domain.
4. **Dual-Engine Append-Only Migrations**: Keep `backend/db/migrations/postgres/` and `backend/db/migrations/sqlite/` synchronized for shared schema changes; never edit released migrations.
5. **Static Export & Runtime Config**: `frontend/` builds a static export (`frontend/out/` served by Go `internal/web/` via `CLYP_WEB_DIR`) using runtime config (`public/clyp-config.json`, `lib/config/runtime-config.ts`) and must work under the `/clyp/` mount with same-origin WebSockets.
6. **Smallest Viable Diff**: Touch only files required for the task; never silently drop security checks or edge-case guards.

## 2. Fast Verification (Run Narrowest Scope First)
- **Single Go test**: `cd backend && go test ./internal/<pkg> -run <TestName>`
- **Full backend check**: `cd backend && go vet ./... && go test ./...`
- **Single frontend test**: `cd frontend && bun lib/api/client.test.ts` (or `lib/auth/recovery-file.test.ts`, `lib/format.test.ts`)
- **Frontend typecheck & static build**: `cd frontend && bunx tsc --noEmit` (full build: `bun run build`)
- **Browser E2E (opt-in ONLY—never auto-run)**: `cd frontend && CLYP_BASE_URL=http://127.0.0.1:18082 bun run test:e2e`

## 3. Progressive Context Index (Read ONLY When Relevant)
- **Backend packages, frontend routes/features, deploy paths** → `AI_CONTEXT/PROJECT_MAP.md`
- **Session model, local/cloud storage, WebRTC/signaling, static export flow** → `AI_CONTEXT/ARCHITECTURE.md`
- **Go, Next.js/Bun, testing & deploy conventions** → `AI_CONTEXT/CONVENTIONS.md`
- **Resuming or handing off active work** → `AI_CONTEXT/CURRENT_WORK.md`
- **Heavy root design/plan docs (grep specific headings ONLY—do NOT read in full)**: `FRONTEND_PLAN.md` (55 KB), `TRANSFER_BACKEND_HARDENING_PLAN.md` (27 KB), `PROGRESS.md` (25 KB), `TRANSFER_BACKEND_ARCHITECTURE.md` (18 KB), `TRANSFER_IMPLEMENTATION_PLAN.md` (13 KB).

## 4. Token & Workflow Discipline
- Never read `frontend/node_modules/`, `frontend/.next/`, `frontend/out/`, `frontend/bun.lock`, `frontend/playwright-report/`, `frontend/test-results/`, `backend/go.sum`, `*.db`/`*.sqlite`, real `.env` files (`.env.example` is fine), or dump the heavy root plan docs in full.
- **This applies to shell commands too** (`cat`, `head`, `less`, unfiltered `grep -r`): tool deny-lists only cover file-read tools.
- **No auto-screenshots or browser/Playwright E2E**: Never take screenshots, launch Docker E2E containers, open browser tools, or run `bun run test:e2e` unless explicitly requested; default to Go tests + `bunx tsc --noEmit` / Bun unit tests and state if browser E2E was not run.
- **One home per rule**: Every rule lives in `AGENTS.md` (invariants, commands) or `AI_CONTEXT/` (detail). `.claude/rules/*.md` only point here—edit rules here, not there.
- **Push config & commit message (`push` script)**: Maintain untracked `.push.yml` (create via `push --init` if missing; update `branch:` whenever switching or requesting a new branch—`push` creates it if absent—and add scratch dirs to `exclude:`). After code changes, maintain untracked `AI_CONTEXT/COMMIT_MSG.md` (overwrite if missing or starting with `<!-- COMMITTED:`; update/append new changes if still uncommitted). When asked to commit or push, always use `push` (`push -c` for commit-only, `push` for commit+push)—never raw `git commit`/`git push`.
- Use `code-explorer` for cross-layer discovery and `test-specialist` for verbose Go/Bun/Playwright logs when available; update `AI_CONTEXT/CURRENT_WORK.md` (<= 40 lines, git-ignored) before ending or switching tools.
