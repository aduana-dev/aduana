-- +goose Up

-- When each app gets a new base image: when it fixes vulnerabilities (fixes), always (every),
-- or only when someone asks (manual). An app without a row has the default, fixes. An app
-- skips one base image, by digest, after it went wrong there or someone turned it down.
CREATE TABLE app_base_updates (
  app_id         uuid PRIMARY KEY REFERENCES apps (id) ON DELETE CASCADE,
  mode           text NOT NULL DEFAULT 'fixes' CHECK (mode IN ('fixes', 'every', 'manual')),
  skipped_digest text NOT NULL DEFAULT '',
  skipped_reason text NOT NULL DEFAULT '' CHECK (skipped_reason IN ('', 'rollback', 'unhealthy', 'not_applied', 'blocked', 'rejected', 'stopped')),
  skipped_at     timestamptz,
  updated_by     uuid REFERENCES users (id) ON DELETE SET NULL,
  updated_at     timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX app_base_updates_skipped ON app_base_updates (skipped_digest) WHERE skipped_digest <> '';
GRANT SELECT, INSERT, UPDATE, DELETE ON app_base_updates TO aduana_app;

-- automatic is a rebase the platform started by itself. outcome is how the app did on the new
-- base image, judged a while after the deploy: an app can look ready for a moment and then
-- crash. replaced is one that can't be told, since something else was deployed.
ALTER TABLE builds
  ADD COLUMN automatic boolean NOT NULL DEFAULT false,
  ADD COLUMN outcome text NOT NULL DEFAULT '' CHECK (outcome IN ('', 'healthy', 'unhealthy', 'not_applied', 'replaced')),
  ADD COLUMN outcome_at timestamptz;
CREATE INDEX builds_rebase ON builds (app_id, created_at DESC) WHERE kind = 'rebase';

-- A base image that breaks several apps pauses automatic updates to it, until an admin
-- resumes them or a newer one comes out.
ALTER TABLE base_images
  ADD COLUMN paused_at timestamptz,
  ADD COLUMN resumed_at timestamptz;

-- Whether base image updates wait for approval, where the environment requires it.
ALTER TABLE environments
  ADD COLUMN approve_base_updates boolean NOT NULL DEFAULT true;

-- +goose Down
ALTER TABLE environments DROP COLUMN approve_base_updates;
ALTER TABLE base_images DROP COLUMN resumed_at, DROP COLUMN paused_at;
DROP INDEX builds_rebase;
ALTER TABLE builds DROP COLUMN outcome_at, DROP COLUMN outcome, DROP COLUMN automatic;
DROP TABLE app_base_updates;
