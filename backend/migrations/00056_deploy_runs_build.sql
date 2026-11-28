-- +goose Up
-- Runs are looked up by their build: the canvas shows how each latest build's deploy went.
CREATE INDEX deploy_runs_build ON deploy_runs (build_id) WHERE build_id IS NOT NULL;

-- +goose Down
DROP INDEX deploy_runs_build;
