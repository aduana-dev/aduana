-- name: EndFindingIgnore :exec
-- Ends the app's current ignore of a finding, if any, so a new one can replace it.
UPDATE app_finding_ignores SET ended_at = now(), ended_by = @ended_by
WHERE app_id = @app_id AND kind = @kind AND rule_id = @rule_id AND package = @package AND ended_at IS NULL;

-- name: CreateFindingIgnore :exec
INSERT INTO app_finding_ignores (id, app_id, kind, rule_id, package, reason, expires_at, created_by)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8);

-- name: GetFindingIgnoreForUpdate :one
SELECT * FROM app_finding_ignores WHERE id = @id AND app_id = @app_id FOR UPDATE;

-- name: RemoveFindingIgnore :exec
UPDATE app_finding_ignores SET ended_at = now(), ended_by = @ended_by WHERE id = @id;

-- name: AppFindingIgnores :many
-- Every ignore of an app's findings, newest first: active, expired and removed.
SELECT i.id, i.kind, i.rule_id, i.package, i.reason, i.expires_at, i.created_at, i.ended_at,
  cu.email AS created_by_email, eu.email AS ended_by_email,
  (CASE WHEN i.ended_at IS NOT NULL AND i.ended_at < i.expires_at THEN 'removed'
        WHEN i.expires_at <= now() THEN 'expired' ELSE 'active' END)::text AS status
FROM app_finding_ignores i
LEFT JOIN users cu ON cu.id = i.created_by
LEFT JOIN users eu ON eu.id = i.ended_by
WHERE i.app_id = $1
ORDER BY i.created_at DESC
LIMIT 500;

-- name: CopyActiveFindingIgnores :exec
-- A copied app keeps the ignores that are still active, ending when the originals do.
INSERT INTO app_finding_ignores (id, app_id, kind, rule_id, package, reason, expires_at, created_by, created_at)
SELECT gen_random_uuid(), @to_app_id::uuid, i.kind, i.rule_id, i.package, i.reason, i.expires_at, i.created_by, i.created_at
FROM app_finding_ignores i
WHERE i.app_id = @from_app_id::uuid AND i.ended_at IS NULL AND i.expires_at > now()
ON CONFLICT DO NOTHING;

-- name: AnalyticsFindingIgnores :many
-- Ignores across all apps, newest first, with where they apply and the finding's current
-- severity in the app's deployed image. Callers keep the ones the person may see.
SELECT i.id, i.kind, i.rule_id, i.package, i.reason, i.expires_at, i.created_at, i.ended_at,
  cu.email AS created_by_email, eu.email AS ended_by_email,
  (CASE WHEN i.ended_at IS NOT NULL AND i.ended_at < i.expires_at THEN 'removed'
        WHEN i.expires_at <= now() THEN 'expired' ELSE 'active' END)::text AS status,
  a.id AS app_id, a.name AS app_name, e.id AS environment_id, e.name AS environment_name,
  p.id AS project_id, p.name AS project_name,
  coalesce((SELECT f.severity FROM findings f
    JOIN app_revisions r ON r.app_id = a.id AND r.number = a.deployed_revision
    WHERE f.subject = split_part(coalesce(r.resolved_image, r.spec->>'image'), '@', 2)
      AND f.kind = i.kind AND f.rule_id = i.rule_id AND f.package = i.package AND f.resolved_at IS NULL
    ORDER BY CASE f.severity WHEN 'critical' THEN 0 WHEN 'high' THEN 1 WHEN 'medium' THEN 2 WHEN 'low' THEN 3 ELSE 4 END
    LIMIT 1), '')::text AS severity
FROM app_finding_ignores i
JOIN apps a ON a.id = i.app_id
JOIN environments e ON e.id = a.environment_id
JOIN projects p ON p.id = e.project_id
LEFT JOIN users cu ON cu.id = i.created_by
LEFT JOIN users eu ON eu.id = i.ended_by
ORDER BY i.created_at DESC
LIMIT 2000;
