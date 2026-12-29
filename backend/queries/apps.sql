-- name: CreateEnvironment :one
INSERT INTO environments (project_id, cluster_id, name, namespace, created_by) VALUES ($1, $2, $3, $4, $5) RETURNING *;

-- name: GetEnvironment :one
SELECT * FROM environments WHERE id = $1 AND project_id = $2;

-- name: GetEnvironmentForUpdate :one
SELECT * FROM environments WHERE id = $1 AND project_id = $2 FOR UPDATE;

-- name: GetEnvironmentByID :one
SELECT * FROM environments WHERE id = $1;

-- name: ListEnvironments :many
SELECT e.*, c.name AS cluster_name, c.last_seen_at AS cluster_last_seen_at, (e.name = 'prod')::boolean AS production
FROM environments e JOIN clusters c ON c.id = e.cluster_id
WHERE e.project_id = $1 ORDER BY e.created_at;

-- name: CountProjectEnvironments :one
SELECT count(*) FROM environments WHERE project_id = $1;

-- name: DeleteEnvironment :exec
DELETE FROM environments WHERE id = $1;

-- name: CountEnvironmentApps :one
SELECT count(*) FROM apps WHERE environment_id = $1;

-- name: CreateApp :one
INSERT INTO apps (environment_id, name, created_by) VALUES ($1, $2, $3) RETURNING *;

-- name: GetApp :one
SELECT * FROM apps WHERE id = $1 AND environment_id = $2;

-- name: GetAppForUpdate :one
SELECT * FROM apps WHERE id = $1 AND environment_id = $2 FOR UPDATE;

-- name: ListApps :many
SELECT a.*, r.spec,
       s.ready, s.updated, s.desired, s.phase, s.reason, s.message, s.observed_at,
       s.cpu_millicores, s.memory_bytes, s.cpu_request_millicores, s.memory_limit_bytes, s.instances, s.volumes,
       -- A deploy applied in place doesn't touch the app's pods, so it never shows as deploying.
       COALESCE(CASE WHEN d.in_place AND d.status = 'pending' THEN 'applied' ELSE d.status END, '')::text AS deploy_status,
       COALESCE(d.error, '')::text AS deploy_error, COALESCE(t.tech, '')::text AS tech
FROM apps a
JOIN app_revisions r ON r.app_id = a.id AND r.number = a.latest_revision
LEFT JOIN workload_status s ON s.app_id = a.id
LEFT JOIN LATERAL (SELECT status, error, in_place FROM deployments WHERE app_id = a.id ORDER BY created_at DESC LIMIT 1) d ON true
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
WHERE a.environment_id = $1
ORDER BY a.created_at;

-- name: DeleteApp :exec
DELETE FROM apps WHERE id = $1;

-- name: CreateRevision :exec
INSERT INTO app_revisions (app_id, number, spec, secrets, created_by) VALUES ($1, $2, $3, $4, $5);

-- name: SetLatestRevision :exec
UPDATE apps SET latest_revision = $2, updated_at = now() WHERE id = $1;

-- name: SetDeployedRevision :exec
UPDATE apps SET deployed_revision = $2, updated_at = now() WHERE id = $1;

-- name: DeployedRevisions :many
SELECT a.id, a.name, r.number, r.spec, r.secrets, r.resolved_image, a.restarted_at, a.stopped_at
FROM apps a JOIN app_revisions r ON r.app_id = a.id AND r.number = a.deployed_revision
WHERE a.environment_id = $1
ORDER BY a.name;

-- name: PinResolvedImage :exec
UPDATE app_revisions r SET resolved_image = @resolved
FROM apps a
WHERE r.app_id = a.id AND a.environment_id = @environment_id
  AND r.resolved_image IS NULL AND r.spec->>'image' = @image::text;

-- name: UpsertSecret :one
INSERT INTO secrets (app_id, name, updated_by) VALUES ($1, $2, $3)
ON CONFLICT (app_id, name) WHERE deleted_at IS NULL DO UPDATE
  SET current_version = (SELECT COALESCE(max(v.version), secrets.current_version) FROM secret_versions v WHERE v.secret_id = secrets.id) + 1,
      updated_at = now(), updated_by = EXCLUDED.updated_by
RETURNING *;

-- name: InsertSecretVersion :exec
INSERT INTO secret_versions (secret_id, version, ciphertext, wrapped_dek, kek_id) VALUES ($1, $2, $3, $4, $5);

