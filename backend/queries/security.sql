-- name: CreateScan :exec
INSERT INTO scans (id, kind, subject, build_id, cluster_id, status, message, finished_at)
VALUES (@id, @kind, @subject, @build_id, @cluster_id, @status, @message,
  CASE WHEN @status::text IN ('succeeded', 'failed') THEN now() END);

-- name: BuildHasScan :one
SELECT EXISTS (SELECT 1 FROM scans WHERE build_id = $1);

-- name: SBOMCluster :one
-- The cluster whose scan listed an image's packages.
SELECT s.cluster_id FROM sboms b JOIN scans s ON s.id = b.scan_id WHERE b.digest = $1;

-- name: UpsertSBOM :exec
-- env_names is null when the scan didn't read them. Names that an earlier scan read are
-- kept then: an image's configuration never changes.
INSERT INTO sboms (digest, scan_id, sbom, package_count, env_names) VALUES (@digest, @scan_id, @sbom, @package_count, @env_names)
ON CONFLICT (digest) DO UPDATE SET scan_id = EXCLUDED.scan_id, sbom = EXCLUDED.sbom,
  package_count = EXCLUDED.package_count, env_names = coalesce(EXCLUDED.env_names, sboms.env_names), created_at = now();

-- name: ImageEnvNames :one
-- The names of the variables an image's configuration sets. Empty when no scan read them.
SELECT coalesce(env_names, '{}')::text[] FROM sboms WHERE digest = $1;

-- name: ImageSaysNothing :one
-- An image that no scan could tell what it runs, and whose configuration no scan read. A
-- new scan by an agent that reads it may tell.
SELECT EXISTS (SELECT 1 FROM sboms WHERE digest = $1 AND env_names IS NULL AND coalesce(tech, '') = '');

-- name: ClaimScan :one
-- A scan whose matching stopped part way, such as on a restart, is claimed again later.
UPDATE scans SET status = 'matching', claimed_at = now()
WHERE scans.id = (SELECT n.id FROM scans n
  WHERE n.status = 'pending' OR (n.status = 'matching' AND n.claimed_at < now() - interval '20 minutes')
  ORDER BY n.created_at LIMIT 1 FOR UPDATE SKIP LOCKED)
RETURNING *;

-- name: GetSBOM :one
SELECT sbom FROM sboms WHERE digest = $1;

-- name: SetImageTech :exec
UPDATE sboms SET tech = @tech::text WHERE digest = @digest;

-- name: SetImageOS :exec
UPDATE sboms SET os = @os::text, arch = @arch, os_packages = @os_packages WHERE digest = @digest;

-- name: FinishScan :exec
UPDATE scans SET status = @status, message = @message, trivy_version = @trivy_version, finished_at = now() WHERE id = @id;

-- name: ResolveFindings :exec
-- Marks every open vulnerability of an image resolved; matching then reopens the ones it
-- finds. Secrets are found in the cluster, not by matching, so they stay.
UPDATE findings SET resolved_at = now() WHERE subject = $1 AND kind = 'vulnerability' AND resolved_at IS NULL;

-- name: UpsertFinding :exec
INSERT INTO findings (subject, kind, rule_id, package, installed, fixed, severity, title, location, url, origin)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
ON CONFLICT (subject, kind, rule_id, package, installed) DO UPDATE SET fixed = EXCLUDED.fixed,
  severity = EXCLUDED.severity, title = EXCLUDED.title, location = EXCLUDED.location, url = EXCLUDED.url,
  origin = EXCLUDED.origin, resolved_at = NULL;

-- name: BuildScans :many
-- The latest scan of each of an app's builds, with its open findings counted. Findings the
-- app ignores for now are counted apart.
SELECT DISTINCT ON (s.build_id) s.build_id, s.status, s.message, s.finished_at, c.critical, c.high, c.medium, c.low, c.unknown, c.fixable, c.secrets, c.ignored
FROM scans s
JOIN builds b ON b.id = s.build_id
CROSS JOIN LATERAL (
  SELECT count(*) FILTER (WHERE f.kind = 'vulnerability' AND f.severity = 'critical' AND ig.id IS NULL) AS critical,
    count(*) FILTER (WHERE f.kind = 'vulnerability' AND f.severity = 'high' AND ig.id IS NULL) AS high,
    count(*) FILTER (WHERE f.kind = 'vulnerability' AND f.severity = 'medium' AND ig.id IS NULL) AS medium,
    count(*) FILTER (WHERE f.kind = 'vulnerability' AND f.severity = 'low' AND ig.id IS NULL) AS low,
    count(*) FILTER (WHERE f.kind = 'vulnerability' AND f.severity = 'unknown' AND ig.id IS NULL) AS unknown,
    count(*) FILTER (WHERE f.kind = 'vulnerability' AND f.fixed <> '' AND ig.id IS NULL) AS fixable,
    count(*) FILTER (WHERE f.kind = 'secret' AND ig.id IS NULL) AS secrets,
    count(*) FILTER (WHERE ig.id IS NOT NULL) AS ignored
  FROM findings f
  LEFT JOIN app_finding_ignores ig ON ig.app_id = b.app_id AND ig.kind = f.kind AND ig.rule_id = f.rule_id AND ig.package = f.package
    AND ig.ended_at IS NULL AND ig.expires_at > now()
  WHERE f.subject = s.subject AND f.resolved_at IS NULL
) c
WHERE b.app_id = $1
ORDER BY s.build_id, s.created_at DESC;

