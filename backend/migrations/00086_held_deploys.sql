-- +goose Up

-- A deploy someone asked for that waits for the scan of an image it brings in. It goes out by
-- itself once the app's security gate lets every image through. apps maps each app it ships
-- to the revision it had when asked for: if any of them changes, the deploy is cancelled,
-- since nobody asked for what it would ship now. app_id is set when only that app was
-- deployed. fingerprint is the whole environment's, for when the deploy needs approval.
--
-- waiting: held. deployed, requested: went out, or asks for approval. blocked: the gate
-- refused an image. failed: it couldn't be shipped. cancelled: the changes moved on, or
-- someone called it off. reason says why for the last three.
CREATE TABLE held_deploys (
  id             uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  environment_id uuid NOT NULL REFERENCES environments (id) ON DELETE CASCADE,
  app_id         uuid REFERENCES apps (id) ON DELETE CASCADE,
  apps           jsonb NOT NULL,
  fingerprint    text NOT NULL,
  message        text NOT NULL DEFAULT '',
  requested_by   uuid REFERENCES users (id) ON DELETE SET NULL,
  automatic      boolean NOT NULL DEFAULT false, -- By auto-deploy, so nobody asked for it
  status         text NOT NULL DEFAULT 'waiting' CHECK (status IN ('waiting', 'deployed', 'requested', 'blocked', 'failed', 'cancelled')),
  reason         text NOT NULL DEFAULT '',
  created_at     timestamptz NOT NULL DEFAULT now(),
  ended_at       timestamptz
);
CREATE INDEX held_deploys_environment ON held_deploys (environment_id, created_at DESC);
CREATE INDEX held_deploys_waiting ON held_deploys (created_at) WHERE status = 'waiting';

GRANT SELECT, INSERT, UPDATE, DELETE ON held_deploys TO aduana_app;

-- +goose Down
DROP TABLE held_deploys;
