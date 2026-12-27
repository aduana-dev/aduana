-- name: SnapshotApp :one
-- Everything that belongs to an app, as the rows are now, to put back on undo.
SELECT jsonb_build_object(
  'app', (SELECT to_jsonb(a) FROM apps a WHERE a.id = @app_id),
  'revisions', COALESCE((SELECT jsonb_agg(to_jsonb(r)) FROM app_revisions r WHERE r.app_id = @app_id), '[]'::jsonb),
  'secrets', COALESCE((SELECT jsonb_agg(to_jsonb(s)) FROM secrets s WHERE s.app_id = @app_id), '[]'::jsonb),
  'secretVersions', COALESCE((SELECT jsonb_agg(to_jsonb(v)) FROM secret_versions v JOIN secrets s ON s.id = v.secret_id WHERE s.app_id = @app_id), '[]'::jsonb),
  'repoLinks', COALESCE((SELECT jsonb_agg(to_jsonb(l)) FROM repo_links l WHERE l.app_id = @app_id), '[]'::jsonb),
  'deployments', COALESCE((SELECT jsonb_agg(to_jsonb(d)) FROM deployments d WHERE d.app_id = @app_id), '[]'::jsonb),
  'rollouts', COALESCE((SELECT jsonb_agg(to_jsonb(o)) FROM app_rollouts o WHERE o.app_id = @app_id), '[]'::jsonb),
  'autoDeploy', COALESCE((SELECT jsonb_agg(to_jsonb(d)) FROM app_auto_deploy d WHERE d.app_id = @app_id), '[]'::jsonb),
  'securityGate', COALESCE((SELECT jsonb_agg(to_jsonb(g)) FROM app_security_gates g WHERE g.app_id = @app_id), '[]'::jsonb),
  'findingIgnores', COALESCE((SELECT jsonb_agg(to_jsonb(i)) FROM app_finding_ignores i WHERE i.app_id = @app_id), '[]'::jsonb),
  'baseUpdates', COALESCE((SELECT jsonb_agg(to_jsonb(u)) FROM app_base_updates u WHERE u.app_id = @app_id), '[]'::jsonb)
)::jsonb AS snapshot;

-- name: SaveDeletedApp :exec
INSERT INTO deleted_apps (app_id, environment_id, name, snapshot, deleted_by) VALUES ($1, $2, $3, $4, $5);

-- name: ListDeletedApps :many
SELECT d.app_id, d.name, d.deleted_at, u.email AS deleted_by_email
FROM deleted_apps d LEFT JOIN users u ON u.id = d.deleted_by
WHERE d.environment_id = $1 AND d.deleted_at > now() - make_interval(days => @retention_days::int)
ORDER BY d.deleted_at DESC;

-- name: TakeDeletedApp :one
-- Removes a snapshot to restore it, if it is still within retention.
DELETE FROM deleted_apps
WHERE app_id = @app_id AND environment_id = @environment_id AND deleted_at > now() - make_interval(days => @retention_days::int)
RETURNING snapshot;

-- name: RestoreAppRow :exec
INSERT INTO apps SELECT (r.v).* FROM (SELECT jsonb_populate_record(NULL::apps, @row::jsonb) AS v) r;

-- name: RestoreRevisions :exec
INSERT INTO app_revisions SELECT (r.v).* FROM (SELECT jsonb_populate_recordset(NULL::app_revisions, @rows::jsonb) AS v) r;

-- name: RestoreSecrets :exec
INSERT INTO secrets SELECT (r.v).* FROM (SELECT jsonb_populate_recordset(NULL::secrets, @rows::jsonb) AS v) r;

-- name: RestoreSecretVersions :exec
INSERT INTO secret_versions SELECT (r.v).* FROM (SELECT jsonb_populate_recordset(NULL::secret_versions, @rows::jsonb) AS v) r;

-- name: RestoreRepoLinks :exec
-- A Git connection removed since can't be linked again; the app then builds no more.
INSERT INTO repo_links SELECT (r.v).* FROM (SELECT jsonb_populate_recordset(NULL::repo_links, @rows::jsonb) AS v) r
WHERE EXISTS (SELECT 1 FROM git_connections c WHERE c.id = (r.v).git_connection_id);

-- name: RestoreDeployments :exec
-- History whose bundle is gone can't be linked again, so it is left out.
INSERT INTO deployments SELECT (r.v).* FROM (SELECT jsonb_populate_recordset(NULL::deployments, @rows::jsonb) AS v) r
WHERE EXISTS (SELECT 1 FROM bundles b WHERE b.id = (r.v).bundle_id);

-- name: RestoreRollouts :exec
INSERT INTO app_rollouts SELECT (r.v).* FROM (SELECT jsonb_populate_recordset(NULL::app_rollouts, @rows::jsonb) AS v) r;

-- name: ExpiredDeletedApps :many
SELECT app_id, environment_id, snapshot FROM deleted_apps WHERE deleted_at <= now() - make_interval(days => @retention_days::int);

-- name: PurgeDeletedApp :exec
DELETE FROM deleted_apps WHERE app_id = $1;

-- name: RestorableAppIDs :many
-- Apps deleted from an environment that can still be restored, whose volumes are kept.
SELECT app_id FROM deleted_apps
WHERE environment_id = $1 AND deleted_at > now() - make_interval(days => @retention_days::int)
ORDER BY app_id;

-- name: RestoreSecurityGate :exec
INSERT INTO app_security_gates SELECT (r.v).* FROM (SELECT jsonb_populate_recordset(NULL::app_security_gates, @rows::jsonb) AS v) r;

-- name: RestoreFindingIgnores :exec
INSERT INTO app_finding_ignores SELECT (r.v).* FROM (SELECT jsonb_populate_recordset(NULL::app_finding_ignores, @rows::jsonb) AS v) r;
