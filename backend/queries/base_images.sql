-- Updates of apps built with buildpacks: a newer base image under them, or a rebuild on newer
-- buildpacks. builds.moved_to is the digest an update of either kind brings an app to.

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
  changed_at = CASE WHEN digest = @digest THEN changed_at ELSE now() END,
  paused_at = CASE WHEN digest = @digest THEN paused_at END, resumed_at = CASE WHEN digest = @digest THEN resumed_at END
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
-- Only scans the platform asked for count, not what a build reported about its own image.
SELECT NOT EXISTS (SELECT 1 FROM scans WHERE subject = $1 AND build_id IS NULL AND (status <> 'failed' OR created_at > now() - interval '1 hour'));

-- name: ImageFacts :one
-- What the package list of an image says about its OS. Unknown until it's matched.
SELECT COALESCE(os, '')::text AS os, arch FROM sboms WHERE digest = $1;

-- name: BuildOfImage :one
-- The build that made an image: this app's own, or one of an app in the same project, since a
-- copied app runs another's. Builds of other projects are none of its business.
SELECT b.* FROM builds b JOIN apps o ON o.id = b.app_id JOIN environments oe ON oe.id = o.environment_id
WHERE b.image_digest = @digest AND b.status = 'succeeded'
  AND oe.project_id = (SELECT e.project_id FROM apps a JOIN environments e ON e.id = a.environment_id WHERE a.id = @app_id)
ORDER BY (b.app_id = @app_id) DESC, b.created_at DESC LIMIT 1;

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
DELETE FROM base_images WHERE NOT source = ANY(@sources::text[]) AND checked_at < now() - interval '1 day';

-- name: CreateRebase :one
-- base_image is the one to move to.
INSERT INTO builds (app_id, cluster_id, commit_sha, commit_message, image, triggered_by, status, kind, rebased_from, builder, builder_image, base_image, automatic, runtimes, settings_hash)
VALUES (@app_id, @cluster_id, @commit_sha, @commit_message, @image, sqlc.narg(triggered_by), 'queued', 'rebase', @rebased_from, 'buildpacks', @builder_image, @base_image, @automatic, @runtimes::text[], @settings_hash)
RETURNING *;

-- name: CreateRebuild :one
-- builder_image is the one to build with. The platform starts these, so nobody triggered it.
INSERT INTO builds (app_id, cluster_id, commit_sha, commit_message, image, status, kind, rebased_from, builder, builder_image, automatic, settings_hash)
VALUES (@app_id, @cluster_id, @commit_sha, @commit_message, @image, 'queued', 'rebuild', @rebased_from, 'buildpacks', @builder_image, true, @settings_hash)
RETURNING *;

-- name: OpenRebase :one
-- The app's rebase or rebuild that isn't over yet: running, held for its scan, or waiting for approval.
SELECT b.id, b.kind, b.moved_to, b.status, COALESCE(g.status, '')::text AS gate,
  EXISTS (SELECT 1 FROM deploy_requests r WHERE r.build_id = b.id AND r.status = 'pending')::boolean AS requested
FROM builds b LEFT JOIN build_gates g ON g.build_id = b.id
WHERE b.app_id = $1 AND b.kind <> 'build' AND (b.status IN ('queued', 'dispatched', 'running') OR g.status = 'waiting'
  OR EXISTS (SELECT 1 FROM deploy_requests r WHERE r.build_id = b.id AND r.status = 'pending'))
ORDER BY b.created_at DESC LIMIT 1;

-- name: LastRebase :one
-- The app's latest rebase or rebuild from the image it runs, to say why it didn't go out.
SELECT b.id, b.status, b.message, b.moved_to, b.outcome, COALESCE(g.status, '')::text AS gate, COALESCE(g.message, '')::text AS gate_message
FROM builds b LEFT JOIN build_gates g ON g.build_id = b.id
WHERE b.app_id = @app_id AND b.kind = @kind AND split_part(b.rebased_from, '@', 2) = @running::text
ORDER BY b.created_at DESC LIMIT 1;

