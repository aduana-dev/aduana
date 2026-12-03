-- +goose Up
-- The shared Gateway's status as the cluster's agent last reported it: whether it is
-- programmed and the addresses DNS for the cluster's domains has to point at.
ALTER TABLE clusters ADD COLUMN gateway_status jsonb, ADD COLUMN gateway_status_at timestamptz;

-- +goose Down
ALTER TABLE clusters DROP COLUMN gateway_status, DROP COLUMN gateway_status_at;
