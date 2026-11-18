-- +goose Up

-- Roles move from code into the database, so admins can define their own and change what
-- each one holds. A role is a set of global permissions, plus whether it reaches every
-- project. Two roles are fixed by code: admin always holds everything and can't be edited,
-- and user is the role everyone starts with, so it can't be deleted.
CREATE TABLE roles (
  -- A slug, fixed once created, so users and IdP mappings keep pointing at the same role.
  name         text PRIMARY KEY CHECK (name ~ '^[a-z0-9]+(-[a-z0-9]+)*$' AND length(name) <= 40),
  label        text NOT NULL,
  description  text NOT NULL DEFAULT '',
  -- Global permissions. Unknown ones grant nothing. Ignored for admin.
  permissions  text[] NOT NULL DEFAULT '{}',
  all_projects boolean NOT NULL DEFAULT false,
  created_at   timestamptz NOT NULL DEFAULT now(),
  updated_at   timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX roles_label ON roles (lower(label));

INSERT INTO roles (name, label, description, permissions, all_projects) VALUES
  ('admin', 'Admin', 'Everything, including defining roles and changing who holds them', '{}', true),
  ('platform', 'Platform', 'Everything except roles',
   ARRAY['project:create', 'team:create', 'team:manage', 'git:connect', 'cluster:read', 'cluster:manage',
         'registry:manage', 'network:destinations', 'audit:read', 'user:manage'], true),
  ('user', 'User', 'Their own projects and their teams'' projects', ARRAY['project:create', 'team:create'], false);

ALTER TABLE users
  DROP CONSTRAINT users_role_check,
  ADD CONSTRAINT users_role_fkey FOREIGN KEY (role) REFERENCES roles (name);

-- Everyone not mapped is a user, so mapping to user means nothing.
ALTER TABLE oidc_role_mappings
  DROP CONSTRAINT oidc_role_mappings_role_check,
  ADD CONSTRAINT oidc_role_mappings_role_fkey FOREIGN KEY (role) REFERENCES roles (name) ON DELETE CASCADE,
  ADD CONSTRAINT oidc_role_mappings_role_check CHECK (role <> 'user');

GRANT SELECT, INSERT, UPDATE, DELETE ON roles TO aduana_app;

-- +goose Down
-- Holders of a custom role go back to user, and mappings to one are dropped.
ALTER TABLE users DROP CONSTRAINT users_role_fkey;
ALTER TABLE oidc_role_mappings DROP CONSTRAINT oidc_role_mappings_role_fkey, DROP CONSTRAINT oidc_role_mappings_role_check;
UPDATE users SET role = 'user', role_source = 'manual' WHERE role NOT IN ('admin', 'platform', 'user');
DELETE FROM oidc_role_mappings WHERE role NOT IN ('admin', 'platform');
ALTER TABLE users ADD CONSTRAINT users_role_check CHECK (role IN ('admin', 'platform', 'user'));
ALTER TABLE oidc_role_mappings ADD CONSTRAINT oidc_role_mappings_role_check CHECK (role IN ('admin', 'platform'));
DROP TABLE roles;
