-- +goose Up
CREATE TABLE access_codes (
    id TEXT PRIMARY KEY,
    share_id TEXT NOT NULL REFERENCES shares(id) ON DELETE CASCADE,
    key_version INTEGER NOT NULL,
    lookup_hash TEXT NOT NULL UNIQUE,
    created_at INTEGER NOT NULL,
    expires_at INTEGER NOT NULL,
    revoked_at INTEGER,
    CHECK (key_version > 0),
    CHECK (expires_at > created_at)
);

CREATE INDEX access_codes_share_idx ON access_codes (share_id, expires_at);
CREATE INDEX access_codes_expiry_idx ON access_codes (expires_at);

CREATE TABLE access_requests (
    id TEXT PRIMARY KEY,
    share_id TEXT NOT NULL REFERENCES shares(id) ON DELETE CASCADE,
    code_id TEXT NOT NULL REFERENCES access_codes(id) ON DELETE CASCADE,
    status TEXT NOT NULL,
    created_at INTEGER NOT NULL,
    expires_at INTEGER NOT NULL,
    decided_at INTEGER,
    consumed_at INTEGER,
    CHECK (status IN ('PENDING', 'APPROVED', 'REJECTED', 'CONSUMED', 'EXPIRED')),
    CHECK (expires_at > created_at),
    CHECK (status NOT IN ('APPROVED', 'REJECTED') OR decided_at IS NOT NULL),
    CHECK (status <> 'CONSUMED' OR consumed_at IS NOT NULL)
);

CREATE INDEX access_requests_code_idx ON access_requests (code_id, status, created_at);
CREATE INDEX access_requests_share_idx ON access_requests (share_id, status);
CREATE INDEX access_requests_expiry_idx ON access_requests (expires_at);

-- +goose Down
DROP TABLE access_requests;
DROP TABLE access_codes;
