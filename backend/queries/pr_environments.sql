-- name: GetPRRule :one
SELECT * FROM pr_environment_rules WHERE environment_id = $1;

-- name: UpsertPRRule :one
INSERT INTO pr_environment_rules (environment_id, enabled, target_branch, max_environments, comment_on_pr, ignored_authors, updated_by, next_check_at)
VALUES ($1, $2, $3, $4, $5, @ignored_authors::text[], $6, now())
ON CONFLICT (environment_id) DO UPDATE
  SET enabled = EXCLUDED.enabled, target_branch = EXCLUDED.target_branch, max_environments = EXCLUDED.max_environments,
      comment_on_pr = EXCLUDED.comment_on_pr, ignored_authors = EXCLUDED.ignored_authors,
      updated_by = EXCLUDED.updated_by, updated_at = now(), next_check_at = now()
RETURNING *;

-- name: ClaimDuePRRules :many
-- Each replica takes the rules due now and moves them ahead, so no two check one at once.
UPDATE pr_environment_rules r
SET next_check_at = now() + make_interval(secs => @interval_seconds::int), last_checked_at = now()
WHERE r.environment_id IN (
  SELECT d.environment_id FROM pr_environment_rules d
  WHERE d.next_check_at <= now() ORDER BY d.next_check_at LIMIT 20 FOR UPDATE SKIP LOCKED)
RETURNING r.*;

-- name: SetPRRuleError :exec
UPDATE pr_environment_rules SET last_error = $2 WHERE environment_id = $1;

-- name: MarkPRRuleDue :exec
UPDATE pr_environment_rules SET next_check_at = now() WHERE environment_id = $1;

-- name: MarkPRRulesDueForConnection :exec
-- A webhook from a Git server makes every rule watching one of its repos check now.
UPDATE pr_environment_rules r SET next_check_at = now()
WHERE EXISTS (SELECT 1 FROM apps a JOIN repo_links l ON l.app_id = a.id
              WHERE a.environment_id = r.environment_id AND l.git_connection_id = @connection_id)
   OR EXISTS (SELECT 1 FROM pr_environments p
              WHERE p.base_environment_id = r.environment_id AND p.git_connection_id = @connection_id);

-- name: PRTriggerApps :many
-- The base's apps that build from the rule's branch. A PR environment builds them from the
-- PR's branch.
SELECT a.id, a.name, a.deployed_revision, l.git_connection_id, l.repo, l.branch, c.name AS connection_name
FROM apps a
JOIN repo_links l ON l.app_id = a.id
JOIN git_connections c ON c.id = l.git_connection_id
WHERE a.environment_id = $1 AND l.branch = $2
ORDER BY a.name;

-- name: OtherPRRulesOnBranch :many
-- Enabled rules of the project's other environments that watch a repo on the same branch.
SELECT DISTINCT e.name, l.git_connection_id, l.repo
FROM pr_environment_rules r
JOIN environments e ON e.id = r.environment_id
JOIN apps a ON a.environment_id = r.environment_id
JOIN repo_links l ON l.app_id = a.id AND l.branch = r.target_branch
WHERE e.project_id = @project_id AND r.enabled AND r.target_branch = @branch AND r.environment_id <> @environment_id;

-- name: ListPREnvironments :many
SELECT * FROM pr_environments WHERE base_environment_id = $1 ORDER BY number;

-- name: ProjectPREnvironments :many
-- The PR environments of a project, for the environment list.
SELECT p.*, b.name AS base_name
FROM pr_environments p JOIN environments b ON b.id = p.base_environment_id
WHERE b.project_id = $1 AND p.environment_id IS NOT NULL;

-- name: GetPREnvironmentOf :one
SELECT * FROM pr_environments WHERE environment_id = $1;

-- name: GetPREnvironment :one
SELECT * FROM pr_environments WHERE id = $1;

-- name: CountBasePREnvironments :one
SELECT count(*) FROM pr_environments WHERE base_environment_id = $1 AND environment_id IS NOT NULL;

-- name: TrackPullRequest :one
-- Records a PR the rule acts on, or refreshes what the Git server says about it.
INSERT INTO pr_environments (base_environment_id, git_connection_id, repo, number, title, url, author, head_branch, target_branch, head_sha, status)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, 'closed')
ON CONFLICT (base_environment_id, git_connection_id, repo, number) DO UPDATE
  SET title = EXCLUDED.title, url = EXCLUDED.url, author = EXCLUDED.author, head_branch = EXCLUDED.head_branch,
      target_branch = EXCLUDED.target_branch, head_sha = EXCLUDED.head_sha, updated_at = now()
RETURNING *;

-- name: SetPREnvironmentState :exec
UPDATE pr_environments
SET status = $2, environment_id = $3, reason = $4, notes = @notes::text[], updated_at = now()
WHERE id = $1;

-- name: DismissPREnvironment :exec
-- Someone deleted the environment. It stays gone until the PR gets a new commit.
UPDATE pr_environments
SET status = 'dismissed', dismissed_sha = head_sha, environment_id = NULL, reason = 'Deleted by ' || @who::text, updated_at = now()
WHERE id = $1;

-- name: SetPRComment :exec
UPDATE pr_environments SET comment_id = $2, comment_version = $3, comment_hash = $4, comment_error = $5 WHERE id = $1;

-- name: EnvironmentSecretIDs :many
-- Every secret of an environment's apps, deleted ones included, so removing the
-- environment can clear them from the secret store.
SELECT s.id FROM secrets s JOIN apps a ON a.id = s.app_id WHERE a.environment_id = $1;

-- name: EnvironmentDeletedSnapshots :many
SELECT snapshot FROM deleted_apps WHERE environment_id = $1;

-- name: SetRepoLinkFollow :exec
UPDATE repo_links SET follow = $2 WHERE app_id = $1;

-- name: PRAppStates :many
-- What a PR comment says about each app: its latest build and its latest deploy.
SELECT a.id, a.name, a.deployed_revision, r.spec,
       l.follow AS follows, l.branch,
       COALESCE(b.commit_sha, '')::text AS build_commit, COALESCE(b.status, '')::text AS build_status,
       COALESCE(d.status, '')::text AS deploy_status,
       s.ready, s.desired
FROM apps a
JOIN app_revisions r ON r.app_id = a.id AND r.number = a.latest_revision
LEFT JOIN repo_links l ON l.app_id = a.id
LEFT JOIN LATERAL (SELECT commit_sha, status FROM builds WHERE app_id = a.id ORDER BY created_at DESC LIMIT 1) b ON true
LEFT JOIN LATERAL (SELECT status FROM deployments WHERE app_id = a.id ORDER BY created_at DESC LIMIT 1) d ON true
LEFT JOIN workload_status s ON s.app_id = a.id
WHERE a.environment_id = $1
ORDER BY a.name;

-- name: PendingEndpointHosts :many
SELECT e.host, e.path FROM endpoints e JOIN apps a ON a.id = e.app_id
WHERE a.environment_id = $1 AND e.status <> 'approved' ORDER BY e.host;

-- name: ClusterHasPRRules :one
-- Whether an environment on the cluster makes PR environments.
SELECT EXISTS (SELECT 1 FROM pr_environment_rules r JOIN environments e ON e.id = r.environment_id
               WHERE e.cluster_id = $1 AND r.enabled)::boolean;
