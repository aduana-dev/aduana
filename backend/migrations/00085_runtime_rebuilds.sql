-- +goose Up

-- A rebuild builds the commit an app runs again, on newer buildpacks, to fix vulnerabilities
-- in the language's runtime. Like a rebase it replaces rebased_from, the image the app ran.
-- moved_to is the image that either kind of update brings an app to, by digest: the base
-- image or the builder. no_gain is a rebuild that fixed nothing, so it never deployed.
ALTER TABLE builds
  DROP CONSTRAINT builds_kind_check,
  ADD CONSTRAINT builds_kind_check CHECK (kind IN ('build', 'rebase', 'rebuild')),
  DROP CONSTRAINT builds_outcome_check,
  ADD CONSTRAINT builds_outcome_check CHECK (outcome IN ('', 'healthy', 'unhealthy', 'not_applied', 'replaced', 'no_gain')),
  ADD COLUMN moved_to text NOT NULL GENERATED ALWAYS AS (CASE kind
    WHEN 'rebase' THEN split_part(base_image, '@', 2) WHEN 'rebuild' THEN split_part(builder_image, '@', 2) ELSE '' END) STORED;
CREATE INDEX builds_moved_to ON builds (moved_to) WHERE moved_to <> '';

-- The language runtimes buildpacks put in the image, as name@version, which its scan doesn't
-- list. settings_hash identifies the build settings used, since only a build with the same
-- ones can be repeated without shipping a change nobody deployed.
ALTER TABLE builds
  ADD COLUMN runtimes text[] NOT NULL DEFAULT '{}',
  ADD COLUMN settings_hash text NOT NULL DEFAULT '';

ALTER TABLE findings
  DROP CONSTRAINT findings_origin_check,
  ADD CONSTRAINT findings_origin_check CHECK (origin IN ('', 'os', 'library', 'runtime', 'helper'));
CREATE INDEX findings_runtime ON findings (subject) WHERE origin = 'runtime' AND resolved_at IS NULL;

-- Whether an app is rebuilt by itself, and the builder it skips, as it skips a base image.
ALTER TABLE app_base_updates
  ADD COLUMN rebuild boolean NOT NULL DEFAULT true,
  ADD COLUMN skipped_builder text NOT NULL DEFAULT '',
  ADD COLUMN skipped_builder_reason text NOT NULL DEFAULT '' CHECK (skipped_builder_reason IN ('', 'rollback', 'unhealthy', 'not_applied', 'blocked', 'rejected', 'stopped')),
  ADD COLUMN skipped_builder_at timestamptz;

-- +goose Down
ALTER TABLE app_base_updates DROP COLUMN skipped_builder_at, DROP COLUMN skipped_builder_reason, DROP COLUMN skipped_builder, DROP COLUMN rebuild;
DROP INDEX findings_runtime;
UPDATE findings SET origin = 'library' WHERE origin = 'runtime';
ALTER TABLE findings DROP CONSTRAINT findings_origin_check, ADD CONSTRAINT findings_origin_check CHECK (origin IN ('', 'os', 'library', 'helper'));
ALTER TABLE builds DROP COLUMN settings_hash, DROP COLUMN runtimes;
DROP INDEX builds_moved_to;
ALTER TABLE builds DROP COLUMN moved_to;
DELETE FROM builds WHERE kind = 'rebuild';
ALTER TABLE builds
  DROP CONSTRAINT builds_outcome_check,
  ADD CONSTRAINT builds_outcome_check CHECK (outcome IN ('', 'healthy', 'unhealthy', 'not_applied', 'replaced')),
  DROP CONSTRAINT builds_kind_check,
  ADD CONSTRAINT builds_kind_check CHECK (kind IN ('build', 'rebase'));
