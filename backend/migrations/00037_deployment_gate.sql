-- +goose Up

-- What the environment's security gate did with each deploy, so the Deploys tab can say so
-- later. A repo build's own hold is on build_gates; this is the check made as the deploy
-- went out. '': not checked (a restart, a stop, a rollback, or a deploy from before this
-- column). off: the environment had no gate. unchanged: the image didn't change, so there
-- was nothing to check. passed: the new image was scanned and let through.
ALTER TABLE deployments ADD COLUMN gate text NOT NULL DEFAULT ''
  CHECK (gate IN ('', 'off', 'unchanged', 'passed'));

-- Webhook deliveries are listed per deploy run on the Deploys tab.
CREATE INDEX webhook_deliveries_run ON webhook_deliveries (run_id, created_at) WHERE run_id IS NOT NULL;

-- +goose Down
DROP INDEX webhook_deliveries_run;
ALTER TABLE deployments DROP COLUMN gate;
