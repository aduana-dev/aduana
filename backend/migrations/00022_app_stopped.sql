-- +goose Up

-- When someone shut the app down: every workload runs no instances until it is started
-- again. Deploys still apply its settings, at zero instances.
ALTER TABLE apps ADD COLUMN stopped_at timestamptz;

-- +goose Down
ALTER TABLE apps DROP COLUMN stopped_at;
