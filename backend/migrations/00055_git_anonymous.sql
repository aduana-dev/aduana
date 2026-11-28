-- +goose Up

-- A connection without a token reads public repos anonymously. Its token columns are
-- both NULL.
ALTER TABLE git_connections
  ALTER COLUMN token_cipher DROP NOT NULL,
  ALTER COLUMN token_dek DROP NOT NULL,
  ADD CONSTRAINT git_connections_token_pair CHECK ((token_cipher IS NULL) = (token_dek IS NULL));

-- +goose Down
-- Fails while any connection has no token: remove those first.
ALTER TABLE git_connections
  DROP CONSTRAINT git_connections_token_pair,
  ALTER COLUMN token_cipher SET NOT NULL,
  ALTER COLUMN token_dek SET NOT NULL;