-- name: RebasedFromRunning :one
-- The digest of the image an app runs, when @digest was made to replace it by a rebase or a
-- rebuild.
SELECT split_part(b.rebased_from, '@', 2)::text AS running, b.kind
FROM builds b JOIN apps a ON a.id = b.app_id
JOIN app_revisions r ON r.app_id = a.id AND r.number = a.deployed_revision
WHERE b.app_id = @app_id AND b.kind <> 'build' AND b.status = 'succeeded' AND b.image_digest = @digest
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
-- Withdraws the app's waiting requests to deploy a rebase or rebuild, for a newer one.
UPDATE deploy_requests SET status = 'stale', decided_at = now()
WHERE app_id = $1 AND build_id IS NOT NULL AND status = 'pending' RETURNING id, build_id, requested_by;

-- name: BuildHasPendingRequest :one
SELECT EXISTS (SELECT 1 FROM deploy_requests WHERE build_id = $1 AND status = 'pending');

-- Automatic updates.

-- name: GetAppBaseUpdates :one
SELECT * FROM app_base_updates WHERE app_id = $1;

-- name: SetBaseUpdateMode :exec
INSERT INTO app_base_updates (app_id, mode, updated_by) VALUES ($1, $2, $3)
ON CONFLICT (app_id) DO UPDATE SET mode = EXCLUDED.mode, updated_by = EXCLUDED.updated_by, updated_at = now();

-- name: SetAutomaticRebuild :exec
INSERT INTO app_base_updates (app_id, rebuild, updated_by) VALUES ($1, $2, $3)
ON CONFLICT (app_id) DO UPDATE SET rebuild = EXCLUDED.rebuild, updated_by = EXCLUDED.updated_by, updated_at = now();

-- name: CopyBaseUpdateMode :exec
-- A copied app updates the same way. What the original skips doesn't concern it.
INSERT INTO app_base_updates (app_id, mode, rebuild, updated_by)
SELECT @to_app_id::uuid, src.mode, src.rebuild, sqlc.narg(updated_by)::uuid FROM app_base_updates src WHERE src.app_id = @from_app_id::uuid
ON CONFLICT (app_id) DO NOTHING;

-- name: RestoreBaseUpdates :exec
-- Apps deleted before rebuilds existed say nothing about them.
INSERT INTO app_base_updates (app_id, mode, skipped_digest, skipped_reason, skipped_at, updated_by, updated_at,
  rebuild, skipped_builder, skipped_builder_reason, skipped_builder_at)
SELECT v.app_id, v.mode, v.skipped_digest, v.skipped_reason, v.skipped_at, v.updated_by, v.updated_at,
  COALESCE(v.rebuild, true), COALESCE(v.skipped_builder, ''), COALESCE(v.skipped_builder_reason, ''), v.skipped_builder_at
FROM jsonb_populate_recordset(NULL::app_base_updates, @rows::jsonb) v;

-- name: SkipBaseImage :exec
-- Going back from a base image that already failed keeps the failure as the reason: failures
-- are what pause a base image for everyone.
INSERT INTO app_base_updates (app_id, skipped_digest, skipped_reason, skipped_at) VALUES (@app_id, @digest, @reason, now())
ON CONFLICT (app_id) DO UPDATE SET skipped_digest = EXCLUDED.skipped_digest, skipped_reason = EXCLUDED.skipped_reason, skipped_at = now()
WHERE NOT (app_base_updates.skipped_digest = EXCLUDED.skipped_digest AND app_base_updates.skipped_reason = 'unhealthy');

-- name: SkipBuilder :exec
-- As SkipBaseImage, for the builder a rebuild uses.
INSERT INTO app_base_updates (app_id, skipped_builder, skipped_builder_reason, skipped_builder_at) VALUES (@app_id, @digest, @reason, now())
ON CONFLICT (app_id) DO UPDATE SET skipped_builder = EXCLUDED.skipped_builder, skipped_builder_reason = EXCLUDED.skipped_builder_reason, skipped_builder_at = now()
WHERE NOT (app_base_updates.skipped_builder = EXCLUDED.skipped_builder AND app_base_updates.skipped_builder_reason = 'unhealthy');

