-- +goose Up

-- The registries list is now also the allowlist: an app may only deploy an image that one
-- of them covers. A registry can therefore be listed without credentials, for public
-- images. Those rows have an empty username and an empty secret.
ALTER TABLE registry_sources DROP CONSTRAINT registry_sources_provider_check;
ALTER TABLE registry_sources ADD CONSTRAINT registry_sources_provider_check
  CHECK (provider IN ('dockerhub', 'ghcr', 'ecr', 'gar', 'gcr', 'acr', 'mcr', 'gitlab', 'quay', 'nexus', 'harbor', 'artifactory', 'generic'));

-- The best-known public registries are allowed from the start. One that is already listed,
-- by name or by address, is left as it is.
INSERT INTO registry_sources (id, name, provider, address, username, secret_cipher, secret_dek) VALUES
  (gen_random_uuid(), 'Docker Hub', 'dockerhub', 'index.docker.io', '', '\x', '\x'),
  (gen_random_uuid(), 'GitHub Container Registry', 'ghcr', 'ghcr.io', '', '\x', '\x'),
  (gen_random_uuid(), 'Google Container Registry', 'gcr', 'gcr.io', '', '\x', '\x'),
  (gen_random_uuid(), 'Microsoft Artifact Registry', 'mcr', 'mcr.microsoft.com', '', '\x', '\x')
ON CONFLICT DO NOTHING;

-- What an image weighs, read from its registry for the Registries analytics. The image is
-- kept as apps run it: by digest once the agent pinned it, by tag until then.
CREATE TABLE image_sizes (
  image      text PRIMARY KEY,
  size_bytes bigint, -- Compressed size of the config and layers; NULL when it couldn't be read
  layers     integer NOT NULL DEFAULT 0,
  platform   text NOT NULL DEFAULT '', -- The platform measured, such as linux/amd64
  error      text NOT NULL DEFAULT '',
  checked_at timestamptz NOT NULL DEFAULT now()
);

GRANT SELECT, INSERT, UPDATE, DELETE ON image_sizes TO aduana_app;

-- +goose Down
DROP TABLE image_sizes;
DELETE FROM registry_sources WHERE username = '';
ALTER TABLE registry_sources DROP CONSTRAINT registry_sources_provider_check;
ALTER TABLE registry_sources ADD CONSTRAINT registry_sources_provider_check
  CHECK (provider IN ('dockerhub', 'ghcr', 'ecr', 'gar', 'acr', 'gitlab', 'quay', 'nexus', 'harbor', 'artifactory', 'generic'));
