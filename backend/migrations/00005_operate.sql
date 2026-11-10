-- +goose Up

ALTER TABLE environments
  ADD COLUMN require_approval boolean NOT NULL DEFAULT false,
  ADD COLUMN allow_self_approval boolean NOT NULL DEFAULT false;

ALTER TABLE deployments ADD COLUMN approved_by uuid REFERENCES users (id) ON DELETE SET NULL;

-- A request covers exactly what its fingerprint describes. Anything that changes after
-- the request makes it stale, so an approver never approves something they didn't see.
CREATE TABLE deploy_requests (
  id             uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  environment_id uuid NOT NULL REFERENCES environments (id) ON DELETE CASCADE,
  app_id         uuid REFERENCES apps (id) ON DELETE CASCADE,  -- NULL means the whole Environment
  fingerprint    text NOT NULL,
  summary        text NOT NULL,
  status         text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'approved', 'rejected', 'stale')),
  requested_by   uuid REFERENCES users (id) ON DELETE SET NULL,
  decided_by     uuid REFERENCES users (id) ON DELETE SET NULL,
  created_at     timestamptz NOT NULL DEFAULT now(),
  decided_at     timestamptz
);
CREATE INDEX deploy_requests_open ON deploy_requests (environment_id) WHERE status = 'pending';

CREATE TABLE custom_domains (
  id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  app_id      uuid NOT NULL REFERENCES apps (id) ON DELETE CASCADE,
  cluster_id  uuid NOT NULL REFERENCES clusters (id) ON DELETE CASCADE,
  host        text NOT NULL,
  target      text NOT NULL,
  verified_at timestamptz,
  created_at  timestamptz NOT NULL DEFAULT now(),
  UNIQUE (cluster_id, host)
);

ALTER TABLE secret_versions
  ALTER COLUMN ciphertext DROP NOT NULL,
  ALTER COLUMN wrapped_dek DROP NOT NULL,
  ADD COLUMN vault_path text,
  ADD COLUMN vault_version integer;

GRANT SELECT, INSERT, UPDATE, DELETE ON deploy_requests, custom_domains TO aduana_app;

-- +goose Down
ALTER TABLE secret_versions DROP COLUMN vault_path, DROP COLUMN vault_version;
DROP TABLE custom_domains, deploy_requests;
ALTER TABLE deployments DROP COLUMN approved_by;
ALTER TABLE environments DROP COLUMN require_approval, DROP COLUMN allow_self_approval;
