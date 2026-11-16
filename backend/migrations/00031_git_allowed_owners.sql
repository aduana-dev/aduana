-- +goose Up

-- The projects (Bitbucket) or organizations and users (GitHub) that apps may build from
-- through this connection. Empty allows every one the token can see.
ALTER TABLE git_connections ADD COLUMN allowed_owners text[] NOT NULL DEFAULT '{}';

-- +goose Down
ALTER TABLE git_connections DROP COLUMN allowed_owners;
