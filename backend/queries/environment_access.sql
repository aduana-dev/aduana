-- name: ListEnvironmentAccess :many
-- What an environment sets for teams and people, with their names.
SELECT a.team_id, a.user_id, a.permissions, a.updated_at,
  COALESCE(t.name, '')::text AS team_name,
  COALESCE(u.email, '')::text AS email, COALESCE(u.display_name, '')::text AS display_name,
  (SELECT count(*) FROM team_members m WHERE m.team_id = a.team_id) AS member_count,
  EXISTS (SELECT 1 FROM project_teams pt JOIN environments e ON e.project_id = pt.project_id
          WHERE e.id = a.environment_id AND pt.team_id = a.team_id)::boolean AS on_project
FROM environment_access a
LEFT JOIN teams t ON t.id = a.team_id
LEFT JOIN users u ON u.id = a.user_id
WHERE a.environment_id = $1
ORDER BY a.user_id IS NOT NULL, lower(COALESCE(t.name, u.email));

-- name: GetEnvironmentTeamAccess :one
SELECT permissions FROM environment_access WHERE environment_id = $1 AND team_id = $2;

-- name: GetEnvironmentUserAccess :one
SELECT permissions FROM environment_access WHERE environment_id = $1 AND user_id = $2;

-- name: SetEnvironmentTeamAccess :exec
INSERT INTO environment_access (environment_id, team_id, permissions, created_by)
VALUES (@environment_id, @team_id, @permissions::text[], @created_by)
ON CONFLICT (environment_id, team_id) WHERE team_id IS NOT NULL
DO UPDATE SET permissions = EXCLUDED.permissions, updated_at = now();

-- name: SetEnvironmentUserAccess :exec
INSERT INTO environment_access (environment_id, user_id, permissions, created_by)
VALUES (@environment_id, @user_id, @permissions::text[], @created_by)
ON CONFLICT (environment_id, user_id) WHERE user_id IS NOT NULL
DO UPDATE SET permissions = EXCLUDED.permissions, updated_at = now();

-- name: DeleteEnvironmentTeamAccess :execrows
DELETE FROM environment_access WHERE environment_id = $1 AND team_id = $2;

-- name: DeleteEnvironmentUserAccess :execrows
DELETE FROM environment_access WHERE environment_id = $1 AND user_id = $2;

-- name: DeleteProjectTeamEnvironmentAccess :execrows
-- A team taken off a project loses what its environments gave it too.
DELETE FROM environment_access a USING environments e
WHERE e.id = a.environment_id AND e.project_id = @project_id AND a.team_id = @team_id;

-- name: IsPREnvironment :one
SELECT EXISTS (SELECT 1 FROM pr_environments WHERE environment_id = $1)::boolean;
