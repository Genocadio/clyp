-- +goose Up
ALTER TABLE transfer_sessions
ADD COLUMN fallback_upload_id TEXT REFERENCES uploads(id) ON DELETE SET NULL;

CREATE INDEX transfer_sessions_fallback_upload_idx
    ON transfer_sessions (fallback_upload_id);

-- +goose Down
DROP INDEX IF EXISTS transfer_sessions_fallback_upload_idx;
ALTER TABLE transfer_sessions DROP COLUMN fallback_upload_id;
