-- +goose Up

-- How strongly a version is pushed to the deploys on older ones: normal, recommended or
-- urgent. Managers set it when publishing and may change it later.
ALTER TABLE template_versions ADD COLUMN importance text NOT NULL DEFAULT 'normal'
  CHECK (importance IN ('normal', 'recommended', 'urgent'));
GRANT UPDATE (importance) ON template_versions TO aduana_app;

-- The newest version people dismissed the notice for, per deploy. A later version shows it again.
ALTER TABLE template_instances ADD COLUMN dismissed_version int NOT NULL DEFAULT 0;
GRANT UPDATE (version, dismissed_version) ON template_instances TO aduana_app;

-- +goose Down
ALTER TABLE template_instances DROP COLUMN dismissed_version;
ALTER TABLE template_versions DROP COLUMN importance;
