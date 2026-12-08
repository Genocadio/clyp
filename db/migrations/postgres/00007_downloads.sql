-- +goose Up
CREATE TABLE download_leases (
    id TEXT PRIMARY KEY,
    share_id TEXT NOT NULL REFERENCES shares(id) ON DELETE CASCADE,
    item_id TEXT NOT NULL REFERENCES items(id) ON DELETE CASCADE,
    capability_id TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL,
    expires_at TIMESTAMPTZ NOT NULL,
    completed_at TIMESTAMPTZ,
    released_at TIMESTAMPTZ,
    CONSTRAINT download_leases_status_valid CHECK (status IN ('ACTIVE', 'COMPLETED', 'RELEASED', 'EXPIRED')),
    CONSTRAINT download_leases_expiry_valid CHECK (expires_at > created_at),
    CONSTRAINT download_leases_completed_valid CHECK (status <> 'COMPLETED' OR completed_at IS NOT NULL),
    CONSTRAINT download_leases_released_valid CHECK (status <> 'RELEASED' OR released_at IS NOT NULL)
);

CREATE INDEX download_leases_share_idx ON download_leases (share_id, status, expires_at);
CREATE INDEX download_leases_expiry_idx ON download_leases (expires_at);

-- +goose Down
DROP TABLE download_leases;
