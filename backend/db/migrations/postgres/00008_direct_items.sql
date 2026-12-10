-- +goose Up
CREATE TABLE direct_items (
    id TEXT PRIMARY KEY,
    share_id TEXT NOT NULL REFERENCES shares(id) ON DELETE CASCADE,
    transfer_id TEXT NOT NULL UNIQUE,
    name TEXT NOT NULL,
    content_type TEXT NOT NULL,
    size BIGINT NOT NULL,
    sha256 TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL,
    CONSTRAINT direct_items_name_valid CHECK (length(name) > 0),
    CONSTRAINT direct_items_size_valid CHECK (size >= 0),
    CONSTRAINT direct_items_sha256_valid CHECK (sha256 ~ '^[0-9a-f]{64}$')
);

CREATE INDEX direct_items_share_idx ON direct_items (share_id, created_at, id);

-- +goose Down
DROP TABLE direct_items;
