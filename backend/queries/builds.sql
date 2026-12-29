-- name: CreateGitConnection :one
INSERT INTO git_connections (name, provider, base_url, token_cipher, token_dek, webhook_cipher, webhook_dek, poll_seconds, skip_tls_verify, created_by, allowed_owners, github_app_id)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12) RETURNING *;

-- name: ListGitConnections :many
-- app_count is how many apps build from the connection, which is also what stops it being removed.
SELECT c.id, c.name, c.provider, c.base_url, c.poll_seconds, c.skip_tls_verify, c.allowed_owners, c.created_at, (c.token_cipher IS NULL)::boolean AS anonymous, c.github_app_id,
  (SELECT count(*) FROM repo_links l WHERE l.git_connection_id = c.id)::int AS app_count
FROM git_connections c ORDER BY lower(c.name);

-- name: CountGitConnectionApps :one
SELECT count(*)::int AS app_count FROM repo_links WHERE git_connection_id = $1;

-- name: GetGitConnection :one
SELECT * FROM git_connections WHERE id = $1;

-- name: DeleteGitConnection :exec
DELETE FROM git_connections WHERE id = $1;

-- name: SetRegistrySource :exec
-- Points a cluster's builds at a registry source, dropping any login of its own.
INSERT INTO registries (cluster_id, source_id) VALUES ($1, $2)
ON CONFLICT (cluster_id) DO UPDATE SET source_id = EXCLUDED.source_id, host = '', username = '',
  password_cipher = NULL, password_dek = NULL, insecure = false, updated_at = now();

-- name: GetRegistry :one
-- A cluster's build registry. With a source, host is the source's address.
SELECT r.cluster_id, r.source_id, COALESCE(s.address, r.host)::text AS host, r.username, r.password_cipher, r.password_dek,
  COALESCE(s.insecure, r.insecure)::boolean AS insecure
FROM registries r LEFT JOIN registry_sources s ON s.id = r.source_id
WHERE r.cluster_id = $1;

-- name: ListRegistries :many
SELECT r.cluster_id, r.source_id, s.name AS source_name, COALESCE(s.address, r.host)::text AS host,
  CASE WHEN r.source_id IS NULL THEN r.username ELSE '' END::text AS username, COALESCE(s.insecure, r.insecure)::boolean AS insecure
FROM registries r LEFT JOIN registry_sources s ON s.id = r.source_id;

-- name: ClustersBuildingWithSource :many
SELECT c.name FROM registries r JOIN clusters c ON c.id = r.cluster_id WHERE r.source_id = $1 ORDER BY c.name;

-- name: CreateRepoLink :exec
INSERT INTO repo_links (app_id, git_connection_id, repo, branch, dockerfile_path, wait_for_ci, build_context, build_target, build_args,
  builder, static_site, static_script, static_output)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13);

-- name: GetRepoLink :one
SELECT * FROM repo_links WHERE app_id = $1;

-- name: EnvironmentRepoApps :many
SELECT l.app_id FROM repo_links l JOIN apps a ON a.id = l.app_id WHERE a.environment_id = $1;

-- name: EnvironmentFollowingRepoApps :many
-- Repo apps that build their branch. The others run the build they were given.
SELECT l.app_id FROM repo_links l JOIN apps a ON a.id = l.app_id WHERE a.environment_id = $1 AND l.follow;

-- name: DueRepoLinks :many
SELECT l.*, c.provider, c.base_url, c.token_cipher, c.token_dek, c.github_app_id, c.skip_tls_verify
FROM repo_links l JOIN git_connections c ON c.id = l.git_connection_id
WHERE l.follow AND l.held_at IS NULL AND (l.last_polled_at IS NULL OR l.last_polled_at < now() - make_interval(secs => c.poll_seconds));

-- name: MarkPolled :exec
UPDATE repo_links SET last_polled_at = now() WHERE app_id = $1;

-- name: SetLastSeenCommit :exec
UPDATE repo_links SET last_seen_commit = $2 WHERE app_id = $1;

-- name: PollConnectionNow :exec
UPDATE repo_links SET last_polled_at = NULL WHERE git_connection_id = $1;

-- name: CreateBuild :one
INSERT INTO builds (app_id, cluster_id, commit_sha, commit_message, image, triggered_by, status) VALUES ($1, $2, $3, $4, $5, $6, $7) RETURNING *;

-- name: SetBuildTrace :exec
-- The trace of whoever queued the build, for its steps in the cluster to join.
UPDATE builds SET trace_context = $2 WHERE id = $1;

-- name: CountQueuedBuilds :one
SELECT count(*) FROM builds WHERE status = 'queued';

-- name: SetCommitMessage :exec
-- Fills in a message that wasn't recorded when the commit was built.
UPDATE builds SET commit_message = $3 WHERE app_id = $1 AND commit_sha = $2 AND commit_message = '';