-- name: BuildFindings :many
-- The open findings of a build's image, most severe first, each with the app's active ignore of it.
SELECT f.kind, f.rule_id, f.package, f.installed, f.fixed, f.severity, f.title, f.location, f.url, f.first_seen, f.origin,
  ig.id AS ignore_id, ig.reason AS ignore_reason, ig.expires_at AS ignore_expires_at,
  ig.created_at AS ignore_created_at, u.email AS ignored_by_email
FROM findings f
LEFT JOIN app_finding_ignores ig ON ig.app_id = @app_id AND ig.kind = f.kind AND ig.rule_id = f.rule_id AND ig.package = f.package
  AND ig.ended_at IS NULL AND ig.expires_at > now()
LEFT JOIN users u ON u.id = ig.created_by
WHERE f.resolved_at IS NULL AND f.subject = (
  SELECT s.subject FROM scans s JOIN builds b ON b.id = s.build_id
  WHERE s.build_id = @build_id AND b.app_id = @app_id ORDER BY s.created_at DESC LIMIT 1)
ORDER BY CASE f.severity WHEN 'critical' THEN 0 WHEN 'high' THEN 1 WHEN 'medium' THEN 2 WHEN 'low' THEN 3 ELSE 4 END,
  (f.fixed = ''), f.package, f.rule_id;

-- name: EnvironmentSecurity :many
-- The latest scan of the image each app has deployed, with its open findings counted. An
-- image counts once it's pinned by digest, as repo builds are. An app whose image has no
-- scan yet has an empty status, with its cluster's agent version so callers can tell
-- whether a scan will come. Findings the app ignores for now are counted apart.
SELECT a.id AS app_id,
  split_part(coalesce(r.resolved_image, r.spec->>'image'), '@', 2)::text AS subject,
  coalesce(s.status, '')::text AS status, coalesce(s.message, '')::text AS message, s.finished_at,
  coalesce(c.critical, 0)::bigint AS critical, coalesce(c.high, 0)::bigint AS high,
  coalesce(c.medium, 0)::bigint AS medium, coalesce(c.low, 0)::bigint AS low,
  coalesce(c.unknown, 0)::bigint AS unknown, coalesce(c.fixable, 0)::bigint AS fixable,
  coalesce(c.secrets, 0)::bigint AS secrets, coalesce(c.ignored, 0)::bigint AS ignored, cl.agent_version
FROM apps a
JOIN app_revisions r ON r.app_id = a.id AND r.number = a.deployed_revision
JOIN environments e ON e.id = a.environment_id
JOIN clusters cl ON cl.id = e.cluster_id
LEFT JOIN LATERAL (
  SELECT n.subject, n.status, n.message, n.finished_at FROM scans n
  WHERE n.subject = split_part(coalesce(r.resolved_image, r.spec->>'image'), '@', 2)
  ORDER BY n.created_at DESC LIMIT 1
) s ON true
LEFT JOIN LATERAL (
  SELECT count(*) FILTER (WHERE f.kind = 'vulnerability' AND f.severity = 'critical' AND ig.id IS NULL) AS critical,
    count(*) FILTER (WHERE f.kind = 'vulnerability' AND f.severity = 'high' AND ig.id IS NULL) AS high,
    count(*) FILTER (WHERE f.kind = 'vulnerability' AND f.severity = 'medium' AND ig.id IS NULL) AS medium,
    count(*) FILTER (WHERE f.kind = 'vulnerability' AND f.severity = 'low' AND ig.id IS NULL) AS low,
    count(*) FILTER (WHERE f.kind = 'vulnerability' AND f.severity = 'unknown' AND ig.id IS NULL) AS unknown,
    count(*) FILTER (WHERE f.kind = 'vulnerability' AND f.fixed <> '' AND ig.id IS NULL) AS fixable,
    count(*) FILTER (WHERE f.kind = 'secret' AND ig.id IS NULL) AS secrets,
    count(*) FILTER (WHERE ig.id IS NOT NULL) AS ignored
  FROM findings f
  LEFT JOIN app_finding_ignores ig ON ig.app_id = a.id AND ig.kind = f.kind AND ig.rule_id = f.rule_id AND ig.package = f.package
    AND ig.ended_at IS NULL AND ig.expires_at > now()
  WHERE f.subject = s.subject AND f.resolved_at IS NULL
) c ON s.subject IS NOT NULL
WHERE a.environment_id = $1;

