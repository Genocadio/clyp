-- +goose Up
ALTER TABLE direct_items
ADD COLUMN recipient_capability_id TEXT NOT NULL DEFAULT '';

CREATE INDEX direct_items_recipient_idx
    ON direct_items (recipient_capability_id, share_id, created_at);

-- +goose Down
DROP INDEX IF EXISTS direct_items_recipient_idx;
ALTER TABLE direct_items DROP COLUMN recipient_capability_id;