-- name: BaseUpdateCandidates :many
-- Healthy apps that run on another base image than the current one and get updates by
-- themselves, taking turns between projects. Left out are apps that skip this base image or
-- already wait for approval to move to it or of a rebuild, which brings it, that are changing right now, whose new code is
-- being built and brings the new base image along, that failed to update to it three times or
-- in the last hour, and whose cluster or build cluster isn't connected: what's known about
-- them is old, and an update would wait there while others could go.
SELECT a.id, a.name, a.environment_id, e.project_id, e.cluster_id, COALESCE(u.mode, 'fixes')::text AS mode
FROM apps a
JOIN environments e ON e.id = a.environment_id
JOIN clusters c ON c.id = e.cluster_id AND c.last_seen_at > now() - interval '2 minutes'
JOIN clusters k ON k.id = COALESCE(c.build_cluster_id, c.id) AND k.last_seen_at > now() - interval '2 minutes'
JOIN app_revisions r ON r.app_id = a.id AND r.number = a.deployed_revision
JOIN workload_status w ON w.app_id = a.id
JOIN LATERAL (
  SELECT x.builder, x.base_image FROM builds x JOIN apps o ON o.id = x.app_id JOIN environments oe ON oe.id = o.environment_id
  WHERE x.image_digest = split_part(coalesce(r.resolved_image, r.spec->>'image'), '@', 2) AND x.image_digest <> '' AND x.status = 'succeeded'
    AND oe.project_id = e.project_id
  ORDER BY (x.app_id = a.id) DESC, x.created_at DESC LIMIT 1
) b ON b.builder = 'buildpacks' AND b.base_image LIKE '%@sha256:%'
LEFT JOIN app_base_updates u ON u.app_id = a.id
WHERE NOT split_part(b.base_image, '@', 2) = ANY(@digests::text[])
  AND COALESCE(u.mode, 'fixes') <> 'manual' AND COALESCE(u.skipped_digest, '') <> @digest::text
  AND a.stopped_at IS NULL AND w.phase = 'healthy'
  AND NOT EXISTS (SELECT 1 FROM pr_environments p WHERE p.environment_id = e.id)
  AND NOT EXISTS (SELECT 1 FROM deploy_runs d WHERE d.app_id = a.id AND d.status IN ('building', 'deploying'))
  AND NOT EXISTS (SELECT 1 FROM builds n WHERE n.app_id = a.id AND n.status IN ('queued', 'dispatched', 'running'))
  AND NOT EXISTS (SELECT 1 FROM deploy_requests q JOIN builds n ON n.id = q.build_id
    WHERE n.app_id = a.id AND q.status = 'pending' AND (n.moved_to = @digest::text OR n.kind = 'rebuild'))
  AND NOT EXISTS (SELECT 1 FROM builds f WHERE f.app_id = a.id AND f.status = 'failed' AND f.moved_to = @digest::text
    GROUP BY f.app_id HAVING count(*) >= 3 OR max(f.finished_at) > now() - interval '1 hour')
ORDER BY row_number() OVER (PARTITION BY e.project_id ORDER BY a.created_at), a.created_at;

