-- +goose Up

-- The groups the IdP sent at the user's last sign-in, for their profile page.
ALTER TABLE users ADD COLUMN idp_groups text[] NOT NULL DEFAULT '{}';

-- +goose Down
ALTER TABLE users DROP COLUMN idp_groups;
