-- name: CreateBooking :one
INSERT INTO bookings (
  reference, user_id, event_id, seats, unit_price_kes,
  discount_kes, total_kes, promo_code_id, adult_confirmed,
  status, expires_at, plan, paid_kes, balance_due_at,
  terms_version, terms_accepted_at
) VALUES (
  $1, $2, $3, $4, $5, $6, $7, $8, $9, 'pending_payment', $10,
  $11, $12, $13, $14, $15
) RETURNING *;

-- name: GetBookingByRef :one
SELECT b.*, e.title as event_title, e.slug as event_slug, e.starts_at as event_starts_at,
       e.ends_at as event_ends_at,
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
       e.ends_at as event_ends_at, e.location_name as event_location, e.cover_key as event_cover_key,
       (SELECT COUNT(*) FROM tickets t WHERE t.booking_id = b.id AND t.voided_at IS NULL)::int AS active_ticket_count,
       (SELECT COUNT(*) FROM tickets t WHERE t.booking_id = b.id AND t.voided_at IS NULL AND t.checked_in_at IS NOT NULL)::int AS used_ticket_count
FROM bookings b
JOIN events e ON b.event_id = e.id
WHERE b.user_id = $1
ORDER BY b.created_at DESC;

-- name: ListConfirmedBookingsForEventReminder :many
SELECT b.id, b.reference, b.seats, b.user_id,
       u.email AS user_email, u.full_name AS user_name,
       e.title AS event_title, e.starts_at AS event_starts_at,
       e.location_name AS event_location, e.meeting_point AS event_meeting_point
FROM bookings b
JOIN users u ON b.user_id = u.id
JOIN events e ON b.event_id = e.id
WHERE b.status = 'confirmed'
  AND b.confirmed_at IS NOT NULL
  AND e.status = 'published'
  AND e.starts_at - interval '24 hours' <= @now_ts::timestamptz
  AND e.starts_at - interval '2 hours' >= @now_ts::timestamptz
  AND b.confirmed_at <= @confirmed_before::timestamptz
  AND NOT EXISTS (
    SELECT 1 FROM notifications n
    WHERE n.dedupe_key = 'email:event_reminder:' || b.reference
  )
ORDER BY e.starts_at ASC, b.created_at ASC;

-- name: UpdateBookingStatus :one
UPDATE bookings
SET status = $2,
    confirmed_at = CASE WHEN $2 = 'confirmed' AND confirmed_at IS NULL THEN now() ELSE confirmed_at END,
    cancelled_at = CASE WHEN $2 IN ('cancelled', 'refunded') AND cancelled_at IS NULL THEN now() ELSE cancelled_at END,
    cancelled_by = CASE WHEN $2 IN ('cancelled', 'refunded') THEN $3 ELSE cancelled_by END,
    cancel_reason = CASE WHEN $2 IN ('cancelled', 'refunded') THEN $4 ELSE cancel_reason END,
    refund_tier = $5,
    refund_due_kes = $6,
    updated_at = now()
WHERE id = $1
RETURNING *;

-- name: UpdateBookingPaidAndStatus :one
UPDATE bookings
SET status = $2,
    paid_kes = $3,
    confirmed_at = CASE WHEN $2 = 'confirmed' AND confirmed_at IS NULL THEN now() ELSE confirmed_at END,
    updated_at = now()
WHERE id = $1
RETURNING *;

-- name: UpdateBookingSlotHolderNames :exec
UPDATE bookings
SET slot_holder_names = $2,
    updated_at = now()
WHERE id = $1;

-- name: ExpireHeldBookings :many
WITH due AS (
  SELECT b.id, b.event_id, b.seats, b.promo_code_id
    FROM bookings b
   WHERE b.status = 'pending_payment'
     AND b.expires_at < now()
     AND NOT EXISTS (
       SELECT 1 FROM payments p
        WHERE p.booking_id = b.id
          AND p.status IN ('initiated', 'pending', 'flagged')
     )
   ORDER BY b.expires_at
   LIMIT 100
   FOR UPDATE SKIP LOCKED
), upd AS (
  UPDATE bookings b SET status = 'expired', updated_at = now()
    FROM due WHERE b.id = due.id
  RETURNING b.id, due.event_id, due.seats, due.promo_code_id
)
SELECT * FROM upd;

-- name: GetReservedBookingsDueForForfeit :many
SELECT b.id, b.user_id, b.event_id, b.seats, b.paid_kes, b.promo_code_id, b.balance_due_at
  FROM bookings b
 WHERE b.status = 'reserved'
   AND b.balance_due_at + ($1::text || ' hours')::interval <= now()
   AND NOT EXISTS (
     SELECT 1 FROM payments p
      WHERE p.booking_id = b.id
        AND p.status IN ('initiated', 'pending', 'flagged')
   )
 ORDER BY b.balance_due_at
 LIMIT 100
 FOR UPDATE SKIP LOCKED;

-- name: ForfeitBooking :one
UPDATE bookings
SET status = 'forfeited',
    updated_at = now()
WHERE id = $1 AND status = 'reserved'
RETURNING *;

-- name: ReinstateForfeitedBooking :one
UPDATE bookings
SET status = 'reserved',
    updated_at = now()
WHERE id = $1 AND status = 'forfeited'
RETURNING *;

