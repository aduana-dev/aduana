-- +goose Up

-- state: added and removing are pending changes; live is what the cluster enforces.
CREATE TABLE connections (
  id             uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  environment_id uuid NOT NULL REFERENCES environments (id) ON DELETE CASCADE,
  from_app_id    uuid NOT NULL REFERENCES apps (id) ON DELETE CASCADE,
  to_app_id      uuid NOT NULL REFERENCES apps (id) ON DELETE CASCADE,
  state          text NOT NULL DEFAULT 'added' CHECK (state IN ('added', 'live', 'removing')),
  created_at     timestamptz NOT NULL DEFAULT now(),
  created_by     uuid REFERENCES users (id) ON DELETE SET NULL,
  UNIQUE (from_app_id, to_app_id),
  CHECK (from_app_id <> to_app_id)
);
CREATE INDEX connections_environment ON connections (environment_id);

GRANT SELECT, INSERT, UPDATE, DELETE ON connections TO aduana_app;

-- +goose Down
DROP TABLE connections;
