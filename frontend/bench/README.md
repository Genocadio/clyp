# Transfer benchmark (opt-in)

Real-browser measurements of live-room transfers by route. It is **not** part
of `bun run test` or `bun run test:e2e`; run it only on purpose, against a
local server (it refuses other hosts unless `BENCH_ALLOW_REMOTE=1`, because
every run moves `BENCH_MB` through the server).

```bash
cd frontend
CLYP_BASE_URL=http://127.0.0.1:18082 bun run bench:transfer
BENCH_ROUTES=lan,relay BENCH_MB=1024 BENCH_RUNS=3 BENCH_OUT=../bench-results.json \
  CLYP_BASE_URL=http://127.0.0.1:18082 bun run bench:transfer
```

| Setting        | Default            | Meaning                                              |
| -------------- | ------------------ | ---------------------------------------------------- |
| `BENCH_ROUTES` | `lan,relay,upload` | Any of `lan`, `relay`, `turn`, `upload`              |
| `BENCH_MB`     | `256`              | File size (random bytes, 1–4096)                     |
| `BENCH_RUNS`   | `1`                | Runs per route                                       |
| `BENCH_OUT`    | —                  | Also write the results as JSON to this path          |

Routes:

- **lan**: direct WebRTC between two isolated Chromium profiles on this machine
  (host candidates). It measures the browsers, the code and the disk, not a real LAN.
- **relay**: ICE is forced to relay-only with no servers, so WebRTC cannot
  connect and the app falls back to the HTTP relay (after its fallback delay,
  which counts against "wall MB/s" but not "send MB/s").
- **turn**: relay-only ICE through the server's TURN configuration. Without
  TURN the run reports the route it fell back to (column "used").
- **upload**: a direct transfer, then "Create share link"; times the link-share
  upload (`PATCH /v1/uploads`) on its own.

Remote direct WebRTC (two different networks) cannot be reproduced on one
machine; measure it on real devices and read the server logs.

Columns: "send MB/s" is the sender's send time (hashing excluded), "stored
MB/s" is the receiver's first byte to stored, "wall MB/s" is file chosen to
received (includes set-up and hashing). "write ms" is time spent waiting on
storage, "verify ms" the final integrity check, "cpu %" main-thread busy time
over the run (100 = one core). Chrome's own network and decoding threads are
not included.

## Real transfers

Every client reports telemetry to the server log. To compare routes from real use:

```bash
docker compose logs api | bun run report:transfers
bun run report:transfers -- server.log --min-mb 32 --json
```
