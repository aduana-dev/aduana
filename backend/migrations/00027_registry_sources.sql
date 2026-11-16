-- +goose Up

-- Registry sign-ins move from each app to shared registry sources, like Git servers.
ALTER TABLE app_auto_deploy
  DROP COLUMN registry_username,
  DROP COLUMN registry_password_cipher,
  DROP COLUMN registry_password_dek;

-- A registry source signs in to a registry for every image under its address, both to
-- pull images in the cluster and to list tags for auto-deploy. Developers never see it.
CREATE TABLE registry_sources (
  id            uuid PRIMARY KEY,
  name          text NOT NULL UNIQUE,
  provider      text NOT NULL CHECK (provider IN ('dockerhub', 'ghcr', 'ecr', 'gar', 'acr', 'gitlab', 'quay', 'nexus', 'harbor', 'artifactory', 'generic')),
  address       text NOT NULL UNIQUE, -- Host and optional path, normalized; the longest match wins
  username      text NOT NULL, -- For ECR, the access key ID
  secret_cipher bytea NOT NULL, -- Password or token; for ECR, the secret access key
  secret_dek    bytea NOT NULL,
  insecure      boolean NOT NULL DEFAULT false, -- Plain HTTP or an untrusted certificate, for tag listing
  refreshed_at  timestamptz, -- ECR: when pull secrets last got a fresh token
  created_at    timestamptz NOT NULL DEFAULT now(),
  created_by    uuid REFERENCES users (id) ON DELETE SET NULL,
  updated_at    timestamptz NOT NULL DEFAULT now()
);

GRANT SELECT, INSERT, UPDATE, DELETE ON registry_sources TO aduana_app;

-- +goose Down
DROP TABLE registry_sources;
ALTER TABLE app_auto_deploy
  ADD COLUMN registry_username        text NOT NULL DEFAULT '',
  ADD COLUMN registry_password_cipher bytea,
  ADD COLUMN registry_password_dek    bytea;
