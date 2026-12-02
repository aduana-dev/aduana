-- +goose Up

-- Connections from MCP clients such as Claude Code. aduana is their OAuth authorization
-- server: a person signs in as usual, allows a client on the consent page, and the client
-- then calls /mcp with tokens issued here. Clients themselves aren't stored: a client's ID
-- is its registration, sealed with the master key.

-- One row per consent: the person, the client they allowed and what it may do.
CREATE TABLE oauth_grants (
    id             uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id        uuid        NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    client_id_hash bytea       NOT NULL, -- Codes and refresh tokens only work for this client
    client_name    text        NOT NULL,
    redirect_uri   text        NOT NULL,
    scope          text        NOT NULL CHECK (scope IN ('read', 'write')),
    created_at     timestamptz NOT NULL DEFAULT now(),
    last_used_at   timestamptz, -- NULL until the client first exchanges its code
    expires_at     timestamptz NOT NULL, -- After this the person signs in and allows the client again
    revoked_at     timestamptz,
    revoked_by     uuid        REFERENCES users (id) ON DELETE SET NULL
);
CREATE INDEX oauth_grants_user ON oauth_grants (user_id, created_at DESC);
GRANT SELECT, INSERT, UPDATE, DELETE ON oauth_grants TO aduana_app;

-- Authorization codes: single use, short lived, bound to the PKCE challenge and the
-- redirect URI they were issued for.
CREATE TABLE oauth_codes (
    code_hash      bytea PRIMARY KEY,
    grant_id       uuid        NOT NULL REFERENCES oauth_grants (id) ON DELETE CASCADE,
    code_challenge text        NOT NULL,
    redirect_uri   text        NOT NULL,
    expires_at     timestamptz NOT NULL,
    used_at        timestamptz
);
GRANT SELECT, INSERT, UPDATE, DELETE ON oauth_codes TO aduana_app;

-- Access and refresh tokens, stored hashed like sessions. A refresh token is rotated on
-- every use; rotated_at marks one that was already used.
CREATE TABLE oauth_tokens (
    token_hash bytea PRIMARY KEY,
    grant_id   uuid        NOT NULL REFERENCES oauth_grants (id) ON DELETE CASCADE,
    kind       text        NOT NULL CHECK (kind IN ('access', 'refresh')),
    created_at timestamptz NOT NULL DEFAULT now(),
    expires_at timestamptz NOT NULL,
    rotated_at timestamptz
);
CREATE INDEX oauth_tokens_grant ON oauth_tokens (grant_id);
GRANT SELECT, INSERT, UPDATE, DELETE ON oauth_tokens TO aduana_app;

-- +goose Down
DROP TABLE oauth_tokens;
DROP TABLE oauth_codes;
DROP TABLE oauth_grants;
