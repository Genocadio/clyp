-- +goose Up
CREATE TABLE delivery_reservations (
    id TEXT PRIMARY KEY,
    share_id TEXT NOT NULL REFERENCES shares(id) ON DELETE CASCADE,
    item_id TEXT REFERENCES items(id) ON DELETE CASCADE,
    transfer_id TEXT,
    route TEXT NOT NULL,
    capability_id TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL,
    expires_at TIMESTAMPTZ NOT NULL,
    completed_at TIMESTAMPTZ,
    released_at TIMESTAMPTZ,
    CONSTRAINT delivery_reservations_route_valid CHECK (route IN ('server', 'direct')),
    CONSTRAINT delivery_reservations_target_valid CHECK (
        (route = 'direct' AND transfer_id IS NOT NULL) OR
        (route = 'server' AND (item_id IS NOT NULL OR transfer_id IS NOT NULL))
    ),
    CONSTRAINT delivery_reservations_status_valid CHECK (status IN ('ACTIVE', 'COMPLETED', 'RELEASED', 'EXPIRED')),
    CONSTRAINT delivery_reservations_expiry_valid CHECK (expires_at > created_at),
    CONSTRAINT delivery_reservations_completed_valid CHECK (status <> 'COMPLETED' OR completed_at IS NOT NULL),
    CONSTRAINT delivery_reservations_released_valid CHECK (status <> 'RELEASED' OR released_at IS NOT NULL)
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
    created_at TIMESTAMPTZ NOT NULL,
    expires_at TIMESTAMPTZ NOT NULL,
    completed_at TIMESTAMPTZ,
    released_at TIMESTAMPTZ,
    CONSTRAINT download_leases_status_valid CHECK (status IN ('ACTIVE', 'COMPLETED', 'RELEASED', 'EXPIRED')),
    CONSTRAINT download_leases_expiry_valid CHECK (expires_at > created_at),
    CONSTRAINT download_leases_completed_valid CHECK (status <> 'COMPLETED' OR completed_at IS NOT NULL),
    CONSTRAINT download_leases_released_valid CHECK (status <> 'RELEASED' OR released_at IS NOT NULL)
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
