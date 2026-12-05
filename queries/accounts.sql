-- name: GetUserByEmail :one
SELECT * FROM users WHERE email = $1;

-- name: GetUserByID :one
SELECT * FROM users WHERE id = $1;

-- name: ListStaffUsers :many
SELECT id, full_name, email, phone, is_active, email_verified_at, created_at
FROM users
WHERE role = 'staff'
ORDER BY full_name ASC, email ASC;

-- name: CreateUser :one
INSERT INTO users (full_name, email, phone, password_hash, role, terms_accepted_at, newsletter_opt_in)
VALUES ($1, $2, $3, $4, $5, $6, $7)
RETURNING *;

-- name: UpdateLastLogin :exec
UPDATE users SET last_login_at = now() WHERE id = $1;

-- name: UpdateUserRole :one
UPDATE users SET role = $2 WHERE id = $1 RETURNING *;

-- name: UpdateUserStatus :one
UPDATE users SET is_active = $2 WHERE id = $1 RETURNING *;

-- name: UpdateUserProfile :one
UPDATE users SET full_name = $2, phone = $3 WHERE id = $1 RETURNING *;

-- name: UpdateUserPassword :one
UPDATE users SET password_hash = $2 WHERE id = $1 RETURNING *;

-- name: CreateSession :one
INSERT INTO sessions (user_id, token_hash, user_agent, ip, expires_at)
VALUES ($1, $2, $3, $4, $5)
RETURNING *;

-- name: GetSessionByTokenHash :one
SELECT s.id, s.user_id, s.token_hash, s.user_agent, s.ip, s.created_at, s.last_seen_at, s.expires_at, s.revoked_at,
       u.full_name, u.email, u.phone, u.role, u.is_active, u.email_verified_at
FROM sessions s
JOIN users u ON s.user_id = u.id
WHERE s.token_hash = $1 AND s.revoked_at IS NULL AND s.expires_at > now();

-- name: RevokeSession :exec
UPDATE sessions SET revoked_at = now() WHERE token_hash = $1;

-- name: RevokeAllUserSessions :exec
UPDATE sessions SET revoked_at = now() WHERE user_id = $1 AND revoked_at IS NULL;

-- name: UpdateSessionLastSeen :exec
UPDATE sessions SET last_seen_at = now() WHERE id = $1;

-- name: CreateAuthToken :one
INSERT INTO auth_tokens (user_id, purpose, token_hash, expires_at)
VALUES ($1, $2, $3, $4)
RETURNING *;

-- name: GetAuthTokenByHash :one
SELECT * FROM auth_tokens
WHERE token_hash = $1 AND purpose = $2 AND used_at IS NULL AND expires_at > now();

-- name: MarkAuthTokenUsed :exec
UPDATE auth_tokens SET used_at = now() WHERE id = $1;

-- name: ConsumeAuthToken :one
UPDATE auth_tokens SET used_at = now()
WHERE id = $1 AND used_at IS NULL AND expires_at > now()
RETURNING *;

-- name: InvalidateUserAuthTokens :exec
UPDATE auth_tokens SET used_at = now()
WHERE user_id = $1 AND purpose = $2 AND used_at IS NULL;

-- name: VerifyUserEmail :one
UPDATE users SET email_verified_at = now() WHERE id = $1 RETURNING *;

-- name: RecordRateLimit :exec
INSERT INTO rate_limit_events (bucket, key) VALUES ($1, $2);

-- name: CountRateLimit :one
SELECT COUNT(*) FROM rate_limit_events
WHERE bucket = $1 AND key = $2 AND created_at > $3;

-- name: CleanupRateLimits :exec
DELETE FROM rate_limit_events WHERE created_at < now() - interval '24 hours';

-- name: CleanupSessions :exec
DELETE FROM sessions WHERE expires_at < now() OR revoked_at < now() - interval '30 days';


-- name: UpdateUserTermsAcceptance :one
UPDATE users
SET terms_version = $2, terms_accepted_at = now(), updated_at = now()
WHERE id = $1
RETURNING *;