-- name: RebuildCandidates :many
-- As BaseUpdateCandidates, for rebuilds: apps whose image was built with other buildpacks than
-- the current ones, and has vulnerabilities in its runtime that newer ones could fix. An app
-- whose rebuild fixed nothing waits a week, however many builders come out meanwhile, unless
-- something new was found since: its repo may pin the version. So does one whose rebuilds
-- failed three times, since newer buildpacks drop old versions.
SELECT a.id, a.name, a.environment_id, e.project_id, e.cluster_id, COALESCE(u.mode, 'fixes')::text AS mode
FROM apps a
JOIN environments e ON e.id = a.environment_id
JOIN clusters c ON c.id = e.cluster_id AND c.last_seen_at > now() - interval '2 minutes'
JOIN clusters k ON k.id = COALESCE(c.build_cluster_id, c.id) AND k.last_seen_at > now() - interval '2 minutes'
JOIN app_revisions r ON r.app_id = a.id AND r.number = a.deployed_revision
JOIN workload_status w ON w.app_id = a.id
JOIN repo_links l ON l.app_id = a.id AND l.builder = 'buildpacks'
JOIN LATERAL (
  SELECT x.builder, x.builder_image, x.image_digest, x.commit_sha FROM builds x JOIN apps o ON o.id = x.app_id JOIN environments oe ON oe.id = o.environment_id
  WHERE x.image_digest = split_part(coalesce(r.resolved_image, r.spec->>'image'), '@', 2) AND x.image_digest <> '' AND x.status = 'succeeded'
    AND oe.project_id = e.project_id
  ORDER BY (x.app_id = a.id) DESC, x.created_at DESC LIMIT 1
) b ON b.builder = 'buildpacks' AND b.builder_image LIKE '%@sha256:%'
LEFT JOIN app_base_updates u ON u.app_id = a.id
WHERE NOT split_part(b.builder_image, '@', 2) = ANY(@digests::text[])
  AND COALESCE(u.rebuild, true) AND COALESCE(u.mode, 'fixes') <> 'manual' AND COALESCE(u.skipped_builder, '') <> @digest::text
  AND a.stopped_at IS NULL AND w.phase = 'healthy'
  AND EXISTS (SELECT 1 FROM findings f WHERE f.subject = b.image_digest AND f.kind = 'vulnerability' AND f.origin = 'runtime' AND f.fixed <> '' AND f.resolved_at IS NULL
    AND NOT EXISTS (SELECT 1 FROM app_finding_ignores ig WHERE ig.app_id = a.id AND ig.kind = f.kind AND ig.rule_id = f.rule_id
      AND ig.package = f.package AND ig.ended_at IS NULL AND ig.expires_at > now())
    AND NOT EXISTS (SELECT 1 FROM builds t JOIN findings g ON g.subject = split_part(t.rebased_from, '@', 2) AND g.kind = f.kind
        AND g.rule_id = f.rule_id AND g.package = f.package AND g.first_seen < t.outcome_at
      WHERE t.app_id = a.id AND t.kind = 'rebuild' AND t.outcome = 'no_gain' AND t.commit_sha = b.commit_sha
        AND (t.moved_to = @digest::text OR t.outcome_at > now() - interval '7 days')))
  AND NOT EXISTS (SELECT 1 FROM pr_environments p WHERE p.environment_id = e.id)
  AND NOT EXISTS (SELECT 1 FROM deploy_runs d WHERE d.app_id = a.id AND d.status IN ('building', 'deploying'))
  AND NOT EXISTS (SELECT 1 FROM builds n WHERE n.app_id = a.id AND n.status IN ('waiting', 'queued', 'dispatched', 'running'))
  AND NOT EXISTS (SELECT 1 FROM deploy_requests q JOIN builds n ON n.id = q.build_id
    WHERE n.app_id = a.id AND q.status = 'pending' AND n.moved_to = @digest::text)
  AND NOT EXISTS (SELECT 1 FROM builds f WHERE f.app_id = a.id AND f.status = 'failed' AND f.moved_to = @digest::text
    GROUP BY f.app_id HAVING count(*) >= 3 OR max(f.finished_at) > now() - interval '1 hour')
  AND (SELECT count(*) FROM builds f WHERE f.app_id = a.id AND f.kind = 'rebuild' AND f.status = 'failed' AND f.commit_sha = b.commit_sha
    AND f.finished_at > now() - interval '7 days') < 3
ORDER BY row_number() OVER (PARTITION BY e.project_id ORDER BY a.created_at), a.created_at;

-- name: RuntimeFindings :many
-- The vulnerabilities in an image's runtime that newer buildpacks could fix, without the ones
-- the app ignores for now. Most severe first.
SELECT f.rule_id, f.package, f.installed, f.fixed, f.severity FROM findings f
WHERE f.subject = @subject AND f.kind = 'vulnerability' AND f.origin = 'runtime' AND f.fixed <> '' AND f.resolved_at IS NULL
  AND NOT EXISTS (SELECT 1 FROM app_finding_ignores ig WHERE ig.app_id = @app_id AND ig.kind = f.kind AND ig.rule_id = f.rule_id
    AND ig.package = f.package AND ig.ended_at IS NULL AND ig.expires_at > now())
ORDER BY CASE f.severity WHEN 'critical' THEN 0 WHEN 'high' THEN 1 WHEN 'medium' THEN 2 WHEN 'low' THEN 3 ELSE 4 END, f.package, f.rule_id;

-- name: StillInImage :many
-- Which vulnerabilities an image has, whatever the version of their package.
SELECT DISTINCT rule_id, package FROM findings WHERE subject = $1 AND kind = 'vulnerability' AND resolved_at IS NULL;

-- name: ImageRuntimes :one
-- The runtimes in an image, as the build that made it reported them. A cluster says itself
-- which digest its build made, and what an image holds is kept once for everyone. So only the
-- build whose scan listed the image's packages counts or, when a scan of its own did, a build
-- of the cluster that ran it.
SELECT b.runtimes FROM sboms s JOIN scans n ON n.id = s.scan_id JOIN builds b ON b.image_digest = s.digest AND b.status = 'succeeded'
JOIN apps a ON a.id = b.app_id JOIN environments e ON e.id = a.environment_id
WHERE s.digest = $1 AND (n.build_id = b.id OR n.build_id IS NULL AND n.cluster_id IN (b.cluster_id, e.cluster_id))
ORDER BY b.created_at LIMIT 1;

