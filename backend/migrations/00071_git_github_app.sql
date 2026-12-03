-- +goose Up

-- A GitHub connection can sign in as a GitHub App rather than with an access token. Its
-- token columns then hold the App's private key, and github_app_id names the App. The
-- connection covers every installation of the App, and mints short-lived installation
-- tokens as it needs them.
ALTER TABLE git_connections
  ADD COLUMN github_app_id bigint,
  ADD CONSTRAINT git_connections_github_app CHECK (github_app_id IS NULL OR (provider = 'github' AND github_app_id > 0 AND token_cipher IS NOT NULL));

-- +goose Down
-- Connections that signed in as an App would be left holding a private key as their
-- token: remove them first.
ALTER TABLE git_connections
  DROP CONSTRAINT git_connections_github_app,
  DROP COLUMN github_app_id;