-- name: CommitMessageOf :one
SELECT commit_message FROM builds WHERE app_id = $1 AND commit_sha = $2 AND commit_message <> ''
ORDER BY created_at DESC LIMIT 1;

-- name: ClaimQueuedBuild :one
-- New code goes before updates that patch what already runs.
UPDATE builds SET status = 'dispatched', dispatched_at = now()
WHERE builds.id = (SELECT n.id FROM builds n WHERE n.status = 'queued' AND n.cluster_id = $1 ORDER BY (n.kind <> 'build'), n.created_at LIMIT 1 FOR UPDATE SKIP LOCKED)
RETURNING *;

-- name: GetBuild :one
SELECT * FROM builds WHERE id = $1 AND cluster_id = $2 FOR UPDATE;

-- name: GetBuildForUpdate :one
SELECT * FROM builds WHERE id = $1 FOR UPDATE;

-- name: AppendBuildLog :exec
UPDATE builds SET status = CASE WHEN status = 'dispatched' THEN 'running' ELSE status END,
  log = right(log || @chunk::text, 262144) WHERE id = @id;

-- name: FinishBuild :exec
UPDATE builds SET status = @status, image_digest = @image_digest, message = @message, finished_at = now() WHERE id = @id;

-- name: SetBuildBuilder :exec
-- How a build is made, kept from when it's sent: the app's settings may change meanwhile.
UPDATE builds SET builder = $2, builder_image = $3, settings_hash = $4 WHERE id = $1;

-- name: SetBuildBaseImage :exec
UPDATE builds SET base_image = $2, runtimes = @runtimes::text[] WHERE id = $1;

-- name: SilentBuilds :many
-- Builds a cluster took on and never finished.
SELECT id FROM builds WHERE status IN ('dispatched', 'running') AND dispatched_at < now() - make_interval(secs => @after_seconds::int);

-- name: ListBuilds :many
SELECT b.id, b.kind, b.automatic, b.outcome, b.commit_sha, b.commit_message, b.status, b.image_digest, b.message, b.log, b.ci_checks, b.created_at, b.finished_at, u.email AS triggered_by_email
FROM builds b LEFT JOIN users u ON u.id = b.triggered_by
WHERE b.app_id = $1 ORDER BY b.created_at DESC LIMIT 10;

-- name: SetClusterBuildTarget :exec
UPDATE clusters SET role = $2, build_cluster_id = $3, updated_at = now() WHERE id = $1;

-- name: GetGitConnectionForUpdate :one
SELECT * FROM git_connections WHERE id = $1 FOR UPDATE;

-- name: UpdateGitConnection :exec
UPDATE git_connections SET name = $2, provider = $3, base_url = $4, token_cipher = $5, token_dek = $6,
  webhook_cipher = $7, webhook_dek = $8, poll_seconds = $9, skip_tls_verify = $10, allowed_owners = $11, github_app_id = $12
WHERE id = $1;

-- name: EnvironmentRepoSources :many
SELECT l.app_id, l.repo, l.branch, l.dockerfile_path, l.wait_for_ci, l.build_context, l.build_target, l.build_args,
  l.builder, l.static_site, l.static_script, l.static_output, c.provider, c.base_url
FROM repo_links l JOIN apps a ON a.id = l.app_id JOIN git_connections c ON c.id = l.git_connection_id
WHERE a.environment_id = $1;

-- name: UpdateRepoLink :exec
-- With build_again, the poller forgets the commit it saw last, so it builds the branch's
-- latest one with these settings.
UPDATE repo_links SET dockerfile_path = $3, build_context = $4, build_target = $5, build_args = $6,
  builder = $7, static_site = $8, static_script = $9, static_output = $10,
  last_seen_commit = CASE WHEN @build_again::boolean THEN NULL ELSE last_seen_commit END,
  last_polled_at = CASE WHEN @build_again::boolean THEN NULL ELSE last_polled_at END,
  branch = $2
WHERE app_id = $1;

-- name: RepoAppReleased :one
-- A repo app is released once someone deployed it: its first build was queued, or it runs.
-- Until then the poller leaves it alone, so creating the app doesn't ship it.
SELECT (a.deployed_revision IS NOT NULL OR EXISTS (SELECT 1 FROM builds b WHERE b.app_id = a.id))::boolean AS released
FROM apps a WHERE a.id = $1;

-- name: NeedsFirstBuild :one
-- A repo app that never ran starts a build when someone deploys it: none was started yet,
-- the latest one failed, so it will never deploy the app by itself, or how it's built was
-- changed since.
SELECT (a.deployed_revision IS NULL AND (EXISTS (SELECT 1 FROM repo_links l WHERE l.app_id = a.id AND l.held_at IS NOT NULL) OR coalesce((SELECT b.status FROM builds b WHERE b.app_id = a.id ORDER BY b.created_at DESC LIMIT 1), 'failed') = 'failed'))::boolean AS needs
FROM apps a WHERE a.id = $1;

