-- +goose Up
CREATE TABLE shares (
    id TEXT PRIMARY KEY,
    status TEXT NOT NULL,
    version BIGINT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL,
    upload_deadline TIMESTAMPTZ NOT NULL,
    activated_at TIMESTAMPTZ,
    expires_at TIMESTAMPTZ,
    max_expires_at TIMESTAMPTZ,
    terminated_at TIMESTAMPTZ,
    CONSTRAINT shares_version_positive CHECK (version > 0),
    CONSTRAINT shares_status_valid CHECK (status IN (
        'CREATED', 'UPLOADING', 'ACTIVE', 'FAILED', 'CANCELLED',
        'CLOSED', 'REVOKED', 'EXPIRED', 'DELETED'
    )),
    CONSTRAINT shares_upload_deadline_valid CHECK (upload_deadline > created_at),
    CONSTRAINT shares_lifetime_fields_valid CHECK (expires_at IS NULL OR max_expires_at IS NOT NULL)
);

CREATE INDEX shares_expiry_idx ON shares (expires_at)
WHERE status = 'ACTIVE';

CREATE TABLE items (
    id TEXT PRIMARY KEY,
    share_id TEXT NOT NULL REFERENCES shares(id) ON DELETE CASCADE,
    kind TEXT NOT NULL,
    name TEXT NOT NULL DEFAULT '',
    content_type TEXT NOT NULL DEFAULT '',
    size BIGINT NOT NULL,
    storage_key TEXT NOT NULL DEFAULT '',
    text_content TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL,
    CONSTRAINT items_kind_valid CHECK (kind IN ('file', 'text')),
    CONSTRAINT items_size_valid CHECK (size >= 0),
    CONSTRAINT items_content_valid CHECK (
        (kind = 'file' AND name <> '' AND storage_key <> '' AND text_content = '')
        OR
        (kind = 'text' AND storage_key = '' AND text_content <> '')
    )
);

CREATE INDEX items_share_idx ON items (share_id, created_at, id);

-- +goose Down
DROP TABLE items;
DROP TABLE shares;
