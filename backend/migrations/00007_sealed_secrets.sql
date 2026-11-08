-- +goose Up

-- A sealed secret can be replaced or deleted, but its value is never shown again, not even
-- to the people who may set it. Secrets set before this existed were write-only, so they
-- start sealed and keep that promise.
ALTER TABLE secrets ADD COLUMN sealed boolean NOT NULL DEFAULT false;
UPDATE secrets SET sealed = true;

-- +goose Down
ALTER TABLE secrets DROP COLUMN sealed;
