-- +goose Up

-- Templates are groups of apps people deploy together, from one marketplace. Managers edit a
-- draft and publish it as numbered versions, which never change; people always deploy a
-- published version.
CREATE TABLE templates (
  id             uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  name           text NOT NULL CHECK (length(name) BETWEEN 1 AND 60),
  description    text NOT NULL DEFAULT '' CHECK (length(description) <= 2000),
  category       text NOT NULL DEFAULT '' CHECK (length(category) <= 40),
  -- An image URL shown as the template's icon. Empty shows a generic one.
  icon_url       text NOT NULL DEFAULT '' CHECK (length(icon_url) <= 500),
  owner_id       uuid REFERENCES users (id) ON DELETE SET NULL,
  -- everyone: every signed-in user may use it. restricted: only its grants and managers.
  visibility     text NOT NULL DEFAULT 'restricted' CHECK (visibility IN ('everyone', 'restricted')),
  draft          jsonb NOT NULL DEFAULT '{"services": []}',
  latest_version int NOT NULL DEFAULT 0,
  archived_at    timestamptz,
  created_at     timestamptz NOT NULL DEFAULT now(),
  updated_at     timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX templates_name ON templates (lower(name));

CREATE TABLE template_versions (
  template_id  uuid NOT NULL REFERENCES templates (id) ON DELETE CASCADE,
  version      int NOT NULL,
  doc          jsonb NOT NULL,
  notes        text NOT NULL DEFAULT '' CHECK (length(notes) <= 2000),
  published_by uuid REFERENCES users (id) ON DELETE SET NULL,
  published_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (template_id, version)
);

-- Who may use or manage a template, besides its owner, admins, and everyone when it's
-- visible to everyone.
CREATE TABLE template_grants (
  template_id  uuid NOT NULL REFERENCES templates (id) ON DELETE CASCADE,
  subject_kind text NOT NULL CHECK (subject_kind IN ('team', 'user')),
  subject_id   uuid NOT NULL,
  level        text NOT NULL CHECK (level IN ('use', 'manage')),
  PRIMARY KEY (template_id, subject_kind, subject_id)
);
CREATE INDEX template_grants_subject ON template_grants (subject_kind, subject_id);

-- Each deploy of a template into an environment. Its apps are independent copies that
-- remember where they came from.
CREATE TABLE template_instances (
  id             uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  template_id    uuid NOT NULL REFERENCES templates (id) ON DELETE CASCADE,
  version        int NOT NULL,
  environment_id uuid NOT NULL REFERENCES environments (id) ON DELETE CASCADE,
  created_by     uuid REFERENCES users (id) ON DELETE SET NULL,
  created_at     timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX template_instances_template ON template_instances (template_id);

ALTER TABLE apps
  ADD COLUMN template_instance_id uuid REFERENCES template_instances (id) ON DELETE SET NULL,
  ADD COLUMN template_service text;

GRANT SELECT, INSERT, UPDATE, DELETE ON templates, template_grants TO aduana_app;
GRANT SELECT, INSERT ON template_versions TO aduana_app;
GRANT SELECT, INSERT, DELETE ON template_instances TO aduana_app;

-- Platform people create templates.
UPDATE roles SET permissions = array_append(permissions, 'template:create')
WHERE name = 'platform' AND NOT 'template:create' = ANY (permissions);

-- +goose Down
UPDATE roles SET permissions = array_remove(permissions, 'template:create');
ALTER TABLE apps DROP COLUMN template_instance_id, DROP COLUMN template_service;
DROP TABLE template_instances;
DROP TABLE template_grants;
DROP TABLE template_versions;
DROP TABLE templates;
