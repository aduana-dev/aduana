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

-- The latest audited change in each of these projects, not counting stars.
-- name: ProjectsLastActivity :many
SELECT p.id AS project_id,
       COALESCE((SELECT e.occurred_at FROM audit_events e
        WHERE e.project_id = p.id AND e.action NOT IN ('project.favorite', 'project.unfavorite')
        ORDER BY e.occurred_at DESC LIMIT 1), p.created_at)::timestamptz AS last_activity
FROM projects p
WHERE p.id = ANY(@project_ids::uuid[]);

-- The apps of these projects' environments, for the project cards. It takes the projects
-- the caller can see: read for every project, it costs as much as the installation is
-- large, whoever asks.
-- name: ProjectsOverview :many
SELECT e.project_id, e.id AS environment_id, e.name AS environment_name, (e.name = 'prod')::boolean AS production,
       a.id AS app_id, a.name AS app_name, COALESCE(r.spec->>'image', '')::text AS image,
       (l.app_id IS NOT NULL)::boolean AS from_repo, a.deployed_revision, s.phase,
       COALESCE(d.status, '')::text AS deploy_status, COALESCE(t.tech, '')::text AS tech
FROM environments e
JOIN clusters c ON c.id = e.cluster_id
LEFT JOIN apps a ON a.environment_id = e.id
LEFT JOIN app_revisions r ON r.app_id = a.id AND r.number = a.latest_revision
LEFT JOIN repo_links l ON l.app_id = a.id
LEFT JOIN workload_status s ON s.app_id = a.id
LEFT JOIN LATERAL (SELECT status FROM deployments WHERE app_id = a.id ORDER BY created_at DESC LIMIT 1) d ON true
LEFT JOIN LATERAL (
  -- The newest deployed image that has been looked into, so an app keeps its icon while a
  -- new image waits for its scan.
  SELECT b.tech FROM app_revisions n
  JOIN sboms b ON b.digest = split_part(coalesce(n.resolved_image, n.spec->>'image'), '@', 2)
  WHERE n.app_id = a.id AND n.number <= a.deployed_revision AND b.tech IS NOT NULL
    -- A revision that was saved but never deployed says nothing about what the app ran.
    AND (n.number = a.deployed_revision OR EXISTS (
      SELECT 1 FROM deployments p WHERE p.app_id = a.id AND p.app_revision = n.number AND p.status <> 'failed'))
  ORDER BY n.number DESC LIMIT 1
) t ON true
WHERE e.project_id = ANY(@project_ids::uuid[])
ORDER BY e.created_at, a.name;
