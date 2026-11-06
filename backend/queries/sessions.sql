-- name: CreateSession :one
INSERT INTO sessions (user_id, token_hash, stage, expires_at) VALUES ($1, $2, $3, $4) RETURNING *;

-- name: GetSessionByHash :one
SELECT * FROM sessions WHERE token_hash = $1 AND expires_at > now();

-- name: UpgradeSession :exec
UPDATE sessions SET token_hash = $2, stage = $3, expires_at = $4 WHERE id = $1;

-- name: SetSessionStage :exec
UPDATE sessions SET stage = $2 WHERE id = $1;

-- name: DeleteSession :exec
DELETE FROM sessions WHERE id = $1;

-- name: DeleteUserSessions :exec
DELETE FROM sessions WHERE user_id = $1;

-- name: DeleteOtherUserSessions :exec
DELETE FROM sessions WHERE user_id = $1 AND id <> $2;

-- name: DeleteExpiredSessions :exec
DELETE FROM sessions WHERE expires_at <= now();
