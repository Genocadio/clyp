-- +goose Up
CREATE TABLE transfer_sessions (
    id TEXT PRIMARY KEY,
    share_id TEXT NOT NULL REFERENCES shares(id) ON DELETE CASCADE,
    owner_capability_id TEXT NOT NULL REFERENCES capabilities(id) ON DELETE CASCADE,
    recipient_capability_id TEXT REFERENCES capabilities(id) ON DELETE SET NULL,
    route TEXT NOT NULL,
    relay_only INTEGER NOT NULL DEFAULT 0,
    state TEXT NOT NULL,
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL,
    expires_at INTEGER NOT NULL,
    file_name TEXT,
    file_content_type TEXT,
    file_size INTEGER,
    file_sha256 TEXT,
    direct_item_id TEXT REFERENCES direct_items(id) ON DELETE SET NULL,
    CHECK (route IN ('direct', 'hybrid')),
    CHECK (relay_only IN (0, 1)),
    CHECK (state IN ('pending', 'signaling', 'connected', 'fallback', 'completed', 'cancelled', 'failed', 'expired')),
    CHECK (expires_at > created_at),
    CHECK (
        (file_name IS NULL AND file_content_type IS NULL AND file_size IS NULL AND file_sha256 IS NULL) OR
        (file_name IS NOT NULL AND file_content_type IS NOT NULL AND file_size IS NOT NULL AND
         file_sha256 IS NOT NULL AND length(file_name) > 0 AND length(file_content_type) > 0 AND
         file_size >= 0 AND length(file_sha256) = 64 AND file_sha256 NOT GLOB '*[^0-9a-f]*')
    )
);

CREATE INDEX transfer_sessions_share_idx ON transfer_sessions (share_id, expires_at);
CREATE INDEX transfer_sessions_expiry_idx ON transfer_sessions (expires_at);

CREATE TABLE transfer_join_requests (
    id TEXT PRIMARY KEY,
    transfer_id TEXT NOT NULL REFERENCES transfer_sessions(id) ON DELETE CASCADE,
    capability_id TEXT NOT NULL REFERENCES capabilities(id) ON DELETE CASCADE,
    status TEXT NOT NULL,
    created_at INTEGER NOT NULL,
    expires_at INTEGER NOT NULL,
    decided_at INTEGER,
    CHECK (status IN ('pending', 'approved', 'rejected', 'expired')),
    CHECK (expires_at > created_at),
    CHECK ((status = 'pending' AND decided_at IS NULL) OR (status <> 'pending' AND decided_at IS NOT NULL)),
    UNIQUE (transfer_id, capability_id)
);

CREATE INDEX transfer_join_requests_pending_idx
    ON transfer_join_requests (transfer_id, status, expires_at);
CREATE UNIQUE INDEX transfer_join_requests_approved_idx
    ON transfer_join_requests (transfer_id)
    WHERE status = 'approved';

-- +goose Down
DROP TABLE transfer_join_requests;
DROP TABLE transfer_sessions;
