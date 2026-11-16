-- +goose Up

-- The commit message a build was made from, read from the Git server when the commit was
-- seen, so deploys can say which commit is running. Builds from before this are blank.
ALTER TABLE builds ADD COLUMN commit_message text NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE builds DROP COLUMN commit_message;
