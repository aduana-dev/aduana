-- Updates of the base image under apps built with buildpacks.

-- name: BuildpacksInUse :one
-- Whether any app was built with buildpacks. Until then no registry needs asking.
SELECT EXISTS (SELECT 1 FROM builds WHERE builder = 'buildpacks' AND status = 'succeeded');

-- name: ClaimBaseCheck :one
-- Lets one replica check a base image, once per interval.
INSERT INTO base_images (source) VALUES (@source)
ON CONFLICT (source) DO UPDATE SET checked_at = now()
  WHERE base_images.checked_at < now() - make_interval(secs => @every_seconds::int)
RETURNING *;

-- name: RetryBaseCheck :exec
-- After a check that failed: the next one comes sooner than usual.
UPDATE base_images SET checked_at = now() - make_interval(secs => @elapsed_seconds::int) WHERE source = @source;

-- name: SetBaseImage :exec
UPDATE base_images SET image = @image, digest = @digest, digests = @digests::text[], scan_digest = @scan_digest, arch = @arch,
  changed_at = CASE WHEN digest = @digest THEN changed_at ELSE now() END
WHERE source = @source;

-- name: GetBaseImage :one
SELECT * FROM base_images WHERE source = $1 AND digest <> '';

-- name: BaseScanCluster :one
-- The cluster that scans a new base image: the last one that built with buildpacks, since it
-- downloaded a base image for that.
SELECT c.id, c.agent_version FROM builds b JOIN clusters c ON c.id = b.cluster_id
WHERE b.builder = 'buildpacks' AND b.status = 'succeeded' AND c.last_seen_at > now() - interval '5 minutes'
ORDER BY b.finished_at DESC LIMIT 1;

-- name: NeedsBaseScan :one
-- Whether a base image has no scan to show: never scanned, or only failed over an hour ago.
SELECT NOT EXISTS (SELECT 1 FROM scans WHERE subject = $1 AND (status <> 'failed' OR created_at > now() - interval '1 hour'));

-- name: ImageFacts :one
-- What the package list of an image says about its OS. Unknown until it's matched.
SELECT COALESCE(os, '')::text AS os, arch FROM sboms WHERE digest = $1;

-- name: BuildOfImage :one
-- The build that made an image, preferably this app's own: a copied app runs another's.
SELECT * FROM builds WHERE image_digest = @digest AND status = 'succeeded'
ORDER BY (app_id = @app_id) DESC, created_at DESC LIMIT 1;

-- name: BuildOfCommit :one
-- The app's last real build of a commit, to build it again.
SELECT id FROM builds WHERE app_id = $1 AND commit_sha = $2 AND kind = 'build' ORDER BY created_at DESC LIMIT 1;

-- name: BaseUpdateFixes :many
-- The open OS vulnerabilities of an image that a base image doesn't have. The versions are
-- compared too: the two images are matched at different times, so a vulnerability published in
-- between shows for only one of them although both have the same package.
SELECT f.rule_id, f.package, f.installed, f.severity FROM findings f
WHERE f.subject = @subject AND f.kind = 'vulnerability' AND f.origin = 'os' AND f.resolved_at IS NULL
  AND NOT EXISTS (SELECT 1 FROM findings b WHERE b.subject = @base AND b.kind = f.kind AND b.rule_id = f.rule_id
    AND b.package = f.package AND b.resolved_at IS NULL)
  AND NOT EXISTS (SELECT 1 FROM sboms s WHERE s.digest = @base AND s.os_packages ->> f.package = f.installed);

-- name: BaseUpdateAdds :one
-- How many open vulnerabilities a base image has that the image doesn't: newer packages can
-- have their own.
SELECT count(*)::int FROM findings b
WHERE b.subject = @base AND b.kind = 'vulnerability' AND b.origin = 'os' AND b.resolved_at IS NULL
  AND NOT EXISTS (SELECT 1 FROM findings f WHERE f.subject = @subject AND f.kind = b.kind AND f.rule_id = b.rule_id
    AND f.package = b.package AND f.resolved_at IS NULL)
  AND NOT EXISTS (SELECT 1 FROM sboms s WHERE s.digest = @subject AND s.os_packages ->> b.package = b.installed);