-- name: CheckBookingPaidInvariant :many
SELECT b.id, b.reference, b.status, b.paid_kes,
       COALESCE(SUM(p.amount_kes) FILTER (WHERE p.status = 'succeeded' AND (p.flagged_reason IS NULL OR p.flagged_reason != 'duplicate_or_overpayment')), 0)::integer AS expected_paid_kes
  FROM bookings b
  LEFT JOIN payments p ON p.booking_id = b.id
 WHERE b.status IN ('reserved', 'confirmed')
 GROUP BY b.id
HAVING b.paid_kes <> COALESCE(SUM(p.amount_kes) FILTER (WHERE p.status = 'succeeded' AND (p.flagged_reason IS NULL OR p.flagged_reason != 'duplicate_or_overpayment')), 0);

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

-- name: SearchBookingsAdmin :many
SELECT b.*, e.title as event_title, u.full_name as user_name, u.email as user_email, u.phone as user_phone
FROM bookings b
JOIN events e ON b.event_id = e.id
JOIN users u ON b.user_id = u.id
WHERE ($1::text = '' OR b.reference ILIKE '%' || $1 || '%' OR u.email ILIKE '%' || $1 || '%' OR u.full_name ILIKE '%' || $1 || '%')
  AND ($2::text = '' OR b.status = $2)
ORDER BY b.created_at DESC
LIMIT $3 OFFSET $4;

-- name: CountBookingsAdmin :one
SELECT COUNT(*)::bigint AS total_count
FROM bookings b
JOIN users u ON b.user_id = u.id
WHERE ($1::text = '' OR b.reference ILIKE '%' || $1 || '%' OR u.email ILIKE '%' || $1 || '%' OR u.full_name ILIKE '%' || $1 || '%')
  AND ($2::text = '' OR b.status = $2);

-- name: CountAdminAttentionQueue :one
SELECT (
  (SELECT COUNT(*) FROM payments p WHERE p.resolved_at IS NULL AND (p.status = 'flagged' OR p.flagged_reason IS NOT NULL)) +
  (SELECT COUNT(*) FROM bookings b WHERE b.status IN ('needs_refund', 'forfeited') OR b.refund_due_kes > 0) +
  (SELECT COUNT(*) FROM refunds r WHERE r.status = 'due')
)::bigint AS attention_count;

-- name: ListReservedBookingsAdmin :many
SELECT b.*, e.title as event_title, e.starts_at as event_starts_at,
       u.full_name as user_name, u.email as user_email, u.phone as user_phone
FROM bookings b
JOIN events e ON b.event_id = e.id
JOIN users u ON b.user_id = u.id
WHERE b.status = 'reserved'
ORDER BY b.balance_due_at ASC;

-- name: ListAttentionBookingsAdmin :many
SELECT b.*, e.title as event_title, u.full_name as user_name, u.email as user_email, u.phone as user_phone
FROM bookings b
JOIN events e ON b.event_id = e.id
JOIN users u ON b.user_id = u.id
WHERE b.status IN ('needs_refund', 'forfeited') OR b.refund_due_kes > 0
ORDER BY b.updated_at DESC;

-- name: ListPaymentLockedBookingsAdmin :many
SELECT b.id, b.reference, b.status, b.plan, b.paid_kes, b.total_kes, b.balance_due_at,
       e.title as event_title, u.full_name as user_name, u.email as user_email,
       COUNT(p.id)::bigint as failure_count,
       MAX(COALESCE(p.completed_at, p.updated_at))::timestamptz as latest_failure_at
FROM bookings b
JOIN events e ON b.event_id = e.id
JOIN users u ON b.user_id = u.id
JOIN payments p ON p.booking_id = b.id
WHERE b.status IN ('pending_payment', 'reserved')
  AND p.status IN ('failed', 'cancelled')
  AND (p.result_code IS NULL OR p.result_code <> '4999')
  AND COALESCE(p.completed_at, p.updated_at) > GREATEST(now() - interval '60 minutes', COALESCE(b.payment_limit_overridden_at, '-infinity'::timestamptz))
GROUP BY b.id, e.title, u.full_name, u.email
HAVING COUNT(p.id) >= 3
ORDER BY MAX(COALESCE(p.completed_at, p.updated_at)) DESC;

-- name: SetBookingPaymentLimitOverride :one
UPDATE bookings
SET payment_limit_overridden_at = $2,
    payment_limit_overridden_by = $3,
    updated_at = now()
WHERE id = $1
RETURNING *;

-- name: GetLiveBookingsForEventForUpdate :many
SELECT b.*, u.email as user_email, u.phone as user_phone
  FROM bookings b
  JOIN users u ON b.user_id = u.id
 WHERE b.event_id = $1
   AND b.status IN ('confirmed', 'reserved', 'pending_payment')
 ORDER BY b.created_at ASC
   FOR UPDATE OF b;

-- name: CountLiveBookingsForEvent :one
SELECT COUNT(*)::bigint as live_count,
       COALESCE(SUM(paid_kes), 0)::integer as total_paid_kes,
       COALESCE(SUM(seats), 0)::integer as total_seats
  FROM bookings
 WHERE event_id = $1
   AND status IN ('confirmed', 'reserved', 'pending_payment');

-- name: CountConfirmedOrReservedBookingsForEvent :one
SELECT COUNT(*)::bigint
  FROM bookings
 WHERE event_id = $1
   AND status IN ('confirmed', 'reserved');

-- name: UpdateBookingsBalanceDueForEvent :exec
UPDATE bookings
   SET balance_due_at = $2,
       updated_at = now()
 WHERE event_id = $1
   AND status IN ('reserved', 'pending_payment');
