-- name: CountLocalUsers :one
SELECT count(*) FROM users WHERE is_local;

-- name: CreateLocalUser :one
INSERT INTO users (email, display_name, is_local, password_hash, must_change_password)
VALUES ($1, $2, true, $3, true)
RETURNING *;

-- name: GetUser :one
SELECT * FROM users WHERE id = $1;

-- name: GetLocalUserByEmail :one
SELECT * FROM users WHERE is_local AND lower(email) = lower($1);

-- name: GetOIDCUser :one
SELECT * FROM users WHERE oidc_issuer = $1 AND oidc_subject = $2 AND NOT is_local;

-- name: CreateOIDCUser :one
INSERT INTO users (email, display_name, oidc_issuer, oidc_subject)
VALUES ($1, $2, $3, $4)
RETURNING *;

-- name: UpdateOIDCUserProfile :exec
UPDATE users SET email = $2, display_name = $3, last_login_at = now(), updated_at = now() WHERE id = $1;

-- name: RecordFailedLogin :exec
UPDATE users SET failed_logins = failed_logins + 1, locked_until = $2, updated_at = now() WHERE id = $1;

-- name: ResetFailedLogins :exec
UPDATE users SET failed_logins = $2, locked_until = NULL, updated_at = now() WHERE id = $1;

-- name: RecordLogin :exec
UPDATE users SET failed_logins = 0, locked_until = NULL, last_login_at = now(), updated_at = now() WHERE id = $1;

-- name: SetPassword :exec
UPDATE users SET password_hash = $2, must_change_password = false, updated_at = now() WHERE id = $1;

-- name: SetTOTPSecret :exec
UPDATE users SET totp_secret = $2, totp_confirmed_at = NULL, updated_at = now() WHERE id = $1;

-- name: ConfirmTOTP :exec
UPDATE users SET totp_confirmed_at = now(), totp_last_step = $2, updated_at = now() WHERE id = $1;

-- name: AdvanceTOTPStep :execrows
UPDATE users SET totp_last_step = $2, updated_at = now() WHERE id = $1 AND totp_last_step < $2;

-- name: ListUsers :many
SELECT u.id, u.email, u.display_name, u.is_local, u.disabled_at, u.last_login_at, u.created_at,
       COALESCE(array_agg(g.name ORDER BY g.name) FILTER (WHERE g.id IS NOT NULL), '{}')::text[] AS group_names
FROM users u
LEFT JOIN group_members m ON m.user_id = u.id
LEFT JOIN groups g ON g.id = m.group_id
GROUP BY u.id
ORDER BY lower(u.email);

-- name: SetUserDisabled :exec
UPDATE users SET disabled_at = $2, updated_at = now() WHERE id = $1;

-- name: CreateRecoveryCode :exec
INSERT INTO recovery_codes (user_id, code_hash) VALUES ($1, $2);

-- name: DeleteRecoveryCodes :exec
DELETE FROM recovery_codes WHERE user_id = $1;

-- name: UseRecoveryCode :execrows
UPDATE recovery_codes SET used_at = now() WHERE user_id = $1 AND code_hash = $2 AND used_at IS NULL;
