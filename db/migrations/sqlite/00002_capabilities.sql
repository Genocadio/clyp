-- +goose Up
CREATE TABLE capabilities (
    id TEXT PRIMARY KEY,
    share_id TEXT NOT NULL REFERENCES shares(id) ON DELETE CASCADE,
    kind TEXT NOT NULL,
    permissions TEXT NOT NULL,
    token_hash BLOB NOT NULL UNIQUE,
    created_at INTEGER NOT NULL,
    expires_at INTEGER NOT NULL,
    uses_left INTEGER,
    revoked_at INTEGER,
    CHECK (kind IN (
        'management', 'recipient', 'participant', 'upload', 'download', 'pairing'
    )),
    CHECK (expires_at > created_at),
    CHECK (uses_left IS NULL OR uses_left >= 0),
    CHECK (revoked_at IS NULL OR revoked_at >= created_at)
);

CREATE INDEX capabilities_share_idx ON capabilities (share_id);

-- +goose Down
DROP TABLE capabilities;