-- name: ListAppSecrets :many
SELECT s.id, s.name, s.current_version, s.updated_at, u.email AS updated_by_email
FROM secrets s LEFT JOIN users u ON u.id = s.updated_by
WHERE s.app_id = $1 AND s.deleted_at IS NULL ORDER BY s.name;

-- name: AppSecretIDs :many
-- Every secret of an app, deleted ones included.
SELECT id FROM secrets WHERE app_id = $1;

-- name: DeleteSecret :execrows
-- Hides a secret from the app and its next revisions. The values stay for the revisions
-- that pin them: EraseUnusedSecrets removes them.
UPDATE secrets SET deleted_at = now() WHERE app_id = $1 AND name = $2 AND deleted_at IS NULL;

-- name: ReviveSecret :execrows
-- Brings back a deleted secret at the version a revision pins, unless another secret took
-- its name since.
UPDATE secrets s SET deleted_at = NULL, current_version = @version, updated_at = now(), updated_by = @updated_by
WHERE s.id = @id AND s.app_id = @app_id AND s.deleted_at IS NOT NULL
  AND NOT EXISTS (SELECT 1 FROM secrets o WHERE o.app_id = s.app_id AND o.name = s.name AND o.deleted_at IS NULL);

-- name: EraseUnusedSecrets :many
-- Deleted secrets that no revision pins anymore, so nothing can run with them again.
DELETE FROM secrets s
WHERE s.app_id = $1 AND s.deleted_at IS NOT NULL AND NOT EXISTS (
  SELECT 1 FROM app_revisions r
  WHERE r.app_id = s.app_id AND r.secrets @> jsonb_build_array(jsonb_build_object('id', s.id::text))
)
RETURNING s.id;

-- name: GetSecretVersion :one
SELECT * FROM secret_versions WHERE secret_id = $1 AND version = $2;

-- name: NextBundleRevision :one
SELECT (COALESCE(max(revision), 0) + 1)::bigint FROM bundles WHERE cluster_id = $1 AND scope = $2;

-- name: CreateBundle :one
INSERT INTO bundles (cluster_id, scope, revision, digest, payload, signature)
VALUES ($1, $2, $3, $4, $5, $6) RETURNING *;

-- name: GetBundle :one
SELECT * FROM bundles WHERE cluster_id = $1 AND scope = $2 AND revision = $3;

-- name: LatestBundles :many
SELECT DISTINCT ON (scope) scope, revision FROM bundles WHERE cluster_id = $1 ORDER BY scope, revision DESC;

-- name: FinishBundle :one
UPDATE bundles SET applied_at = CASE WHEN @ok::boolean THEN now() END, apply_error = @apply_error
WHERE cluster_id = @cluster_id AND scope = @scope AND revision = @revision
RETURNING id;

-- name: CreateDeployment :one
-- A deploy, restart or rollback clears the app's last error, so what shows next is about
-- this deploy. The agent reports every workload again once it applies the bundle, so a
-- problem the deploy didn't fix comes back within seconds.
WITH cleared AS (
  UPDATE workload_status SET reason = '', message = '',
    phase = CASE WHEN phase = 'degraded' THEN 'progressing' ELSE phase END
  WHERE app_id = $1 AND (reason <> '' OR message <> '' OR phase = 'degraded')
)
INSERT INTO deployments (app_id, app_revision, bundle_id, triggered_by, message) VALUES ($1, $2, $3, $4, $5) RETURNING *;

-- name: FinishDeployments :many
-- Bundles are cumulative, so a result for one revision settles every earlier one too.
UPDATE deployments d SET status = @status, error = @error, finished_at = now()
FROM bundles b
WHERE d.bundle_id = b.id AND b.cluster_id = @cluster_id AND b.scope = @scope
  AND b.revision <= @revision AND d.status = 'pending'
RETURNING d.id, d.app_id, d.triggered_by;

-- name: ListDeployments :many
-- A repo app's revision runs the image a build made, pinned by digest, and later revisions
-- keep that image until the next build. So the build whose digest the revision's image ends
-- with says which commit it runs.
-- The deploy run that tracked each deployment says what kind of deploy it was and how it
-- ended; deployments from before runs, and default egress updates, have none.
SELECT d.id, d.app_revision, d.status, d.error, d.message, d.created_at, d.finished_at, d.in_place, u.email AS triggered_by_email,
  COALESCE(b.commit_sha, '')::text AS commit_sha, COALESCE(b.commit_message, '')::text AS commit_message,
  COALESCE(run.id::text, '')::text AS run_id, COALESCE(run.kind, '')::text AS kind, COALESCE(run.status, '')::text AS run_status,
  COALESCE(run.update_kind = 'rebase', false)::boolean AS base_update, COALESCE(run.update_kind = 'rebuild', false)::boolean AS rebuild
