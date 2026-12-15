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

-- name: GetAdminMemberSummary :one
SELECT
  COUNT(*) FILTER (WHERE role = 'member' AND anonymised_at IS NULL)::int AS total_members,
  COUNT(*) FILTER (WHERE role = 'member' AND anonymised_at IS NULL AND email_verified_at IS NOT NULL)::int AS verified_members,
  COUNT(*) FILTER (WHERE role = 'member' AND anonymised_at IS NULL AND email_verified_at IS NULL)::int AS unverified_members,
  COUNT(*) FILTER (WHERE role = 'member' AND anonymised_at IS NULL AND created_at >= now() - interval '24 hours')::int AS joined_24h,
  COUNT(*) FILTER (WHERE role = 'member' AND anonymised_at IS NULL AND created_at >= now() - interval '7 days')::int AS joined_7d,
  COUNT(*) FILTER (WHERE role = 'member' AND anonymised_at IS NULL AND created_at >= now() - interval '30 days')::int AS joined_30d,
  COUNT(*) FILTER (WHERE role = 'staff' AND anonymised_at IS NULL)::int AS staff_count,
  COUNT(*) FILTER (WHERE role = 'admin' AND anonymised_at IS NULL)::int AS admin_count,
  COUNT(*) FILTER (WHERE is_active = false)::int AS inactive_count
FROM users;

-- name: CountAdminMembers :one
SELECT COUNT(*)::int
FROM users u
WHERE (
  @show_filter::text = 'all'
  OR (@show_filter::text = 'new7' AND u.anonymised_at IS NULL AND u.created_at >= now() - interval '7 days')
  OR (@show_filter::text = 'unverified' AND u.anonymised_at IS NULL AND u.email_verified_at IS NULL)
  OR (@show_filter::text = 'staff' AND u.anonymised_at IS NULL AND u.role = 'staff')
  OR (@show_filter::text = 'admin' AND u.anonymised_at IS NULL AND u.role = 'admin')
  OR (@show_filter::text = 'inactive' AND u.is_active = false)
)
AND (
  @escaped_query::text = ''
  OR (
    u.anonymised_at IS NULL
    AND (
      u.full_name ILIKE '%' || @escaped_query::text || '%' ESCAPE '\'
      OR u.email ILIKE '%' || @escaped_query::text || '%' ESCAPE '\'
      OR COALESCE(u.phone, '') LIKE '%' || @escaped_query::text || '%' ESCAPE '\'
    )
  )
);

-- name: ListAdminMembers :many
SELECT
  u.id, u.full_name, u.email, u.phone, u.role, u.email_verified_at,
  u.is_active, u.anonymised_at, u.last_login_at, u.created_at,
  (SELECT COUNT(*)::int FROM bookings b WHERE b.user_id = u.id AND b.status = 'confirmed') AS confirmed_bookings
FROM users u
WHERE (
  @show_filter::text = 'all'
  OR (@show_filter::text = 'new7' AND u.anonymised_at IS NULL AND u.created_at >= now() - interval '7 days')
  OR (@show_filter::text = 'unverified' AND u.anonymised_at IS NULL AND u.email_verified_at IS NULL)
  OR (@show_filter::text = 'staff' AND u.anonymised_at IS NULL AND u.role = 'staff')
  OR (@show_filter::text = 'admin' AND u.anonymised_at IS NULL AND u.role = 'admin')
  OR (@show_filter::text = 'inactive' AND u.is_active = false)
)
AND (
  @escaped_query::text = ''
  OR (
    u.anonymised_at IS NULL
    AND (
      u.full_name ILIKE '%' || @escaped_query::text || '%' ESCAPE '\'
      OR u.email ILIKE '%' || @escaped_query::text || '%' ESCAPE '\'
      OR COALESCE(u.phone, '') LIKE '%' || @escaped_query::text || '%' ESCAPE '\'
    )
  )
)
ORDER BY u.created_at DESC
LIMIT 50 OFFSET @page_offset;

-- name: CountActiveAdmins :one
SELECT COUNT(*)::int
FROM users
WHERE role = 'admin' AND is_active = true AND anonymised_at IS NULL;

-- name: ListActiveAdmins :many
SELECT id, full_name, email
FROM users
WHERE role = 'admin' AND is_active = true AND anonymised_at IS NULL
ORDER BY created_at ASC;
