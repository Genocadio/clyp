-- +goose Up
CREATE TABLE transfer_tickets (
    token_hash BYTEA PRIMARY KEY,
    transfer_id TEXT NOT NULL REFERENCES transfer_sessions(id) ON DELETE CASCADE,
    capability_id TEXT NOT NULL,
    share_id TEXT NOT NULL,
    parent_token_hash BYTEA NOT NULL,
    role TEXT NOT NULL,
    kind TEXT NOT NULL,
    permission TEXT NOT NULL,
    expires_at TIMESTAMPTZ NOT NULL,
    consumed_at TIMESTAMPTZ,
    CHECK (role IN ('sender', 'recipient'))
);

CREATE INDEX transfer_tickets_transfer_idx
    ON transfer_tickets (transfer_id, expires_at);

-- +goose Down
DROP TABLE transfer_tickets;