-- name: DropOldBaseImages :exec
-- Rows of images the configuration named before. A day leaves room for replicas that still
-- run with the old one.
DELETE FROM base_images WHERE source <> @source AND checked_at < now() - interval '1 day';

-- name: CreateRebase :one
-- base_image is the one to move to.
INSERT INTO builds (app_id, cluster_id, commit_sha, commit_message, image, triggered_by, status, kind, rebased_from, builder, builder_image, base_image)
VALUES (@app_id, @cluster_id, @commit_sha, @commit_message, @image, sqlc.narg(triggered_by), 'queued', 'rebase', @rebased_from, 'buildpacks', @builder_image, @base_image)
RETURNING *;

-- name: OpenRebase :one
-- The app's rebase that isn't over yet: running, held for its scan, or waiting for approval.
SELECT b.id, b.base_image, b.status, COALESCE(g.status, '')::text AS gate,
  EXISTS (SELECT 1 FROM deploy_requests r WHERE r.build_id = b.id AND r.status = 'pending')::boolean AS requested
FROM builds b LEFT JOIN build_gates g ON g.build_id = b.id
WHERE b.app_id = $1 AND b.kind = 'rebase' AND (b.status IN ('queued', 'dispatched', 'running') OR g.status = 'waiting'
  OR EXISTS (SELECT 1 FROM deploy_requests r WHERE r.build_id = b.id AND r.status = 'pending'))
ORDER BY b.created_at DESC LIMIT 1;

-- name: LastRebase :one
-- The app's latest rebase from the image it runs, to say why it didn't go out.
SELECT b.id, b.status, b.message, b.base_image, COALESCE(g.status, '')::text AS gate, COALESCE(g.message, '')::text AS gate_message
FROM builds b LEFT JOIN build_gates g ON g.build_id = b.id
WHERE b.app_id = @app_id AND b.kind = 'rebase' AND split_part(b.rebased_from, '@', 2) = @running::text
ORDER BY b.created_at DESC LIMIT 1;

-- name: RebasedFromRunning :one
-- The digest of the image an app runs, when @digest was made from it by a rebase.
SELECT split_part(b.rebased_from, '@', 2)::text AS running
FROM builds b JOIN apps a ON a.id = b.app_id
JOIN app_revisions r ON r.app_id = a.id AND r.number = a.deployed_revision
WHERE b.app_id = @app_id AND b.kind = 'rebase' AND b.status = 'succeeded' AND b.image_digest = @digest
  AND split_part(b.rebased_from, '@', 2) = split_part(coalesce(r.resolved_image, r.spec->>'image'), '@', 2)
ORDER BY b.created_at DESC LIMIT 1;

-- name: SameInImage :many
-- Which of an image's open findings another image has too: the same finding, or the same
-- version of the package it's in.
SELECT f.kind, f.rule_id, f.package, f.installed FROM findings f
WHERE f.subject = @subject AND f.resolved_at IS NULL AND (
  EXISTS (SELECT 1 FROM findings o WHERE o.subject = @other AND o.kind = f.kind AND o.rule_id = f.rule_id
    AND o.package = f.package AND o.resolved_at IS NULL)
  OR f.kind = 'vulnerability' AND EXISTS (SELECT 1 FROM sboms s WHERE s.digest = @other AND s.os_packages ->> f.package = f.installed));

-- name: StaleRebaseRequests :many
-- Withdraws the app's waiting requests to deploy a rebase, for a newer one.
UPDATE deploy_requests SET status = 'stale', decided_at = now()
WHERE app_id = $1 AND build_id IS NOT NULL AND status = 'pending' RETURNING id;

-- name: BuildHasPendingRequest :one
SELECT EXISTS (SELECT 1 FROM deploy_requests WHERE build_id = $1 AND status = 'pending');
