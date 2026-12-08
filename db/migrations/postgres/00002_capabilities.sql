-- +goose Up
CREATE TABLE capabilities (
    id TEXT PRIMARY KEY,
    share_id TEXT NOT NULL REFERENCES shares(id) ON DELETE CASCADE,
    kind TEXT NOT NULL,
    permissions TEXT NOT NULL,
    token_hash BYTEA NOT NULL UNIQUE,
    created_at TIMESTAMPTZ NOT NULL,
    expires_at TIMESTAMPTZ NOT NULL,
    uses_left INTEGER,
    revoked_at TIMESTAMPTZ,
    CONSTRAINT capabilities_kind_valid CHECK (kind IN (
        'management', 'recipient', 'participant', 'upload', 'download', 'pairing'
    )),
    CONSTRAINT capabilities_expiry_valid CHECK (expires_at > created_at),
    CONSTRAINT capabilities_uses_valid CHECK (uses_left IS NULL OR uses_left >= 0),
    CONSTRAINT capabilities_revocation_valid CHECK (revoked_at IS NULL OR revoked_at >= created_at)
);

CREATE INDEX capabilities_share_idx ON capabilities (share_id);

-- +goose Down
DROP TABLE capabilities;
