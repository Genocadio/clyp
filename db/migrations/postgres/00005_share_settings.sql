-- +goose Up
ALTER TABLE shares
    ADD COLUMN pin_hash TEXT NOT NULL DEFAULT '';

ALTER TABLE shares
    ADD COLUMN require_approval BOOLEAN NOT NULL DEFAULT TRUE;

ALTER TABLE shares
    ADD COLUMN download_limit INTEGER;

ALTER TABLE shares
    ADD COLUMN downloads_used INTEGER NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE shares DROP COLUMN downloads_used;
ALTER TABLE shares DROP COLUMN download_limit;
ALTER TABLE shares DROP COLUMN require_approval;
ALTER TABLE shares DROP COLUMN pin_hash;
