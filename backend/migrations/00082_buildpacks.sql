-- +goose Up

-- Repo apps can build with Cloud Native Buildpacks instead of a Dockerfile. The source
-- folder and the build's variables reuse build_context and build_args. A static site runs
-- static_script and serves static_output.
ALTER TABLE repo_links
  ADD COLUMN builder text NOT NULL DEFAULT 'dockerfile' CHECK (builder IN ('dockerfile', 'buildpacks')),
  ADD COLUMN static_site boolean NOT NULL DEFAULT false,
  ADD COLUMN static_script text NOT NULL DEFAULT '',
  ADD COLUMN static_output text NOT NULL DEFAULT '';

-- How each build was made, decided when it's sent to a cluster. builder_image holds the
-- language toolchains, and base_image is what the built app sits on, as repo@sha256:....
ALTER TABLE builds
  ADD COLUMN builder text NOT NULL DEFAULT 'dockerfile' CHECK (builder IN ('dockerfile', 'buildpacks')),
  ADD COLUMN builder_image text NOT NULL DEFAULT '',
  ADD COLUMN base_image text NOT NULL DEFAULT '';
CREATE INDEX builds_digest ON builds (image_digest) WHERE image_digest <> '';

-- Where a finding's package comes from: the OS, a library, or a helper program that a
-- buildpack adds. Empty for findings matched before this was kept; the next match fills it.
ALTER TABLE findings
  ADD COLUMN origin text NOT NULL DEFAULT '' CHECK (origin IN ('', 'os', 'library', 'helper'));

-- The gate can block critical vulnerabilities only, which is now the default, and leaves
-- out vulnerabilities that have no fix unless an app says otherwise. Apps with a saved
-- level keep it.
ALTER TABLE app_security_gates
  DROP CONSTRAINT app_security_gates_min_severity_check,
  ADD CONSTRAINT app_security_gates_min_severity_check CHECK (min_severity IN ('critical', 'high', 'medium', 'low')),
  ALTER COLUMN min_severity SET DEFAULT 'critical',
  ADD COLUMN ignore_unfixed boolean NOT NULL DEFAULT true;

-- Private package registries that buildpack builds install from instead of the public ones,
-- for the whole installation. scope is an npm scope such as @acme, or the name a repo gives
-- the registry in Cargo's settings. A certificate is an internal authority to trust.
CREATE TABLE package_registries (
  id            uuid PRIMARY KEY,
  name          text NOT NULL UNIQUE,
  kind          text NOT NULL CHECK (kind IN ('npm', 'maven', 'nuget', 'go', 'pypi', 'cargo', 'certificate')),
  address       text NOT NULL DEFAULT '',
  scope         text NOT NULL DEFAULT '',
  username      text NOT NULL DEFAULT '', -- Empty signs in with the secret alone, as a token
  secret_cipher bytea NOT NULL DEFAULT ''::bytea,
  secret_dek    bytea NOT NULL DEFAULT ''::bytea,
  certificate   text NOT NULL DEFAULT '', -- PEM
  created_at    timestamptz NOT NULL DEFAULT now(),
  created_by    uuid REFERENCES users (id) ON DELETE SET NULL,
  updated_at    timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX package_registries_kind ON package_registries (kind, scope) WHERE kind <> 'certificate';

GRANT SELECT, INSERT, UPDATE, DELETE ON package_registries TO aduana_app;

-- Apps deleted lately are kept as rows in JSON. A restore needs the columns added here.
UPDATE deleted_apps SET snapshot = snapshot
  || CASE WHEN jsonb_typeof(snapshot -> 'repoLinks') = 'array' THEN jsonb_build_object('repoLinks', COALESCE((
       SELECT jsonb_agg('{"builder": "dockerfile", "static_site": false, "static_script": "", "static_output": ""}'::jsonb || l)
       FROM jsonb_array_elements(snapshot -> 'repoLinks') l), '[]'::jsonb)) ELSE '{}'::jsonb END
  || CASE WHEN jsonb_typeof(snapshot -> 'securityGate') = 'array' THEN jsonb_build_object('securityGate', COALESCE((
       SELECT jsonb_agg('{"ignore_unfixed": true}'::jsonb || g)
       FROM jsonb_array_elements(snapshot -> 'securityGate') g), '[]'::jsonb)) ELSE '{}'::jsonb END;

-- +goose Down
DROP TABLE package_registries;
UPDATE app_security_gates SET min_severity = 'high' WHERE min_severity = 'critical';
ALTER TABLE app_security_gates
  DROP COLUMN ignore_unfixed,
  ALTER COLUMN min_severity SET DEFAULT 'high',
  DROP CONSTRAINT app_security_gates_min_severity_check,
  ADD CONSTRAINT app_security_gates_min_severity_check CHECK (min_severity IN ('high', 'medium', 'low'));
ALTER TABLE findings DROP COLUMN origin;
DROP INDEX builds_digest;
ALTER TABLE builds
  DROP COLUMN base_image,
  DROP COLUMN builder_image,
  DROP COLUMN builder;
ALTER TABLE repo_links
  DROP COLUMN static_output,
  DROP COLUMN static_script,
  DROP COLUMN static_site,
  DROP COLUMN builder;
