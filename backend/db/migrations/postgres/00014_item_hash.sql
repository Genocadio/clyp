-- +goose Up
ALTER TABLE items
ADD COLUMN sha256 TEXT NOT NULL DEFAULT '';

CREATE INDEX items_share_sha256_idx
    ON items (share_id, sha256)
    WHERE sha256 <> '';

-- +goose Down
DROP INDEX IF EXISTS items_share_sha256_idx;
ALTER TABLE items DROP COLUMN sha256;
