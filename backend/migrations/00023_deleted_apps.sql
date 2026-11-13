-- +goose Up

-- Apps deleted in the last days, kept whole so a deletion can be undone. The snapshot
-- holds the app's rows as they were: settings, revisions, sealed secret versions (still
-- encrypted, as in secret_versions), repo link, custom domains, deploy history and
-- rollout. A job removes snapshots past their retention.
CREATE TABLE deleted_apps (
  app_id         uuid PRIMARY KEY,
  environment_id uuid NOT NULL REFERENCES environments (id) ON DELETE CASCADE,
  name           text NOT NULL,
  snapshot       jsonb NOT NULL,
  deleted_by     uuid REFERENCES users (id) ON DELETE SET NULL,
  deleted_at     timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX deleted_apps_environment ON deleted_apps (environment_id, deleted_at DESC);

GRANT SELECT, INSERT, DELETE ON deleted_apps TO aduana_app;

-- +goose Down
DROP TABLE deleted_apps;
