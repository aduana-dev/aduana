-- +goose Up

-- One entry per pod: its name, state and whether it runs an old revision, so the UI can
-- show which instance is starting, failing or being replaced.
ALTER TABLE workload_status ADD COLUMN instances jsonb NOT NULL DEFAULT '[]';

-- +goose Down
ALTER TABLE workload_status DROP COLUMN instances;