-- name: ImageScanSummary :one
-- The latest scan of one image digest, with its open findings counted. Findings the app
-- ignores for now are counted apart.
SELECT s.status, s.message, s.finished_at,
  count(f.*) FILTER (WHERE f.kind = 'vulnerability' AND f.severity = 'critical' AND ig.id IS NULL)::bigint AS critical,
  count(f.*) FILTER (WHERE f.kind = 'vulnerability' AND f.severity = 'high' AND ig.id IS NULL)::bigint AS high,
  count(f.*) FILTER (WHERE f.kind = 'vulnerability' AND f.severity = 'medium' AND ig.id IS NULL)::bigint AS medium,
  count(f.*) FILTER (WHERE f.kind = 'vulnerability' AND f.severity = 'low' AND ig.id IS NULL)::bigint AS low,
  count(f.*) FILTER (WHERE f.kind = 'vulnerability' AND f.severity = 'unknown' AND ig.id IS NULL)::bigint AS unknown,
  count(f.*) FILTER (WHERE f.kind = 'vulnerability' AND f.fixed <> '' AND ig.id IS NULL)::bigint AS fixable,
  count(f.*) FILTER (WHERE f.kind = 'secret' AND ig.id IS NULL)::bigint AS secrets,
  count(f.*) FILTER (WHERE ig.id IS NOT NULL)::bigint AS ignored
FROM (SELECT n.subject, n.status, n.message, n.finished_at FROM scans n WHERE n.subject = @subject ORDER BY n.created_at DESC LIMIT 1) s
LEFT JOIN findings f ON f.subject = s.subject AND f.resolved_at IS NULL
LEFT JOIN app_finding_ignores ig ON ig.app_id = @app_id AND ig.kind = f.kind AND ig.rule_id = f.rule_id AND ig.package = f.package
  AND ig.ended_at IS NULL AND ig.expires_at > now()
GROUP BY s.status, s.message, s.finished_at;

-- name: SubjectFindings :many
-- The open findings of one image, most severe first, each with the app's active ignore of it.
SELECT f.kind, f.rule_id, f.package, f.installed, f.fixed, f.severity, f.title, f.location, f.url, f.first_seen, f.origin,
  ig.id AS ignore_id, ig.reason AS ignore_reason, ig.expires_at AS ignore_expires_at,
  ig.created_at AS ignore_created_at, u.email AS ignored_by_email
FROM findings f
LEFT JOIN app_finding_ignores ig ON ig.app_id = @app_id AND ig.kind = f.kind AND ig.rule_id = f.rule_id AND ig.package = f.package
  AND ig.ended_at IS NULL AND ig.expires_at > now()
LEFT JOIN users u ON u.id = ig.created_by
WHERE f.subject = @subject AND f.resolved_at IS NULL
ORDER BY CASE f.severity WHEN 'critical' THEN 0 WHEN 'high' THEN 1 WHEN 'medium' THEN 2 WHEN 'low' THEN 3 ELSE 4 END,
  (f.fixed = ''), f.package, f.rule_id;

-- name: UnscannedDeployedImages :many
-- Deployed digests with no scan to show: never scanned, or whose scans all failed and are
-- due another try. The first failure in a day is tried again after 5 minutes and the second
-- after 30, since most are passing: a busy cluster, an agent that restarted, a registry that
-- was down. From the third on it's every 6 hours, so an image that can't be scanned at all
-- costs its cluster little. A build's own image is left alone while its build Job may still
-- be scanning it.
SELECT DISTINCT ON (d.digest) d.digest, d.image, e.cluster_id, c.agent_version
FROM (
  SELECT split_part(coalesce(r.resolved_image, r.spec->>'image'), '@', 2) AS digest,
    coalesce(r.resolved_image, r.spec->>'image') AS image, a.environment_id
  FROM apps a JOIN app_revisions r ON r.app_id = a.id AND r.number = a.deployed_revision
) d
JOIN environments e ON e.id = d.environment_id
JOIN clusters c ON c.id = e.cluster_id
WHERE d.digest LIKE 'sha256:%'
  AND NOT EXISTS (SELECT 1 FROM scans s WHERE s.subject = d.digest AND s.status <> 'failed')
  AND NOT EXISTS (
    SELECT 1 FROM (
      SELECT count(*) AS tries, max(coalesce(f.finished_at, f.created_at)) AS last_failed
      FROM scans f WHERE f.subject = d.digest AND f.created_at > now() - interval '24 hours'
    ) t
    WHERE t.last_failed > now() - CASE t.tries WHEN 1 THEN interval '5 minutes' WHEN 2 THEN interval '30 minutes' ELSE interval '6 hours' END)
  AND NOT EXISTS (SELECT 1 FROM builds b WHERE b.image_digest = d.digest AND b.finished_at > now() - interval '30 minutes')
