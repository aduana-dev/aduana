-- name: CreateOAuthGrant :one
INSERT INTO oauth_grants (user_id, client_id_hash, client_name, redirect_uri, scope, expires_at)
VALUES ($1, $2, $3, $4, $5, $6) RETURNING *;

-- name: GetOAuthGrant :one
SELECT * FROM oauth_grants WHERE id = $1;

-- name: ListUserOAuthGrants :many
-- The person's connections that still work.
SELECT * FROM oauth_grants
WHERE user_id = $1 AND revoked_at IS NULL AND expires_at > now()
ORDER BY created_at DESC;

-- name: RevokeOAuthGrant :execrows
UPDATE oauth_grants SET revoked_at = now(), revoked_by = sqlc.narg(revoked_by)
WHERE id = $1 AND revoked_at IS NULL;

-- name: RevokeUserOAuthGrants :exec
UPDATE oauth_grants SET revoked_at = now(), revoked_by = sqlc.narg(revoked_by)
WHERE user_id = $1 AND revoked_at IS NULL;

-- name: TouchOAuthGrant :exec
-- At most once a minute, so a busy client doesn't write on every call.
UPDATE oauth_grants SET last_used_at = now()
WHERE id = $1 AND (last_used_at IS NULL OR last_used_at < now() - interval '1 minute');

-- name: CreateOAuthCode :exec
INSERT INTO oauth_codes (code_hash, grant_id, code_challenge, redirect_uri, expires_at)
VALUES ($1, $2, $3, $4, $5);

-- name: UseOAuthCode :one
-- Takes the code, whether or not it was used before: a code presented twice revokes its grant.
UPDATE oauth_codes c SET used_at = now()
FROM oauth_codes old
WHERE c.code_hash = $1 AND old.code_hash = c.code_hash
RETURNING c.grant_id, c.code_challenge, c.redirect_uri, c.expires_at, old.used_at AS used_before;

-- name: CreateOAuthToken :exec
INSERT INTO oauth_tokens (token_hash, grant_id, kind, expires_at) VALUES ($1, $2, $3, $4);

-- name: GetOAuthAccess :one
-- An access token with its grant and person, for every call to /mcp.
SELECT t.expires_at AS token_expires_at, g.id AS grant_id, g.client_name, g.scope,
       g.expires_at AS grant_expires_at, g.revoked_at, sqlc.embed(u)
FROM oauth_tokens t
JOIN oauth_grants g ON g.id = t.grant_id
JOIN users u ON u.id = g.user_id
WHERE t.token_hash = $1 AND t.kind = 'access';

-- name: RotateOAuthRefresh :one
-- Marks a refresh token used and returns it with its grant. rotated_before is set when it
-- had been used already.
UPDATE oauth_tokens t SET rotated_at = coalesce(t.rotated_at, now())
FROM oauth_tokens old
WHERE t.token_hash = $1 AND t.kind = 'refresh' AND old.token_hash = t.token_hash
RETURNING t.grant_id, t.expires_at, old.rotated_at AS rotated_before;

-- name: DeleteOAuthToken :one
DELETE FROM oauth_tokens WHERE token_hash = $1 RETURNING grant_id, kind;

-- name: CleanOAuth :exec
-- Codes and tokens past their time, connections that ended a month ago, and consents
-- whose client never came back for its code.
WITH codes AS (
    DELETE FROM oauth_codes WHERE expires_at < now() - interval '1 hour'
), tokens AS (
    DELETE FROM oauth_tokens WHERE expires_at < now()
)
DELETE FROM oauth_grants
WHERE expires_at < now() - interval '30 days'
   OR revoked_at < now() - interval '30 days'
   OR (last_used_at IS NULL AND created_at < now() - interval '1 day');
