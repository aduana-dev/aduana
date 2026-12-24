-- +goose Up
-- Every canvas refresh reads each app's last deploy that succeeded.
CREATE INDEX deploy_runs_live ON deploy_runs (environment_id, app_id, finished_at DESC)
  WHERE status = 'succeeded' AND kind IN ('deploy', 'rollback');

-- +goose Down
DROP INDEX deploy_runs_live;
