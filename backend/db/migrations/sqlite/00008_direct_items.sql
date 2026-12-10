-- +goose Up
CREATE TABLE direct_items (
    id TEXT PRIMARY KEY,
    share_id TEXT NOT NULL REFERENCES shares(id) ON DELETE CASCADE,
    transfer_id TEXT NOT NULL UNIQUE,
    name TEXT NOT NULL,
    content_type TEXT NOT NULL,
    size INTEGER NOT NULL,
    sha256 TEXT NOT NULL,
    created_at INTEGER NOT NULL,
    CHECK (length(name) > 0),
    CHECK (size >= 0),
    CHECK (length(sha256) = 64 AND sha256 NOT GLOB '*[^0-9a-f]*')
);

CREATE INDEX direct_items_share_idx ON direct_items (share_id, created_at, id);

-- +goose Down
DROP TABLE direct_items;