FROM deployments d LEFT JOIN users u ON u.id = d.triggered_by
LEFT JOIN LATERAL (
  SELECT x.id, x.kind, x.status, (SELECT rb.kind FROM builds rb WHERE rb.id = x.build_id) AS update_kind
  FROM deploy_runs x WHERE x.app_id = d.app_id AND x.deployment_id = d.id
  ORDER BY x.started_at DESC LIMIT 1
) run ON true
LEFT JOIN app_revisions r ON r.app_id = d.app_id AND r.number = d.app_revision
LEFT JOIN LATERAL (
  SELECT x.commit_sha, x.commit_message FROM builds x
  WHERE x.app_id = d.app_id AND x.status = 'succeeded' AND x.image_digest <> ''
    AND right(r.spec->>'image', length(x.image_digest) + 1) = '@' || x.image_digest
  ORDER BY x.created_at DESC LIMIT 1
) b ON true
WHERE d.app_id = $1 ORDER BY d.created_at DESC LIMIT 20;

-- Stores an app's status and says whether what a canvas shows as the app's state changed:
-- its counts, phase, reason, instances or revision. Usage and volume readings change every
-- few seconds on a busy app. They are stored too, and don't count as a change. No row
-- comes back for an app that isn't on this cluster.
-- name: UpsertWorkloadStatus :one
WITH prev AS (
  SELECT w.desired, w.ready, w.updated, w.restarts, w.phase, w.reason, w.message, w.instances, w.revision
  FROM workload_status w WHERE w.app_id = @app_id
), up AS (
INSERT INTO workload_status (app_id, desired, ready, updated, restarts, phase, reason, message,
  cpu_millicores, memory_bytes, cpu_request_millicores, memory_limit_bytes, instances, volumes, revision, observed_at)
SELECT a.id, @desired, @ready, @updated, @restarts, @phase, @reason, @message,
  sqlc.narg(cpu_millicores)::bigint, sqlc.narg(memory_bytes)::bigint, @cpu_request_millicores, @memory_limit_bytes,
  @instances::jsonb, @volumes::jsonb, @revision, now()
FROM apps a JOIN environments e ON e.id = a.environment_id
WHERE a.id = @app_id AND e.cluster_id = @cluster_id
ON CONFLICT (app_id) DO UPDATE SET desired = EXCLUDED.desired, ready = EXCLUDED.ready, updated = EXCLUDED.updated,
  restarts = EXCLUDED.restarts, phase = EXCLUDED.phase, reason = EXCLUDED.reason, message = EXCLUDED.message,
  cpu_millicores = EXCLUDED.cpu_millicores, memory_bytes = EXCLUDED.memory_bytes,
  cpu_request_millicores = EXCLUDED.cpu_request_millicores, memory_limit_bytes = EXCLUDED.memory_limit_bytes,
  instances = EXCLUDED.instances, volumes = EXCLUDED.volumes, revision = EXCLUDED.revision, observed_at = now()
RETURNING app_id
)
SELECT (NOT EXISTS (SELECT 1 FROM prev) OR EXISTS (
  SELECT 1 FROM prev p
  WHERE p.desired <> @desired::int OR p.ready <> @ready::int OR p.updated <> @updated::int OR p.restarts <> @restarts::int
     OR p.phase <> @phase::text OR p.reason <> @reason::text OR p.message <> @message::text
     OR p.instances IS DISTINCT FROM @instances::jsonb OR p.revision IS DISTINCT FROM @revision::int))::boolean AS changed
FROM up;

-- name: GetCanvasLayout :one
SELECT positions FROM canvas_layouts WHERE environment_id = $1;

-- name: SaveCanvasLayout :exec
INSERT INTO canvas_layouts (environment_id, positions) VALUES ($1, $2)
ON CONFLICT (environment_id) DO UPDATE SET positions = EXCLUDED.positions, updated_at = now();

-- name: NotifyAgent :exec
SELECT pg_notify('aduana_agent', $1::text);

-- name: ClusterRouteSpecs :many
-- Every app on these clusters, at its latest and its running revision, to find routes
-- that would collide.
SELECT a.id, a.name AS app_name, e.name AS environment_name, p.name AS project_name,
       e.cluster_id, c.name AS cluster_name, r.spec
FROM apps a
JOIN environments e ON e.id = a.environment_id
JOIN projects p ON p.id = e.project_id
JOIN clusters c ON c.id = e.cluster_id
JOIN app_revisions r ON r.app_id = a.id AND (r.number = a.latest_revision OR r.number = a.deployed_revision)
WHERE e.cluster_id = ANY (@cluster_ids::uuid[]) AND a.id <> @app_id;

