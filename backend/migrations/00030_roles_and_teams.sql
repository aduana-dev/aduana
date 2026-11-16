-- +goose Up

-- Access has two layers. A role (admin, platform or user) decides what someone may do in
-- Aduana itself, and is defined in code. Teams decide who works on which project: a
-- project has teams, and each member of a team has their own permissions within the
-- team's projects, each optionally limited to some environments by name.
ALTER TABLE users
  ADD COLUMN role text NOT NULL DEFAULT 'user' CHECK (role IN ('admin', 'platform', 'user')),
  -- 'oidc' when the role came from an IdP group mapping, so a later sign-in may change it.
  ADD COLUMN role_source text NOT NULL DEFAULT 'manual' CHECK (role_source IN ('manual', 'oidc'));

CREATE TABLE teams (
  id                  uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  name                text NOT NULL,
  -- The permissions a member starts with when added, by hand or by an IdP group.
  default_permissions text[] NOT NULL DEFAULT '{}',
  created_at          timestamptz NOT NULL DEFAULT now(),
  updated_at          timestamptz NOT NULL DEFAULT now(),
  created_by          uuid REFERENCES users (id) ON DELETE SET NULL
);
CREATE UNIQUE INDEX teams_name ON teams (lower(name));

CREATE TABLE team_members (
  team_id    uuid NOT NULL REFERENCES teams (id) ON DELETE CASCADE,
  user_id    uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
  source     text NOT NULL CHECK (source IN ('manual', 'oidc')),
  -- Maintainers manage the team's members and their permissions.
  maintainer boolean NOT NULL DEFAULT false,
  PRIMARY KEY (team_id, user_id)
);
CREATE INDEX team_members_user ON team_members (user_id);

CREATE TABLE team_member_permissions (
  team_id      uuid NOT NULL,
  user_id      uuid NOT NULL,
  permission   text NOT NULL,
  -- Environment names the permission is limited to. Empty means every environment.
  environments text[] NOT NULL DEFAULT '{}',
  PRIMARY KEY (team_id, user_id, permission),
  FOREIGN KEY (team_id, user_id) REFERENCES team_members (team_id, user_id) ON DELETE CASCADE
);

CREATE TABLE project_teams (
  project_id uuid NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
  team_id    uuid NOT NULL REFERENCES teams (id) ON DELETE CASCADE,
  PRIMARY KEY (project_id, team_id)
);
CREATE INDEX project_teams_team ON project_teams (team_id);

CREATE TABLE oidc_role_mappings (
  id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  claim_value text NOT NULL,
  role        text NOT NULL CHECK (role IN ('admin', 'platform')),
  UNIQUE (claim_value, role)
);

CREATE TABLE oidc_team_mappings (
  id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  claim_value text NOT NULL,
  team_id     uuid NOT NULL REFERENCES teams (id) ON DELETE CASCADE,
  UNIQUE (claim_value, team_id)
);

GRANT SELECT, INSERT, UPDATE, DELETE ON
  teams, team_members, team_member_permissions, project_teams, oidc_role_mappings, oidc_team_mappings
TO aduana_app;

-- Roles from the default groups.
UPDATE users SET role = 'platform'
WHERE id IN (SELECT m.user_id FROM group_members m JOIN groups g ON g.id = m.group_id WHERE g.is_system AND g.name = 'Platform');
UPDATE users SET role = 'admin'
WHERE id IN (SELECT m.user_id FROM group_members m JOIN groups g ON g.id = m.group_id WHERE g.is_system AND g.name = 'Admin');
UPDATE users SET role_source = 'oidc'
WHERE role <> 'user' AND id NOT IN (
  SELECT m.user_id FROM group_members m JOIN groups g ON g.id = m.group_id
  WHERE g.is_system AND g.name IN ('Admin', 'Platform') AND m.source = 'manual'
);

-- Developer and custom groups become teams, keeping their members, their project
-- permissions and the projects they could reach. A group that covered every project is
-- given every project that exists now.
-- A team keeps its group's ID.
INSERT INTO teams (id, name, created_at, created_by, default_permissions)
SELECT g.id,
       CASE WHEN NOT g.is_system THEN g.name
            WHEN EXISTS (SELECT 1 FROM groups o WHERE lower(o.name) = 'developers') THEN 'Developers (migrated)'
            ELSE 'Developers' END,
       g.created_at, g.created_by,
       ARRAY(SELECT p.permission FROM group_permissions p WHERE p.group_id = g.id AND p.permission IN (
  'project:delete', 'environment:manage', 'app:read', 'app:write', 'app:delete', 'app:deploy', 'app:approve',
  'app:logs', 'app:manifests', 'app:network_policies', 'secret:write', 'domain:custom'
       ) ORDER BY p.permission)
FROM groups g
WHERE NOT g.is_system OR g.name = 'Developer';

INSERT INTO team_members (team_id, user_id, source)
SELECT m.group_id, m.user_id, m.source FROM group_members m JOIN teams t ON t.id = m.group_id;

INSERT INTO team_member_permissions (team_id, user_id, permission)
SELECT m.team_id, m.user_id, p FROM team_members m JOIN teams t ON t.id = m.team_id, unnest(t.default_permissions) AS p;

INSERT INTO project_teams (project_id, team_id)
SELECT p.id, g.id FROM groups g JOIN teams t ON t.id = g.id CROSS JOIN projects p WHERE g.all_projects
UNION
SELECT s.project_id, g.id FROM groups g JOIN teams t ON t.id = g.id JOIN group_scopes s ON s.group_id = g.id WHERE NOT g.all_projects;

INSERT INTO oidc_role_mappings (claim_value, role)
SELECT m.claim_value, lower(g.name) FROM oidc_group_mappings m JOIN groups g ON g.id = m.group_id
WHERE g.is_system AND g.name IN ('Admin', 'Platform');

INSERT INTO oidc_team_mappings (claim_value, team_id)
SELECT m.claim_value, m.group_id FROM oidc_group_mappings m JOIN teams t ON t.id = m.group_id;

DROP TABLE oidc_group_mappings, group_scopes, group_members, group_permissions, groups;

-- +goose Down
-- +goose StatementBegin
DO $$ BEGIN
  RAISE EXCEPTION 'going back would lose each member''s own permissions and environment limits';
END $$;
-- +goose StatementEnd
