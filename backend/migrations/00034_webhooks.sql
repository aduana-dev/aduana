-- +goose Up

-- Outbound webhooks. A project's webhooks hear about its deploys: pre_deploy when one
-- starts, post_deploy once it settles. Each event is queued in the same transaction as the
-- change that caused it, then delivered with retries, so none is lost or sent for a change
-- that rolled back.
CREATE TABLE project_webhooks (
  id              uuid PRIMARY KEY,
  project_id      uuid NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
  name            text NOT NULL,
  url             text NOT NULL,
  method          text NOT NULL DEFAULT 'POST' CHECK (method IN ('GET', 'POST', 'PUT', 'PATCH', 'DELETE')),
  -- Query parameters added to the URL, as [{name, value}]. Values may hold placeholders.
  query_params    jsonb NOT NULL DEFAULT '[]',
  -- What to send instead of the event's JSON, with placeholders. Empty sends the event.
  body_template   text NOT NULL DEFAULT '',
  -- Extra headers, [{name, value, secret}], encrypted as a whole since they often carry
  -- credentials. NULL when there are none.
  headers_cipher  bytea,
  headers_dek     bytea,
  secret_cipher   bytea NOT NULL,
  secret_dek      bytea NOT NULL,
  events          text[] NOT NULL CHECK (events <@ ARRAY['pre_deploy', 'post_deploy']::text[]),
  environment_ids uuid[], -- NULL means every environment
  enabled         boolean NOT NULL DEFAULT true,
  created_by      uuid REFERENCES users (id) ON DELETE SET NULL,
  created_at      timestamptz NOT NULL DEFAULT now(),
  updated_at      timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX project_webhooks_project ON project_webhooks (project_id);

-- A deploy run is one deploy of one app from start to finish: a repo app's build and the
-- deploy of what it built are one run. It settles once the workload is healthy, or fails.
CREATE TABLE deploy_runs (
  id             uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  project_id     uuid NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
  environment_id uuid NOT NULL REFERENCES environments (id) ON DELETE CASCADE,
  app_id         uuid NOT NULL REFERENCES apps (id) ON DELETE CASCADE,
  kind           text NOT NULL CHECK (kind IN ('deploy', 'rollback', 'restart', 'stop', 'start')),
  status         text NOT NULL CHECK (status IN ('building', 'awaiting_approval', 'deploying', 'succeeded', 'failed', 'timed_out', 'superseded')),
  build_id       uuid REFERENCES builds (id) ON DELETE SET NULL,
  deployment_id  uuid REFERENCES deployments (id) ON DELETE SET NULL,
  revision       integer,
  triggered_by   uuid REFERENCES users (id) ON DELETE SET NULL,
  error          text NOT NULL DEFAULT '',
  started_at     timestamptz NOT NULL DEFAULT now(),
  finished_at    timestamptz
);
-- Builds run side by side, but only one deploy of an app rolls out at a time: a newer one
-- supersedes it.
CREATE UNIQUE INDEX deploy_runs_deploying ON deploy_runs (app_id) WHERE status = 'deploying';
CREATE INDEX deploy_runs_open ON deploy_runs (status) WHERE status IN ('building', 'awaiting_approval', 'deploying');
CREATE INDEX deploy_runs_app ON deploy_runs (app_id, started_at DESC);

CREATE TABLE webhook_deliveries (
  id              uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  webhook_id      uuid NOT NULL REFERENCES project_webhooks (id) ON DELETE CASCADE,
  run_id          uuid, -- No reference: a delivery outlives the app it was about
  event           text NOT NULL,
  payload         jsonb NOT NULL,
  status          text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'delivered', 'failed')),
  attempts        integer NOT NULL DEFAULT 0,
  next_attempt_at timestamptz NOT NULL DEFAULT now(),
  response_code   integer,
  last_error      text NOT NULL DEFAULT '',
  created_at      timestamptz NOT NULL DEFAULT clock_timestamp(),
  delivered_at    timestamptz
);
CREATE INDEX webhook_deliveries_due ON webhook_deliveries (next_attempt_at) WHERE status = 'pending';
CREATE INDEX webhook_deliveries_webhook ON webhook_deliveries (webhook_id, created_at DESC);

GRANT SELECT, INSERT, UPDATE, DELETE ON project_webhooks, deploy_runs, webhook_deliveries TO aduana_app;

-- +goose Down
DROP TABLE webhook_deliveries, deploy_runs, project_webhooks;