-- name: RevisionSpec :one
SELECT spec FROM app_revisions WHERE app_id = $1 AND number = $2;

-- name: EnvironmentSecretNames :many
SELECT s.app_id, s.name FROM secrets s JOIN apps a ON a.id = s.app_id WHERE a.environment_id = $1 AND s.deleted_at IS NULL ORDER BY s.name;

-- name: SetSecretVersion :exec
UPDATE secrets SET current_version = $2, updated_at = now(), updated_by = $3 WHERE id = $1;

-- name: DropRevisionsAfter :exec
-- Revisions after the deployed one were never deployed, so discarding them loses nothing.
DELETE FROM app_revisions WHERE app_id = $1 AND number > $2;

-- name: MarkAppRestarted :one
UPDATE apps SET restarted_at = clock_timestamp(), updated_at = now() WHERE id = $1 RETURNING restarted_at;

-- name: SetAppStopped :exec
UPDATE apps SET stopped_at = CASE WHEN @stopped::boolean THEN now() END, updated_at = now() WHERE id = @id;

-- name: LatestBundlePayload :one
SELECT payload FROM bundles WHERE cluster_id = $1 AND scope = $2 ORDER BY revision DESC LIMIT 1;

-- name: SetDeploymentInPlace :exec
UPDATE deployments SET in_place = true WHERE id = $1;

-- name: ListDeployMarkers :many
-- Deployments that rolled something out in some environments since a time, for markers on
-- the Observability charts. In-place deployments leave the instances as they were, so they
-- aren't markers. The kind is empty for deployments from before deploy runs.
SELECT d.id, d.app_id, a.environment_id, d.app_revision, d.status, d.created_at, u.email AS triggered_by_email,
  COALESCE(run.kind, '')::text AS kind,
  COALESCE(b.commit_sha, '')::text AS commit_sha, COALESCE(b.commit_message, '')::text AS commit_message
FROM deployments d
JOIN apps a ON a.id = d.app_id
LEFT JOIN users u ON u.id = d.triggered_by
LEFT JOIN LATERAL (
  SELECT x.kind FROM deploy_runs x WHERE x.app_id = d.app_id AND x.deployment_id = d.id
  ORDER BY x.started_at DESC LIMIT 1
) run ON true
LEFT JOIN app_revisions r ON r.app_id = d.app_id AND r.number = d.app_revision
LEFT JOIN LATERAL (
  SELECT x.commit_sha, x.commit_message FROM builds x
  WHERE x.app_id = d.app_id AND x.status = 'succeeded' AND x.image_digest <> ''
    AND right(r.spec->>'image', length(x.image_digest) + 1) = '@' || x.image_digest
  ORDER BY x.created_at DESC LIMIT 1
) b ON true
WHERE a.environment_id = ANY(@environment_ids::uuid[]) AND d.created_at >= @since AND NOT d.in_place
  AND d.status IN ('applied', 'failed')
  AND (sqlc.narg(app_id)::uuid IS NULL OR d.app_id = sqlc.narg(app_id))
ORDER BY d.created_at;

-- name: GetDeploymentDiffBase :one
-- A deployment's revision and the revision of the applied deployment before it, which is
-- what it changed from. The base is 0 for an app's first deployment.
SELECT d.app_revision, COALESCE((
  SELECT p.app_revision FROM deployments p
  WHERE p.app_id = d.app_id AND p.status = 'applied' AND p.created_at < d.created_at
  ORDER BY p.created_at DESC LIMIT 1
), 0)::integer AS base_revision
FROM deployments d WHERE d.id = @id AND d.app_id = @app_id;

-- name: LatestAppBundle :one
-- The bundle of an app's latest deploy: what aduana last sent its cluster for it.
SELECT d.app_revision, d.created_at, b.payload
FROM deployments d JOIN bundles b ON b.id = d.bundle_id
WHERE d.app_id = $1 ORDER BY d.created_at DESC LIMIT 1;

-- name: ObservableEnvironments :many
-- Every environment with its project and its apps, for the Observability page across projects.
SELECT e.id AS environment_id, e.name AS environment_name, e.project_id, p.name AS project_name, e.cluster_id,
       a.id AS app_id, a.name AS app_name
FROM environments e
JOIN projects p ON p.id = e.project_id
LEFT JOIN apps a ON a.environment_id = e.id
ORDER BY lower(p.name), e.created_at, a.name;
