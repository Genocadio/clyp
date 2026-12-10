-- +goose Up
CREATE TABLE shares (
    id TEXT PRIMARY KEY,
    status TEXT NOT NULL,
    version INTEGER NOT NULL,
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL,
    upload_deadline INTEGER NOT NULL,
    activated_at INTEGER,
    expires_at INTEGER,
    max_expires_at INTEGER,
    terminated_at INTEGER,
    CHECK (version > 0),
    CHECK (status IN (
        'CREATED', 'UPLOADING', 'ACTIVE', 'FAILED', 'CANCELLED',
        'CLOSED', 'REVOKED', 'EXPIRED', 'DELETED'
    )),
    CHECK (upload_deadline > created_at),
    CHECK (expires_at IS NULL OR max_expires_at IS NOT NULL)
);

CREATE INDEX shares_expiry_idx ON shares (status, expires_at);

CREATE TABLE items (
    id TEXT PRIMARY KEY,
    share_id TEXT NOT NULL REFERENCES shares(id) ON DELETE CASCADE,
    kind TEXT NOT NULL,
    name TEXT NOT NULL DEFAULT '',
    content_type TEXT NOT NULL DEFAULT '',
    size INTEGER NOT NULL,
    storage_key TEXT NOT NULL DEFAULT '',
    text_content TEXT NOT NULL DEFAULT '',
    created_at INTEGER NOT NULL,
    CHECK (kind IN ('file', 'text')),
    CHECK (size >= 0),
    CHECK (
        (kind = 'file' AND name <> '' AND storage_key <> '' AND text_content = '')
        OR
        (kind = 'text' AND storage_key = '' AND text_content <> '')
    )
);

CREATE INDEX items_share_idx ON items (share_id, created_at, id);

-- +goose Down
DROP TABLE items;
DROP TABLE shares;