ORDER BY d.digest, e.cluster_id;

-- name: QueueImageScan :exec
INSERT INTO scans (id, kind, subject, cluster_id, status, image) VALUES ($1, 'image', $2, $3, 'queued', $4);

-- name: ClaimQueuedScan :one
-- Claims a cluster's oldest queued scan, unless the cluster already runs as many as it may.
-- One backend replica holds a cluster's agent and so claims for it. Should two ever claim
-- at the same moment, the cluster runs one scan more for a while, which is harmless.
UPDATE scans SET status = 'scanning', dispatched_at = now()
WHERE scans.id = (SELECT n.id FROM scans n WHERE n.status = 'queued' AND n.cluster_id = @cluster_id ORDER BY n.created_at LIMIT 1 FOR UPDATE SKIP LOCKED)
  AND (SELECT count(*) FROM scans r WHERE r.status = 'scanning' AND r.cluster_id = @cluster_id) < @max_running::int
RETURNING *;

-- name: ScansInFlight :many
-- The scans a cluster was sent and hasn't answered, oldest first.
SELECT * FROM scans WHERE status = 'scanning' AND cluster_id = $1 ORDER BY dispatched_at, created_at;

-- name: GetScanForCluster :one
SELECT * FROM scans WHERE id = $1 AND cluster_id = $2 FOR UPDATE;

-- name: SetScanPending :exec
UPDATE scans SET status = 'pending' WHERE id = $1;

-- name: ExpireScans :exec
UPDATE scans SET status = 'failed', message = 'The scan stopped reporting and timed out.', finished_at = now()
WHERE status = 'scanning' AND dispatched_at < now() - interval '10 minutes';

-- name: RematchDeployedScans :exec
-- Matches the SBOMs of deployed images again once their last match is 6 hours old, so new
-- CVEs show up without pulling the images again, and those of the base images apps can move
-- to. One matched before its OS was kept is matched at once.
UPDATE scans s SET status = 'pending'
WHERE s.status = 'succeeded' AND (s.finished_at < now() - interval '6 hours'
    OR EXISTS (SELECT 1 FROM sboms b WHERE b.digest = s.subject AND b.os IS NULL))
  AND s.id = (SELECT n.id FROM scans n WHERE n.subject = s.subject ORDER BY n.created_at DESC LIMIT 1)
  AND EXISTS (SELECT 1 FROM sboms b WHERE b.digest = s.subject)
  AND (EXISTS (SELECT 1 FROM apps a JOIN app_revisions r ON r.app_id = a.id AND r.number = a.deployed_revision
      WHERE split_part(coalesce(r.resolved_image, r.spec->>'image'), '@', 2) = s.subject)
    OR EXISTS (SELECT 1 FROM base_images i WHERE i.scan_digest = s.subject));

-- name: AppDeployedImage :one
-- The image an app has deployed, once pinned by digest, and the cluster it runs on.
SELECT split_part(coalesce(r.resolved_image, r.spec->>'image'), '@', 2)::text AS digest,
  coalesce(r.resolved_image, r.spec->>'image')::text AS image, e.cluster_id, c.agent_version
FROM apps a
JOIN app_revisions r ON r.app_id = a.id AND r.number = a.deployed_revision
JOIN environments e ON e.id = a.environment_id
JOIN clusters c ON c.id = e.cluster_id
WHERE a.id = $1;

-- name: SubjectBusy :one
-- Whether an image's latest scan is still under way.
SELECT EXISTS (SELECT 1 FROM scans WHERE subject = $1 AND status IN ('queued', 'scanning', 'pending', 'matching'));

-- name: HasSBOM :one
SELECT EXISTS (SELECT 1 FROM sboms WHERE digest = $1);

-- name: CreateImageScan :exec
INSERT INTO scans (id, kind, subject, cluster_id, status, image) VALUES ($1, 'image', $2, $3, $4, $5);

-- name: CreateBuildScan :exec
-- A scan of a build's image that the build's own Job doesn't do.
INSERT INTO scans (id, kind, subject, build_id, cluster_id, status, image) VALUES ($1, 'image', $2, $3, $4, 'queued', $5);

-- name: EnvironmentsRunningDigest :many
-- The environments with an app deployed at an image digest, so their canvases can refresh.
SELECT DISTINCT a.environment_id
FROM apps a JOIN app_revisions r ON r.app_id = a.id AND r.number = a.deployed_revision
WHERE split_part(coalesce(r.resolved_image, r.spec->>'image'), '@', 2) = @digest::text;
