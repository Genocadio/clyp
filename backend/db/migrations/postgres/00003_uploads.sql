-- +goose Up
CREATE TABLE uploads (
    id TEXT PRIMARY KEY,
    share_id TEXT NOT NULL REFERENCES shares(id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    content_type TEXT NOT NULL DEFAULT '',
    size BIGINT NOT NULL,
    uploaded_bytes BIGINT NOT NULL DEFAULT 0,
    storage_key TEXT NOT NULL UNIQUE,
    status TEXT NOT NULL,
    item_id TEXT,
    created_at TIMESTAMPTZ NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL,
    completed_at TIMESTAMPTZ,
    CHECK (size >= 0),
    CHECK (uploaded_bytes >= 0 AND uploaded_bytes <= size),
    CHECK (status IN ('IN_PROGRESS', 'COMPLETED', 'ABORTED')),
    CHECK ((status = 'COMPLETED') = (completed_at IS NOT NULL)),
    CHECK ((status = 'COMPLETED') = (item_id IS NOT NULL)),
    CHECK (uploaded_bytes = size OR status <> 'COMPLETED')
);

CREATE INDEX uploads_share_idx ON uploads (share_id, status, created_at, id);

-- +goose Down
DROP TABLE uploads;
