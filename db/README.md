# Database

PostgreSQL (Cloud) and SQLite (Local) must implement the same domain invariants,
but they do not need identical SQL or locking strategies.

- `migrations/postgres` and `migrations/sqlite` hold goose migrations using
  `-- +goose Up` / `-- +goose Down` annotations, named
  `NNNNN_short_description.sql`.
- `queries/postgres` and `queries/sqlite` hold sqlc query files.
- Generated code is written to `internal/db/postgres` and
  `internal/db/sqlite`.

Repository interfaces live with their domain packages. A shared conformance
suite must run against both implementations, including concurrency and
partial-failure cases.
