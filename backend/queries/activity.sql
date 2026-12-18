-- What happened in a project, newest first, for its Activity panel. Reads, layout moves,
-- stars, and denied attempts are left out: they aren't changes to the project.
-- name: ListProjectActivity :many
SELECT id, seq, occurred_at, actor_type, actor_label, action, target_type, target_id, outcome, changes, user_agent
FROM audit_events
WHERE project_id = @project_id
  AND (sqlc.narg(before_seq)::bigint IS NULL OR seq < sqlc.narg(before_seq))
  AND outcome IN ('success', 'failed')
  AND action NOT IN ('canvas.layout_update', 'app.logs_view', 'environment.logs_search', 'environment.traces_view', 'secret.reveal', 'project.favorite', 'project.unfavorite')
  AND NOT changes ? 'unchanged' -- Saving the same settings again changed nothing
ORDER BY seq DESC
LIMIT @page_size;

-- Names for what activity points at, including apps in every environment of the project.
-- name: ProjectActivityNames :many
SELECT a.id::text AS id, a.name, e.name AS environment_name, e.id AS environment_id
FROM apps a JOIN environments e ON e.id = a.environment_id
WHERE e.project_id = @project_id
UNION ALL
SELECT e.id::text, e.name, e.name, e.id
FROM environments e
WHERE e.project_id = @project_id;

-- One project activity event, for its details.
-- name: GetProjectActivityEvent :one
SELECT id, seq, occurred_at, action, target_type, target_id, outcome, changes
FROM audit_events
WHERE id = @id AND project_id = @project_id
LIMIT 1;

-- The environment an activity event's target belongs to, within the project: the target's
-- own environment when it is a live or since-deleted app, or the environment itself. It
-- scopes the change detail, which only someone who may read that environment should see.
-- name: ActivityEventEnvironment :one
SELECT e.name
FROM environments e
WHERE e.project_id = @project_id
  AND (e.id = @target_id
       OR e.id = (SELECT environment_id FROM apps WHERE id = @target_id)
       OR e.id = (SELECT environment_id FROM deleted_apps WHERE id = @target_id))
LIMIT 1;

-- The apps a deploy shipped, each with the revision it replaced (0 for a first deploy).
-- name: DeploymentsForBundle :many
SELECT a.id AS app_id, a.name, d.app_revision,
       COALESCE((SELECT p.app_revision FROM deployments p
                 WHERE p.app_id = d.app_id AND p.created_at < d.created_at
                 ORDER BY p.created_at DESC LIMIT 1), 0)::integer AS previous_revision
FROM deployments d
JOIN bundles b ON b.id = d.bundle_id
JOIN apps a ON a.id = d.app_id
WHERE a.environment_id = @environment_id AND b.revision = @revision
ORDER BY a.name;
