# Clyp

Clyp is a file-sharing monorepo with a Go backend and a Next.js web frontend.

## Repository layout

- `backend/` — API, background worker, PostgreSQL/SQLite persistence, and
  S3-compatible storage.
- `frontend/` — Next.js web application.

## Development

### Backend

Requires Go 1.27 or later.

```sh
cd backend
go test ./...
go vet ./...
go run ./cmd/clyp
```

The backend defaults to local SQLite and filesystem storage. Cloud mode uses
PostgreSQL and S3-compatible storage; see [backend/README.md](backend/README.md)
for configuration.

Build the backend container from the repository root with:

```sh
docker build -f backend/Dockerfile backend
```

### Frontend

Requires Bun.

```sh
cd frontend
bun install
bun run dev
bunx tsc --noEmit
```

Focused frontend checks can also be run with Bun:

```sh
bun lib/api/client.test.ts
bun lib/auth/recovery-file.test.ts
bun lib/format.test.ts
```

The frontend reads its API base URL from its runtime configuration; see
`frontend/`.
