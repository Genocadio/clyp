-- +goose Up
ALTER TABLE shares
    ADD COLUMN requested_lifetime BIGINT NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE shares
    DROP COLUMN requested_lifetime;