-- name: LockBaseImage :one
-- Held while an automatic update is queued, so replicas count what's under way one at a time.
SELECT * FROM base_images WHERE source = $1 FOR UPDATE;

-- name: BaseUpdatesUnderWay :one
-- How many updates of a kind a cluster's apps are going through, from queued until healthy.
-- One waiting for approval isn't: people may take days.
SELECT count(*)::int FROM builds b
JOIN apps a ON a.id = b.app_id JOIN environments e ON e.id = a.environment_id
WHERE e.cluster_id = @cluster_id AND b.kind = @kind AND (b.status IN ('queued', 'dispatched', 'running')
  OR EXISTS (SELECT 1 FROM deploy_runs r WHERE r.build_id = b.id AND r.status IN ('building', 'deploying')));

-- name: BaseImageTrials :one
-- How a base image or builder has done so far: apps that stayed healthy on it, and automatic updates to
-- it, on any cluster, whose outcome isn't known yet.
SELECT count(DISTINCT b.app_id) FILTER (WHERE b.outcome = 'healthy')::int AS worked,
  count(*) FILTER (WHERE b.automatic AND (b.status IN ('queued', 'dispatched', 'running')
    OR b.outcome = '' AND EXISTS (SELECT 1 FROM deploy_runs r WHERE r.build_id = b.id AND r.status IN ('building', 'deploying', 'succeeded'))))::int AS under_way
FROM builds b WHERE b.moved_to = @digest::text;

-- name: UpdatesNeverStarted :many
-- Updates no cluster picked up. They must not hold up the ones other clusters could do.
SELECT id FROM builds WHERE kind <> 'build' AND status = 'queued' AND created_at < now() - interval '15 minutes';

-- name: BaseUpdatesToJudge :many
-- Updates that were deployed and whose outcome isn't known yet. applied tells an app that
-- broke from a cluster that never took the deploy.
SELECT b.id, b.app_id, b.kind, b.automatic, a.name, a.environment_id, e.project_id, r.status AS run, r.finished_at, (d.status = 'applied')::boolean AS applied
FROM builds b
JOIN deploy_runs r ON r.build_id = b.id
JOIN deployments d ON d.id = r.deployment_id
JOIN apps a ON a.id = b.app_id JOIN environments e ON e.id = a.environment_id
WHERE b.kind <> 'build' AND b.outcome = '' AND r.status IN ('deploying', 'succeeded', 'failed', 'timed_out', 'superseded')
ORDER BY r.started_at;

-- name: SetRebaseOutcome :execrows
UPDATE builds SET outcome = @outcome, outcome_at = now() WHERE id = @id AND outcome = '';

-- name: BrokenByBase :many
-- The apps that became unhealthy on what the platform moved them to, since those updates
-- were last resumed. Updates people start don't count: they could stop everyone else's.
SELECT a.name AS app, e.name AS environment, p.name AS project, p.id AS project_id
FROM builds b JOIN apps a ON a.id = b.app_id JOIN environments e ON e.id = a.environment_id JOIN projects p ON p.id = e.project_id
WHERE b.moved_to = @digest::text AND b.automatic AND b.outcome = 'unhealthy'
  AND (sqlc.narg(since)::timestamptz IS NULL OR b.outcome_at > sqlc.narg(since))
ORDER BY b.outcome_at;

-- name: OthersUseBuildpacks :one
-- Whether any other project runs an app built with buildpacks.
SELECT EXISTS (SELECT 1 FROM apps a JOIN environments e ON e.id = a.environment_id
  JOIN app_revisions r ON r.app_id = a.id AND r.number = a.deployed_revision
  WHERE e.project_id <> $1 AND r.spec->>'imageBuilder' = 'buildpacks');

-- name: PauseBaseImage :execrows
UPDATE base_images SET paused_at = now() WHERE source = @source AND digest = @digest AND paused_at IS NULL;

-- name: ResumeBaseImage :execrows
-- stopped is whether a project's own updates are held up, which needs no pause of the image.
UPDATE base_images SET paused_at = NULL, resumed_at = now() WHERE source = @source AND (paused_at IS NOT NULL OR @stopped::boolean);
