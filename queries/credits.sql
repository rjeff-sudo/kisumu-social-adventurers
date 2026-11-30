-- name: CreateCredit :one
INSERT INTO credits (user_id, source_booking_id, amount_kes, remaining_kes, status, expires_at)
VALUES ($1, $2, $3, $4, 'active', $5)
RETURNING *;

-- name: GetCreditByID :one
SELECT * FROM credits WHERE id = $1;

-- name: GetActiveCreditsForUser :many
SELECT * FROM credits
WHERE user_id = $1 AND status = 'active' AND remaining_kes > 0 AND expires_at > now()
ORDER BY expires_at ASC
FOR UPDATE;

-- name: ListUserCredits :many
SELECT c.*, b.reference as source_booking_reference
FROM credits c
LEFT JOIN bookings b ON c.source_booking_id = b.id
WHERE c.user_id = $1
ORDER BY c.created_at DESC;

-- name: DeductCreditRemaining :one
UPDATE credits
SET remaining_kes = remaining_kes - $2,
    status = CASE WHEN remaining_kes - $2 = 0 THEN 'used' ELSE 'active' END,
    updated_at = now()
WHERE id = $1 AND remaining_kes >= $2
RETURNING *;

-- name: RestoreCreditRemaining :one
UPDATE credits
SET remaining_kes = remaining_kes + $2,
    status = 'active',
    updated_at = now()
WHERE id = $1
RETURNING *;

-- name: CreateCreditUse :one
INSERT INTO credit_uses (credit_id, booking_id, amount_kes)
VALUES ($1, $2, $3)
RETURNING *;

-- name: GetCreditUsesForBooking :many
SELECT cu.*, c.user_id
FROM credit_uses cu
JOIN credits c ON cu.credit_id = c.id
WHERE cu.booking_id = $1;

-- name: ReleaseCreditUsesForBooking :many
WITH released AS (
  SELECT cu.credit_id, cu.amount_kes
  FROM credit_uses cu
  WHERE cu.booking_id = $1
), upd AS (
  UPDATE credits c
  SET remaining_kes = c.remaining_kes + r.amount_kes,
      status = 'active',
      updated_at = now()
  FROM released r
  WHERE c.id = r.credit_id
  RETURNING c.*
)
SELECT * FROM upd;

-- name: ExpireOverdueCredits :many
UPDATE credits
SET status = 'expired',
    updated_at = now()
WHERE status = 'active' AND expires_at < now()
RETURNING *;

-- name: GetCreditsExpiringSoon :many
SELECT c.*, u.email as user_email, u.phone as user_phone, u.full_name as user_name
FROM credits c
JOIN users u ON c.user_id = u.id
WHERE c.status = 'active'
  AND c.remaining_kes > 0
  AND c.expires_at BETWEEN now() AND now() + interval '14 days';

-- name: GetCreditsBySourceBookingID :many
SELECT * FROM credits
WHERE source_booking_id = $1;
