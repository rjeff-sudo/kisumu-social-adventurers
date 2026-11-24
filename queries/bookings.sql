-- name: CreateBooking :one
INSERT INTO bookings (
  reference, user_id, event_id, seats, unit_price_kes,
  discount_kes, total_kes, promo_code_id, adult_confirmed,
  status, expires_at
) VALUES (
  $1, $2, $3, $4, $5, $6, $7, $8, $9, 'pending_payment', $10
) RETURNING *;

-- name: GetBookingByRef :one
SELECT b.*, e.title as event_title, e.slug as event_slug, e.starts_at as event_starts_at,
       e.location_name as event_location, e.meeting_point as event_meeting_point,
       u.full_name as user_name, u.email as user_email, u.phone as user_phone
FROM bookings b
JOIN events e ON b.event_id = e.id
JOIN users u ON b.user_id = u.id
WHERE b.reference = $1;

-- name: GetBookingByID :one
SELECT * FROM bookings WHERE id = $1;

-- name: GetBookingForUpdate :one
SELECT * FROM bookings WHERE id = $1 FOR UPDATE;

-- name: GetPendingBookingForUserEvent :one
SELECT * FROM bookings
WHERE user_id = $1 AND event_id = $2 AND status = 'pending_payment'
ORDER BY created_at DESC LIMIT 1;

-- name: ListBookingsByUser :many
SELECT b.*, e.title as event_title, e.slug as event_slug, e.starts_at as event_starts_at,
       e.location_name as event_location, e.cover_key as event_cover_key
FROM bookings b
JOIN events e ON b.event_id = e.id
WHERE b.user_id = $1
ORDER BY b.created_at DESC;

-- name: UpdateBookingStatus :one
UPDATE bookings
SET status = $2,
    confirmed_at = CASE WHEN $2 = 'confirmed' THEN now() ELSE confirmed_at END,
    cancelled_at = CASE WHEN $2 = 'cancelled' THEN now() ELSE cancelled_at END,
    cancelled_by = CASE WHEN $2 = 'cancelled' THEN $3 ELSE cancelled_by END,
    cancel_reason = CASE WHEN $2 = 'cancelled' THEN $4 ELSE cancel_reason END,
    refund_tier = $5,
    refund_due_kes = $6
WHERE id = $1
RETURNING *;

-- name: ExpireHeldBookings :many
WITH due AS (
  SELECT id, event_id, seats, promo_code_id
    FROM bookings
   WHERE status = 'pending_payment' AND expires_at < now()
   ORDER BY expires_at
   LIMIT 100
   FOR UPDATE SKIP LOCKED
), upd AS (
  UPDATE bookings b SET status = 'expired'
    FROM due WHERE b.id = due.id
  RETURNING b.id, due.event_id, due.seats, due.promo_code_id
)
SELECT * FROM upd;

-- name: ListBookingsForEventAdmin :many
SELECT b.*, u.full_name as user_name, u.email as user_email, u.phone as user_phone
FROM bookings b
JOIN users u ON b.user_id = u.id
WHERE b.event_id = $1
ORDER BY b.created_at DESC;

-- name: ListAllBookingsAdmin :many
SELECT b.*, e.title as event_title, u.full_name as user_name, u.email as user_email, u.phone as user_phone
FROM bookings b
JOIN events e ON b.event_id = e.id
JOIN users u ON b.user_id = u.id
ORDER BY b.created_at DESC
LIMIT $1 OFFSET $2;
