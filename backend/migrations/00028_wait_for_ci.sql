-- +goose Up

-- Wait for CI: a repo app can hold each new commit until the Git server's commit statuses
-- pass. The commit's build waits as 'waiting', becomes 'queued' once its checks pass, and
-- is 'skipped' when one fails, a newer commit replaces it, or CI never reports.
ALTER TABLE repo_links ADD COLUMN wait_for_ci boolean NOT NULL DEFAULT false;

ALTER TABLE builds
  DROP CONSTRAINT builds_status_check,
  ADD CONSTRAINT builds_status_check CHECK (status IN ('waiting', 'queued', 'dispatched', 'running', 'succeeded', 'failed', 'skipped')),
  ADD COLUMN ci_checks jsonb NOT NULL DEFAULT '[]', -- [{name, state, url}], as last read from the Git server
  ADD COLUMN ci_checked_at timestamptz;

DROP INDEX builds_open;
CREATE INDEX builds_open ON builds (status) WHERE status IN ('waiting', 'queued', 'dispatched', 'running');

-- +goose Down
UPDATE builds SET status = 'failed', finished_at = coalesce(finished_at, now()) WHERE status IN ('waiting', 'skipped');

DROP INDEX builds_open;
CREATE INDEX builds_open ON builds (status) WHERE status IN ('queued', 'dispatched', 'running');

ALTER TABLE builds
  DROP COLUMN ci_checked_at,
  DROP COLUMN ci_checks,
  DROP CONSTRAINT builds_status_check,
  ADD CONSTRAINT builds_status_check CHECK (status IN ('queued', 'dispatched', 'running', 'succeeded', 'failed'));

ALTER TABLE repo_links DROP COLUMN wait_for_ci;
