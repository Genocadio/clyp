# CONVENTIONS.md — Clyp
<!-- Detail behind AGENTS.md §1. Rules stated there (local/cloud parity, 3 session records, durable
     accounting, dual-engine migrations, static export) are not repeated here. -->

## Go Backend (`backend/`)
- Keep HTTP handlers thin (`internal/http/handlers/`): parse/validate inputs → delegate to domain services (`shares/`, `uploads/service/`, `downloads/service/`, `transfers/`, `access/service/`) → map typed errors to status codes.
- Pass `context.Context` first for all DB/storage/network I/O; wrap errors with `%w` and check with `errors.Is`/`errors.As`; never log secrets, PINs, management keys, capability tokens, or signed S3 URLs.
- Keep `internal/db/postgres` and `internal/db/sqlite` repository behavior aligned via shared `internal/db/repositorytest` tests.
- Add matching Goose SQL migrations in `backend/db/migrations/postgres/` and `backend/db/migrations/sqlite/` whenever schema changes apply to both engines.

## Frontend (`frontend/`)
- Use `bun` for installs, typechecking, unit tests, and builds (`bun.lock` is the active lockfile).
- Keep API request/response types centralized in `frontend/lib/api/types.ts` and client calls in `frontend/lib/api/client.ts`; keep feature UI under `frontend/features/<feature>/`.
- Never hardcode backend hostnames or assume root `/` mount—use `lib/config/runtime-config.ts` and relative/basePath-safe URLs.

## Tests
- Run narrow package tests first (`cd backend && go test ./internal/<pkg> -run <Name>` or `cd frontend && bun lib/.../*.test.ts`); keep unit tests deterministic without requiring live S3/PG/Docker unless explicitly testing cloud integration.
- Add a regression test for every bug fix; Playwright E2E (`bun run test:e2e`) is opt-in only.

## Deploy
- Build `backend/Dockerfile` from repo root (it builds the frontend static export + static Go API and worker binaries into a non-root distroless image).
- Keep reverse-proxy WebSocket upgrade rules and `/clyp/` mount handling intact in `deploy/nginx/` and `deploy/cloud/`; never bake secrets into images or compose files.
