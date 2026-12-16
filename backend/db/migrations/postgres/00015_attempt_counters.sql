-- +goose Up
CREATE TABLE attempt_counters (
    key TEXT PRIMARY KEY,
    window_start TIMESTAMPTZ NOT NULL,
    attempts INTEGER NOT NULL DEFAULT 0,
    failures INTEGER NOT NULL DEFAULT 0,
    delay_until TIMESTAMPTZ,
    retain_until TIMESTAMPTZ NOT NULL,
    CHECK (attempts >= 0),
    CHECK (failures >= 0)
);

CREATE INDEX attempt_counters_retain_idx ON attempt_counters (retain_until);

-- +goose Down
DROP TABLE attempt_counters;
