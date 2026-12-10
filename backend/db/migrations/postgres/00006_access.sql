-- +goose Up
CREATE TABLE access_codes (
    id TEXT PRIMARY KEY,
    share_id TEXT NOT NULL REFERENCES shares(id) ON DELETE CASCADE,
    key_version INTEGER NOT NULL,
    lookup_hash TEXT NOT NULL UNIQUE,
    created_at TIMESTAMPTZ NOT NULL,
    expires_at TIMESTAMPTZ NOT NULL,
    revoked_at TIMESTAMPTZ,
    CONSTRAINT access_codes_key_version_valid CHECK (key_version > 0),
    CONSTRAINT access_codes_expiry_valid CHECK (expires_at > created_at)
);

CREATE INDEX access_codes_share_idx ON access_codes (share_id, expires_at);
CREATE INDEX access_codes_expiry_idx ON access_codes (expires_at);

CREATE TABLE access_requests (
    id TEXT PRIMARY KEY,
    share_id TEXT NOT NULL REFERENCES shares(id) ON DELETE CASCADE,
    code_id TEXT NOT NULL REFERENCES access_codes(id) ON DELETE CASCADE,
    status TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL,
    expires_at TIMESTAMPTZ NOT NULL,
    decided_at TIMESTAMPTZ,
    consumed_at TIMESTAMPTZ,
    CONSTRAINT access_requests_status_valid CHECK (status IN ('PENDING', 'APPROVED', 'REJECTED', 'CONSUMED', 'EXPIRED')),
    CONSTRAINT access_requests_expiry_valid CHECK (expires_at > created_at),
    CONSTRAINT access_requests_decided_valid CHECK (status NOT IN ('APPROVED', 'REJECTED') OR decided_at IS NOT NULL),
    CONSTRAINT access_requests_consumed_valid CHECK (status <> 'CONSUMED' OR consumed_at IS NOT NULL)
);

CREATE INDEX access_requests_code_idx ON access_requests (code_id, status, created_at);
CREATE INDEX access_requests_share_idx ON access_requests (share_id, status);
CREATE INDEX access_requests_expiry_idx ON access_requests (expires_at);

-- +goose Down
DROP TABLE access_requests;
DROP TABLE access_codes;