-- name: BuildOnItsWay :one
-- Whether a build of the app may still deploy it: it hasn't finished, or its image waits for
-- the security gate.
SELECT EXISTS (SELECT 1 FROM builds b LEFT JOIN build_gates g ON g.build_id = b.id
  WHERE b.app_id = $1 AND (b.status IN ('waiting', 'queued', 'dispatched', 'running') OR (b.status = 'succeeded' AND g.status = 'waiting')))::boolean AS on_its_way;

-- name: HoldRepoLink :exec
UPDATE repo_links SET held_at = now() WHERE app_id = $1;

-- name: UnholdRepoLink :exec
UPDATE repo_links SET held_at = NULL WHERE app_id = $1 AND held_at IS NOT NULL;

-- name: EnvironmentLatestBuilds :many
-- Each app's latest build, with how the deploy of what it built went: a build can succeed
-- and its deploy still fail, such as when the security gate refuses the image.
SELECT b.app_id, b.kind, b.commit_sha, b.status, b.message, b.created_at,
  COALESCE(r.status, '')::text AS run_status, COALESCE(r.error, '')::text AS run_error,
  EXISTS (SELECT 1 FROM repo_links l WHERE l.app_id = b.app_id AND l.held_at IS NOT NULL)::boolean AS held
FROM (
  SELECT DISTINCT ON (lb.app_id) lb.id, lb.app_id, lb.kind, lb.commit_sha, lb.status, lb.message, lb.created_at
  FROM builds lb JOIN apps a ON a.id = lb.app_id
  WHERE a.environment_id = $1
  ORDER BY lb.app_id, lb.created_at DESC
) b
LEFT JOIN LATERAL (SELECT dr.status, dr.error FROM deploy_runs dr WHERE dr.build_id = b.id ORDER BY dr.started_at DESC LIMIT 1) r ON true
ORDER BY b.app_id;

-- name: SetWaitForCI :exec
UPDATE repo_links SET wait_for_ci = $2 WHERE app_id = $1;

-- name: WaitingBuildsDue :many
-- Builds waiting for CI whose commit statuses haven't been read lately.
SELECT b.id, b.app_id, b.commit_sha, b.created_at, l.repo, l.git_connection_id,
  c.name AS connection_name, c.provider, c.base_url, c.token_cipher, c.token_dek, c.github_app_id, c.skip_tls_verify
FROM builds b JOIN repo_links l ON l.app_id = b.app_id JOIN git_connections c ON c.id = l.git_connection_id
WHERE b.status = 'waiting'
  AND (b.ci_checked_at IS NULL OR b.ci_checked_at < now() - make_interval(secs => @interval_seconds::int))
ORDER BY b.ci_checked_at NULLS FIRST, b.created_at;

-- name: RecordCIChecks :exec
UPDATE builds SET ci_checks = @ci_checks::jsonb, message = @message, ci_checked_at = now()
WHERE id = @id AND status = 'waiting';

-- name: ReleaseWaitingBuild :one
-- Guarded by status, so a build already released or skipped elsewhere is left alone.
UPDATE builds SET status = 'queued', ci_checks = @ci_checks::jsonb, message = '', ci_checked_at = now()
WHERE id = @id AND status = 'waiting'
RETURNING id;

-- name: SkipWaitingBuild :one
UPDATE builds SET status = 'skipped', ci_checks = @ci_checks::jsonb, message = @message, ci_checked_at = now(), finished_at = now()
WHERE id = @id AND status = 'waiting'
RETURNING id;

-- name: SkipAppWaitingBuilds :many
UPDATE builds SET status = 'skipped', message = @message, finished_at = now()
WHERE app_id = @app_id AND status = 'waiting'
RETURNING id, commit_sha;

-- name: ReleaseAppWaitingBuilds :many
UPDATE builds SET status = 'queued', message = ''
WHERE app_id = @app_id AND status = 'waiting'
RETURNING id, commit_sha;

-- name: CheckWaitingNow :exec
UPDATE builds SET ci_checked_at = NULL
WHERE status = 'waiting' AND app_id IN (SELECT l.app_id FROM repo_links l WHERE l.git_connection_id = $1);

-- name: GetAppBuild :one
SELECT * FROM builds WHERE id = $1 AND app_id = $2;

-- name: StopAppBuild :one
-- Guarded by status, so a build that already finished is left alone.
UPDATE builds SET status = 'failed', message = @message, finished_at = now()
WHERE id = @id AND app_id = @app_id AND status IN ('waiting', 'queued', 'dispatched', 'running')
RETURNING id;
