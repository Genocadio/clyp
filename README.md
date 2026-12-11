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
```

The backend defaults to local SQLite and filesystem storage. Cloud mode uses
PostgreSQL and S3-compatible storage; see [backend/README.md](backend/README.md)
for configuration.

The server requires a frontend static export. Build and start it locally from
the repository root:

```sh
cd frontend && bun install && bun run build
cd ../backend && CLYP_WEB_DIR=../frontend/out go run ./cmd/clyp
```

The production Docker image builds the frontend export itself and copies it
into the image served by the backend. Build it from the repository root:

```sh
docker build -f backend/Dockerfile .
```

The published cloud image is configured for the server's `/clyp/` mount.
Reverse-proxy requirements, including WebSocket upgrades, are documented in
[backend/README.md](backend/README.md).

### Frontend checks

Requires Bun.

```sh
cd frontend
bun install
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

For LAN device testing through a development proxy, set
`CLYP_DEV_ALLOWED_ORIGINS` to the comma-separated hostnames or IPs used by the
devices (for example, `192.168.0.3`) so Next.js allows the development HMR
connection. The development app uses its current origin for WebSocket
signaling; if the API is served on a different origin, set
`NEXT_PUBLIC_CLYP_DEV_API_ORIGIN` to that backend origin. A same-origin proxy
should forward `/v1` HTTP and WebSocket requests to the Go dev server and other
paths to Next.js. Leave both variables unset for normal local development.

### Browser sharing tests

The Playwright suite exercises QR/code room discovery, PIN-gated WebRTC
pairing, host-candidate connectivity, file transfer, refresh recovery, direct
to link conversion, recovery-file management, access approval, and recipient
download. It uses two browser origins on the same machine; this does not
simulate a separate LAN device or an internet/TURN path.

Build and run a disposable local-mode app from the repository root, using an
unused loopback port so the test cannot alter another service:

```sh
docker build -t clyp-sharing-e2e:local -f backend/Dockerfile .
docker run --rm --name clyp-sharing-e2e -p 127.0.0.1:18082:8080 clyp-sharing-e2e:local
```

In another terminal, install Chromium once and run the suite:

```sh
cd frontend
bunx playwright install chromium
CLYP_BASE_URL=http://127.0.0.1:18082 bun run test:e2e
```

Hybrid transfer is not currently exposed by the frontend and is not covered by
the browser suite.
