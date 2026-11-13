-- +goose Up

-- The revision a blue/green workload runs, as its agent reports it, so a rollout only
-- trusts a status that is about the revision it waits for.
ALTER TABLE workload_status ADD COLUMN revision integer NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE workload_status DROP COLUMN revision;
