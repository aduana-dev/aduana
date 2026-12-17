-- name: ListProjects :many
SELECT * FROM projects ORDER BY lower(name);

-- name: GetProject :one
SELECT * FROM projects WHERE id = $1;

-- name: CreateProject :one
INSERT INTO projects (name, slug, created_by) VALUES ($1, $2, $3) RETURNING *;

-- name: DeleteProject :exec
DELETE FROM projects WHERE id = $1;

-- name: ListFavoriteProjects :many
SELECT project_id FROM project_favorites WHERE user_id = $1;

-- name: AddFavoriteProject :exec
INSERT INTO project_favorites (user_id, project_id) VALUES ($1, $2) ON CONFLICT DO NOTHING;

-- name: RemoveFavoriteProject :exec
DELETE FROM project_favorites WHERE user_id = $1 AND project_id = $2;

-- The latest audited change in each project, not counting stars.
-- name: ProjectsLastActivity :many
SELECT p.id AS project_id,
       COALESCE((SELECT e.occurred_at FROM audit_events e
        WHERE e.project_id = p.id AND e.action NOT IN ('project.favorite', 'project.unfavorite')
        ORDER BY e.occurred_at DESC LIMIT 1), p.created_at)::timestamptz AS last_activity
FROM projects p;

-- Every environment's apps, for the project cards.
-- name: ProjectsOverview :many
SELECT e.project_id, e.id AS environment_id, e.name AS environment_name, (e.name = 'prod')::boolean AS production,
       a.id AS app_id, a.name AS app_name, COALESCE(r.spec->>'image', '')::text AS image,
       (l.app_id IS NOT NULL)::boolean AS from_repo, a.deployed_revision, s.phase,
       COALESCE(d.status, '')::text AS deploy_status
FROM environments e
JOIN clusters c ON c.id = e.cluster_id
LEFT JOIN apps a ON a.environment_id = e.id
LEFT JOIN app_revisions r ON r.app_id = a.id AND r.number = a.latest_revision
LEFT JOIN repo_links l ON l.app_id = a.id
LEFT JOIN workload_status s ON s.app_id = a.id
LEFT JOIN LATERAL (SELECT status FROM deployments WHERE app_id = a.id ORDER BY created_at DESC LIMIT 1) d ON true
ORDER BY e.created_at, a.name;
