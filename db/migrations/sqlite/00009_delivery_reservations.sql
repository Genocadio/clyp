-- +goose Up
CREATE TABLE delivery_reservations (
    id TEXT PRIMARY KEY,
    share_id TEXT NOT NULL REFERENCES shares(id) ON DELETE CASCADE,
    item_id TEXT REFERENCES items(id) ON DELETE CASCADE,
    transfer_id TEXT,
    route TEXT NOT NULL,
    capability_id TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL,
    created_at INTEGER NOT NULL,
    expires_at INTEGER NOT NULL,
    completed_at INTEGER,
    released_at INTEGER,
    CHECK (route IN ('server', 'direct')),
    CHECK ((route = 'direct' AND transfer_id IS NOT NULL) OR
           (route = 'server' AND (item_id IS NOT NULL OR transfer_id IS NOT NULL))),
    CHECK (status IN ('ACTIVE', 'COMPLETED', 'RELEASED', 'EXPIRED')),
    CHECK (expires_at > created_at),
    CHECK (status <> 'COMPLETED' OR completed_at IS NOT NULL),
    CHECK (status <> 'RELEASED' OR released_at IS NOT NULL)
);

INSERT INTO delivery_reservations (
    id, share_id, item_id, transfer_id, route, capability_id, status,
    created_at, expires_at, completed_at, released_at
)
SELECT id, share_id, item_id, NULL, 'server', capability_id, status,
       created_at, expires_at, completed_at, released_at
FROM download_leases;

CREATE INDEX delivery_reservations_share_idx
    ON delivery_reservations (share_id, status, expires_at);
CREATE INDEX delivery_reservations_expiry_idx
    ON delivery_reservations (expires_at);
CREATE UNIQUE INDEX delivery_reservations_transfer_idx
    ON delivery_reservations (transfer_id)
    WHERE transfer_id IS NOT NULL;

DROP TABLE download_leases;

-- +goose Down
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

INSERT INTO download_leases (
    id, share_id, item_id, capability_id, status, created_at, expires_at,
    completed_at, released_at
)
SELECT id, share_id, item_id, capability_id, status, created_at, expires_at,
       completed_at, released_at
FROM delivery_reservations
WHERE route = 'server' AND item_id IS NOT NULL;

DROP TABLE delivery_reservations;

CREATE INDEX download_leases_share_idx ON download_leases (share_id, status, expires_at);
CREATE INDEX download_leases_expiry_idx ON download_leases (expires_at);
