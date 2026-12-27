-- name: GetAppSecurityGate :one
SELECT app_id, block_vulnerabilities, min_severity, block_secrets, ignore_unfixed, updated_by, updated_at
FROM app_security_gates WHERE app_id = $1;

-- name: SetAppSecurityGate :exec
INSERT INTO app_security_gates (app_id, block_vulnerabilities, min_severity, block_secrets, updated_by, ignore_unfixed)
VALUES ($1, $2, $3, $4, $5, $6)
ON CONFLICT (app_id) DO UPDATE SET block_vulnerabilities = EXCLUDED.block_vulnerabilities,
  min_severity = EXCLUDED.min_severity, block_secrets = EXCLUDED.block_secrets,
  ignore_unfixed = EXCLUDED.ignore_unfixed, updated_by = EXCLUDED.updated_by, updated_at = now();

-- name: CopyAppSecurityGate :exec
-- An app copied from another keeps its gate. Without a row the copy keeps the defaults.
INSERT INTO app_security_gates (app_id, block_vulnerabilities, min_severity, block_secrets, ignore_unfixed, updated_by)
SELECT @to_app_id::uuid, src.block_vulnerabilities, src.min_severity, src.block_secrets, src.ignore_unfixed, sqlc.narg(updated_by)::uuid
FROM app_security_gates src WHERE src.app_id = @from_app_id::uuid
ON CONFLICT (app_id) DO NOTHING;

-- name: LatestImageScan :one
-- The newest scan of an image digest.
SELECT id, status, message, created_at FROM scans WHERE subject = $1 ORDER BY created_at DESC LIMIT 1;

-- name: OpenFindings :many
-- An image's open findings of both kinds, most severe first, leaving out the ones the app
-- ignores for now. from_build is helper or runtime for what buildpacks bring rather than the
-- app, only in images aduana built with buildpacks: any other could hold a file at that path.
-- As in ImageRuntimes, the build has to be the one whose scan listed the image's packages, since
-- any cluster can claim to have built an image.
SELECT f.kind, f.rule_id, f.package, f.installed, f.severity, f.fixed, f.origin,
  (CASE WHEN f.origin IN ('helper', 'runtime') AND EXISTS (
      SELECT 1 FROM sboms s JOIN scans n ON n.id = s.scan_id JOIN builds b ON b.image_digest = s.digest AND b.status = 'succeeded' AND b.builder = 'buildpacks'
      JOIN apps a ON a.id = b.app_id JOIN environments e ON e.id = a.environment_id
      WHERE s.digest = f.subject AND (n.build_id = b.id OR n.build_id IS NULL AND n.cluster_id IN (b.cluster_id, e.cluster_id)))
    THEN f.origin ELSE '' END)::text AS from_build
FROM findings f
WHERE f.subject = @subject AND f.resolved_at IS NULL
  AND NOT EXISTS (SELECT 1 FROM app_finding_ignores ig WHERE ig.app_id = @app_id AND ig.kind = f.kind AND ig.rule_id = f.rule_id
    AND ig.package = f.package AND ig.ended_at IS NULL AND ig.expires_at > now())
ORDER BY CASE f.severity WHEN 'critical' THEN 0 WHEN 'high' THEN 1 WHEN 'medium' THEN 2 WHEN 'low' THEN 3 ELSE 4 END,
  f.rule_id, f.package, f.installed;

-- name: BuildScanExpected :one
-- Whether a recent build's own scan of an image may still arrive.
SELECT EXISTS (SELECT 1 FROM builds b WHERE b.image_digest = $1 AND b.status = 'succeeded'
  AND b.finished_at > now() - interval '30 minutes'
  AND NOT EXISTS (SELECT 1 FROM scans s WHERE s.build_id = b.id));

-- name: GetSecretScan :one
SELECT digest, scanned, message, scanned_at FROM image_secret_scans WHERE digest = $1;

-- name: RecordSecretScan :exec
-- Once an image was searched, a later search that couldn't run doesn't undo it.
INSERT INTO image_secret_scans (digest, scanned, message) VALUES ($1, $2, $3)
ON CONFLICT (digest) DO UPDATE SET scanned = EXCLUDED.scanned, message = EXCLUDED.message, scanned_at = now()
WHERE EXCLUDED.scanned OR NOT image_secret_scans.scanned;

-- name: ResolveSecretFindings :exec
UPDATE findings SET resolved_at = now() WHERE subject = $1 AND kind = 'secret' AND resolved_at IS NULL;

-- name: SetBuildGate :exec
-- updated_at is when the status last changed, so a hold's age survives repeated checks.
INSERT INTO build_gates (build_id, status, message) VALUES ($1, $2, $3)
ON CONFLICT (build_id) DO UPDATE SET status = EXCLUDED.status, message = EXCLUDED.message,
  updated_at = CASE WHEN build_gates.status = EXCLUDED.status THEN build_gates.updated_at ELSE now() END;

-- name: WaitingBuildGates :many
SELECT g.build_id, g.updated_at FROM build_gates g WHERE g.status = 'waiting' ORDER BY g.updated_at;

-- name: GetBuildGateForUpdate :one
SELECT build_id, status, message, updated_at FROM build_gates WHERE build_id = $1 FOR UPDATE;

-- name: AppBuildGates :many
SELECT g.build_id, g.status, g.message FROM build_gates g JOIN builds b ON b.id = g.build_id WHERE b.app_id = $1;

-- name: NewerSucceededBuild :one
-- Whether an app has a succeeded build newer than the given one. A rebase or rebuild isn't
-- one: it patches what runs, and must not replace new code that is still held.
SELECT EXISTS (SELECT 1 FROM builds n WHERE n.app_id = @app_id AND n.status = 'succeeded' AND n.kind = 'build'
  AND n.created_at > (SELECT b.created_at FROM builds b WHERE b.id = @build_id));

-- name: GetBuildByID :one
SELECT * FROM builds WHERE id = $1;
