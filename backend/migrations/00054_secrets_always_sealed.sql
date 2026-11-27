-- +goose Up
-- Every secret is write-only now: its value can be replaced or deleted, never shown again.
ALTER TABLE secrets DROP COLUMN sealed;

-- +goose Down
ALTER TABLE secrets ADD COLUMN sealed boolean NOT NULL DEFAULT true;
