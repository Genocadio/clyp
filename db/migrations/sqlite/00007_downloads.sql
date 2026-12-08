-- +goose Up
CREATE TABLE download_leases (
    id TEXT PRIMARY KEY,
    share_id TEXT NOT NULL REFERENCES shares(id) ON DELETE CASCADE,
    item_id TEXT NOT NULL REFERENCES items(id) ON DELETE CASCADE,
    capability_id TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL,
    created_at INTEGER NOT NULL,
    expires_at INTEGER NOT NULL,
    completed_at INTEGER,
    released_at INTEGER,
    CHECK (status IN ('ACTIVE', 'COMPLETED', 'RELEASED', 'EXPIRED')),
    CHECK (expires_at > created_at),
    CHECK (status <> 'COMPLETED' OR completed_at IS NOT NULL),
    CHECK (status <> 'RELEASED' OR released_at IS NOT NULL)
);

CREATE INDEX download_leases_share_idx ON download_leases (share_id, status, expires_at);
CREATE INDEX download_leases_expiry_idx ON download_leases (expires_at);

-- +goose Down
DROP TABLE download_leases;
