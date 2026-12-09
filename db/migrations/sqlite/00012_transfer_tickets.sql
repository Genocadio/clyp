-- +goose Up
CREATE TABLE transfer_tickets (
    token_hash TEXT PRIMARY KEY,
    transfer_id TEXT NOT NULL REFERENCES transfer_sessions(id) ON DELETE CASCADE,
    capability_id TEXT NOT NULL,
    share_id TEXT NOT NULL,
    parent_token_hash TEXT NOT NULL,
    role TEXT NOT NULL,
    kind TEXT NOT NULL,
    permission TEXT NOT NULL,
    expires_at INTEGER NOT NULL,
    consumed_at INTEGER,
    CHECK (role IN ('sender', 'recipient')),
    CHECK (consumed_at IS NULL OR consumed_at >= 0)
);

CREATE INDEX transfer_tickets_transfer_idx
    ON transfer_tickets (transfer_id, expires_at);

-- +goose Down
DROP TABLE transfer_tickets;
