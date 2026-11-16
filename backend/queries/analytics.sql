-- Queries for the Analytics page. Each returns rows for every project; the handler keeps
-- only the projects and environments the caller may see.

-- Applied deployments since a time, with how long applying took and, when the deploy
-- shipped a freshly built image, how long that build ran. A repo app's revision runs
-- the image a build made, pinned by digest (see ListDeployments). The build only counts
-- for the first applied deploy of that image, so redeploys and rollbacks don't repeat it.
-- build_seconds is -1 when no build counts.
-- name: AnalyticsDeployDurations :many
SELECT e.project_id, e.name AS environment_name,
  EXTRACT(EPOCH FROM d.finished_at - d.created_at)::float8 AS apply_seconds,
  COALESCE(CASE WHEN b.build_seconds IS NOT NULL AND NOT EXISTS (
    SELECT 1 FROM deployments p
    JOIN app_revisions pr ON pr.app_id = p.app_id AND pr.number = p.app_revision
    WHERE p.app_id = d.app_id AND p.status = 'applied' AND p.created_at < d.created_at
      AND pr.spec->>'image' = r.spec->>'image'
  ) THEN b.build_seconds END, -1)::float8 AS build_seconds
FROM deployments d
JOIN apps a ON a.id = d.app_id
JOIN environments e ON e.id = a.environment_id
LEFT JOIN app_revisions r ON r.app_id = d.app_id AND r.number = d.app_revision
LEFT JOIN LATERAL (
  SELECT EXTRACT(EPOCH FROM x.finished_at - COALESCE(x.dispatched_at, x.created_at))::float8 AS build_seconds
  FROM builds x
  WHERE x.app_id = d.app_id AND x.status = 'succeeded' AND x.image_digest <> '' AND x.finished_at IS NOT NULL
    AND right(r.spec->>'image', length(x.image_digest) + 1) = '@' || x.image_digest
  ORDER BY x.created_at DESC LIMIT 1
) b ON true
WHERE d.status = 'applied' AND d.finished_at IS NOT NULL AND d.created_at >= @since;

-- Deployments per day in a time zone, by project and environment.
-- name: AnalyticsDeploymentsPerDay :many
SELECT to_char(d.created_at AT TIME ZONE @tz::text, 'YYYY-MM-DD')::text AS day,
  e.project_id, e.name AS environment_name,
  count(*)::bigint AS total,
  (count(*) FILTER (WHERE d.status = 'failed'))::bigint AS failed
FROM deployments d
JOIN apps a ON a.id = d.app_id
JOIN environments e ON e.id = a.environment_id
WHERE d.created_at >= @since
GROUP BY 1, 2, 3;

-- Activity across projects, newest first, as the project Activity panel lists it.
-- name: ListAnalyticsActivity :many
SELECT id, seq, occurred_at, actor_type, actor_label, action, target_type, target_id, project_id, outcome, changes
FROM audit_events
WHERE project_id = ANY(@project_ids::uuid[])
  AND occurred_at >= @since
  AND (sqlc.narg(before_seq)::bigint IS NULL OR seq < sqlc.narg(before_seq))
  AND (sqlc.narg(target_id)::text IS NULL OR target_id = sqlc.narg(target_id))
  AND (sqlc.narg(actor_id)::uuid IS NULL OR actor_id = sqlc.narg(actor_id))
  AND outcome IN ('success', 'failed')
  AND action NOT IN ('canvas.layout_update', 'app.logs_view', 'secret.reveal', 'project.favorite', 'project.unfavorite')
  AND NOT changes ? 'unchanged'
ORDER BY seq DESC
LIMIT @page_size;

-- Names for what activity points at, in several projects.
-- name: AnalyticsActivityNames :many
SELECT a.id::text AS id, a.name, e.name AS environment_name, e.id AS environment_id
FROM apps a JOIN environments e ON e.id = a.environment_id
WHERE e.project_id = ANY(@project_ids::uuid[])
UNION ALL
SELECT e.id::text, e.name, e.name, e.id
FROM environments e
WHERE e.project_id = ANY(@project_ids::uuid[]);

-- Finished builds since a time, by project and environment. Skipped builds don't count.
-- name: AnalyticsBuildOutcomes :many
SELECT e.project_id, e.name AS environment_name,
  (count(*) FILTER (WHERE b.status = 'succeeded'))::bigint AS succeeded,
  (count(*) FILTER (WHERE b.status = 'failed'))::bigint AS failed
FROM builds b
JOIN apps a ON a.id = b.app_id
JOIN environments e ON e.id = a.environment_id
WHERE b.created_at >= @since AND b.status IN ('succeeded', 'failed')
GROUP BY 1, 2;
