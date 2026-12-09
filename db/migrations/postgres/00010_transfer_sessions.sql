-- +goose Up
CREATE TABLE transfer_sessions (
    id TEXT PRIMARY KEY,
    share_id TEXT NOT NULL REFERENCES shares(id) ON DELETE CASCADE,
    owner_capability_id TEXT NOT NULL REFERENCES capabilities(id) ON DELETE CASCADE,
    recipient_capability_id TEXT REFERENCES capabilities(id) ON DELETE SET NULL,
    route TEXT NOT NULL,
    relay_only BOOLEAN NOT NULL DEFAULT FALSE,
    state TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL,
    expires_at TIMESTAMPTZ NOT NULL,
    file_name TEXT,
    file_content_type TEXT,
    file_size BIGINT,
    file_sha256 TEXT,
    direct_item_id TEXT REFERENCES direct_items(id) ON DELETE SET NULL,
    CONSTRAINT transfer_sessions_route_valid CHECK (route IN ('direct', 'hybrid')),
    CONSTRAINT transfer_sessions_state_valid CHECK (state IN ('pending', 'signaling', 'connected', 'fallback', 'completed', 'cancelled', 'failed', 'expired')),
    CONSTRAINT transfer_sessions_expiry_valid CHECK (expires_at > created_at),
    CONSTRAINT transfer_sessions_file_valid CHECK (
        (file_name IS NULL AND file_content_type IS NULL AND file_size IS NULL AND file_sha256 IS NULL) OR
        (file_name IS NOT NULL AND file_content_type IS NOT NULL AND file_size IS NOT NULL AND
         file_sha256 IS NOT NULL AND length(file_name) > 0 AND length(file_content_type) > 0 AND
         file_size >= 0 AND file_sha256 ~ '^[0-9a-f]{64}$')
    )
);

CREATE INDEX transfer_sessions_share_idx ON transfer_sessions (share_id, expires_at);
CREATE INDEX transfer_sessions_expiry_idx ON transfer_sessions (expires_at);

CREATE TABLE transfer_join_requests (
    id TEXT PRIMARY KEY,
    transfer_id TEXT NOT NULL REFERENCES transfer_sessions(id) ON DELETE CASCADE,
    capability_id TEXT NOT NULL REFERENCES capabilities(id) ON DELETE CASCADE,
    status TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL,
    expires_at TIMESTAMPTZ NOT NULL,
    decided_at TIMESTAMPTZ,
    CONSTRAINT transfer_join_requests_status_valid CHECK (status IN ('pending', 'approved', 'rejected', 'expired')),
    CONSTRAINT transfer_join_requests_expiry_valid CHECK (expires_at > created_at),
    CONSTRAINT transfer_join_requests_decision_valid CHECK (
        (status = 'pending' AND decided_at IS NULL) OR
        (status <> 'pending' AND decided_at IS NOT NULL)
    ),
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
