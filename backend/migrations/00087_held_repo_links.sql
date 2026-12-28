-- +goose Up

-- When someone changed how a repo app is built after its first build ended without the app
-- ever running. The branch isn't followed again until a person deploys or builds the app.
-- Null when nothing waits, which is also what apps deleted before this column restore to.
ALTER TABLE repo_links ADD COLUMN held_at timestamptz;

-- +goose Down
ALTER TABLE repo_links DROP COLUMN held_at;
