-- +goose Up

-- A rebase replaces the base image under an app's running image, without building the app
-- again. It is a build of its own kind: the same commit, made from rebased_from, the image
-- the app ran, as repo@sha256:....
ALTER TABLE builds
  ADD COLUMN kind text NOT NULL DEFAULT 'build' CHECK (kind IN ('build', 'rebase')),
  ADD COLUMN rebased_from text NOT NULL DEFAULT '';

-- The base image buildpack apps should sit on, as its registry last answered. source is the
-- configured image: the base image itself, or the builder that names it. digests holds the
-- image's digest and each platform's, because a build records the one it used. scan_digest is
-- the one that gets scanned, and arch is set when the image exists for one platform only.
CREATE TABLE base_images (
  source      text PRIMARY KEY,
  image       text NOT NULL DEFAULT '',
  digest      text NOT NULL DEFAULT '',
  digests     text[] NOT NULL DEFAULT '{}',
  scan_digest text NOT NULL DEFAULT '',
  arch        text NOT NULL DEFAULT '',
  checked_at  timestamptz NOT NULL DEFAULT now(),
  changed_at  timestamptz
);

GRANT SELECT, INSERT, UPDATE, DELETE ON base_images TO aduana_app;

-- What an image's package list says about its OS: its name and version, its architecture, and
-- the version of each OS package. Comparing an app with a base image needs them. NULL until
-- the list is next matched; empty when it names no OS.
ALTER TABLE sboms
  ADD COLUMN os text,
  ADD COLUMN arch text NOT NULL DEFAULT '',
  ADD COLUMN os_packages jsonb NOT NULL DEFAULT '{}';

-- A request to deploy a rebase names it. Approving ships the running settings on the new
-- image, not the app's latest settings, which may hold someone's unfinished edits.
ALTER TABLE deploy_requests
  ADD COLUMN build_id uuid REFERENCES builds (id) ON DELETE CASCADE;

-- +goose Down
ALTER TABLE deploy_requests DROP COLUMN build_id;
ALTER TABLE sboms DROP COLUMN os_packages, DROP COLUMN arch, DROP COLUMN os;
DROP TABLE base_images;
DELETE FROM builds WHERE kind = 'rebase';
ALTER TABLE builds DROP COLUMN rebased_from, DROP COLUMN kind;
