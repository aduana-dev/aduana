-- name: ListTeams :many
SELECT t.*,
       (SELECT count(*) FROM team_members m WHERE m.team_id = t.id) AS member_count,
       (SELECT count(*) FROM project_teams p WHERE p.team_id = t.id) AS project_count
FROM teams t ORDER BY lower(t.name);

-- name: ListUserTeamsDetail :many
SELECT t.*,
       (SELECT count(*) FROM team_members m WHERE m.team_id = t.id) AS member_count,
       (SELECT count(*) FROM project_teams p WHERE p.team_id = t.id) AS project_count
FROM teams t JOIN team_members me ON me.team_id = t.id AND me.user_id = $1
ORDER BY lower(t.name);

-- name: GetTeam :one
SELECT * FROM teams WHERE id = $1;

-- name: GetTeamForUpdate :one
SELECT * FROM teams WHERE id = $1 FOR UPDATE;

-- name: CreateTeam :one
INSERT INTO teams (name, default_permissions, created_by) VALUES ($1, $2, $3) RETURNING *;

-- name: RenameTeam :exec
UPDATE teams SET name = $2, updated_at = now() WHERE id = $1;

-- name: SetTeamDefaults :exec
UPDATE teams SET default_permissions = $2, updated_at = now() WHERE id = $1;

-- name: DeleteTeam :exec
DELETE FROM teams WHERE id = $1;

-- name: ListTeamMembers :many
SELECT u.id, u.email, u.display_name, u.disabled_at, m.source, m.maintainer
FROM team_members m JOIN users u ON u.id = m.user_id
WHERE m.team_id = $1 ORDER BY lower(u.email);

-- name: ListTeamMemberPermissions :many
SELECT user_id, permission, environments FROM team_member_permissions WHERE team_id = $1
ORDER BY user_id, permission;

-- name: GetTeamMember :one
SELECT * FROM team_members WHERE team_id = $1 AND user_id = $2;

-- name: AddTeamMember :execrows
INSERT INTO team_members (team_id, user_id, source, maintainer) VALUES ($1, $2, $3, $4)
ON CONFLICT (team_id, user_id) DO UPDATE SET source = EXCLUDED.source
WHERE team_members.source <> EXCLUDED.source;

-- name: AddOIDCTeamMember :execrows
INSERT INTO team_members (team_id, user_id, source) VALUES ($1, $2, 'oidc')
ON CONFLICT (team_id, user_id) DO NOTHING;

-- name: SeedMemberPermissions :exec
INSERT INTO team_member_permissions (team_id, user_id, permission)
SELECT t.id, @user_id::uuid, p FROM teams t, unnest(t.default_permissions) AS p WHERE t.id = @team_id::uuid
ON CONFLICT DO NOTHING;

-- name: SetTeamMaintainer :exec
UPDATE team_members SET maintainer = $3 WHERE team_id = $1 AND user_id = $2;

-- name: ClearMemberPermissions :exec
DELETE FROM team_member_permissions WHERE team_id = $1 AND user_id = $2;

-- name: AddMemberPermission :exec
INSERT INTO team_member_permissions (team_id, user_id, permission, environments) VALUES ($1, $2, $3, $4);

-- name: RemoveTeamMember :execrows
DELETE FROM team_members WHERE team_id = $1 AND user_id = $2;

-- name: ListTeamProjects :many
SELECT p.id, p.name, p.slug FROM project_teams pt JOIN projects p ON p.id = pt.project_id
WHERE pt.team_id = $1 ORDER BY lower(p.name);

-- name: ListProjectTeams :many
SELECT t.id, t.name, (SELECT count(*) FROM team_members m WHERE m.team_id = t.id) AS member_count
FROM project_teams pt JOIN teams t ON t.id = pt.team_id
WHERE pt.project_id = $1 ORDER BY lower(t.name);

-- name: AddProjectTeam :execrows
INSERT INTO project_teams (project_id, team_id) VALUES ($1, $2) ON CONFLICT DO NOTHING;

-- name: RemoveProjectTeam :execrows
DELETE FROM project_teams WHERE project_id = $1 AND team_id = $2;

-- name: UserTeams :many
SELECT team_id, maintainer FROM team_members WHERE user_id = $1;

-- name: UserTeamProjects :many
-- The projects each of the user's teams works on.
SELECT pt.project_id, pt.team_id FROM team_members m JOIN project_teams pt ON pt.team_id = m.team_id
WHERE m.user_id = $1;

-- name: UserProjectGrants :many
-- The user's own permissions in each team, in the projects the team works on.
SELECT pt.project_id, pt.team_id, p.permission, p.environments
FROM team_member_permissions p JOIN project_teams pt ON pt.team_id = p.team_id
WHERE p.user_id = $1;

-- name: UserEnvironmentAccess :many
-- Environment access set for the user or one of their teams. team_id is null for the
-- user's own.
SELECT e.project_id, e.name AS environment, a.team_id, a.permissions
FROM environment_access a JOIN environments e ON e.id = a.environment_id
WHERE a.user_id = @user_id::uuid
   OR a.team_id IN (SELECT m.team_id FROM team_members m WHERE m.user_id = @user_id::uuid);

-- name: ProjectsCreatedBy :many
SELECT id FROM projects WHERE created_by = $1;

-- name: ListOIDCTeamMappings :many
SELECT m.id, m.claim_value, m.team_id, t.name AS team_name
FROM oidc_team_mappings m JOIN teams t ON t.id = m.team_id
ORDER BY m.claim_value, t.name;

-- name: CreateOIDCTeamMapping :one
INSERT INTO oidc_team_mappings (claim_value, team_id) VALUES ($1, $2) RETURNING *;

-- name: DeleteOIDCTeamMapping :execrows
DELETE FROM oidc_team_mappings WHERE id = $1;

-- name: StrongestRole :one
-- The most powerful of the named roles that exist (see roles.sql).
SELECT r.name FROM roles r
WHERE r.name = ANY(@names::text[])
ORDER BY r.name = 'admin' DESC, r.all_projects DESC, cardinality(r.permissions) DESC, r.name
LIMIT 1;

-- name: TeamsForClaims :many
SELECT DISTINCT team_id FROM oidc_team_mappings WHERE claim_value = ANY(@claims::text[]);

-- name: UserOIDCTeams :many
SELECT team_id FROM team_members WHERE user_id = $1 AND source = 'oidc';
