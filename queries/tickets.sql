-- name: CreateTicket :one
INSERT INTO tickets (booking_id, seat_no, code, holder_name)
VALUES ($1, $2, $3, $4)
RETURNING *;

-- name: GetTicketsForBooking :many
SELECT * FROM tickets WHERE booking_id = $1 ORDER BY seat_no ASC;

-- name: GetTicketByCode :one
SELECT t.id, t.booking_id, t.seat_no, t.code, t.checked_in_at, t.checked_in_by, t.voided_at, t.created_at,
       b.reference as booking_ref, b.event_id, b.status as booking_status,
       b.seats as total_seats,
       e.title as event_title, COALESCE(NULLIF(t.holder_name, ''), u.full_name)::text as holder_name,
       COALESCE(su.full_name, '')::text as checked_in_by_name
FROM tickets t
JOIN bookings b ON t.booking_id = b.id
JOIN events e ON b.event_id = e.id
JOIN users u ON b.user_id = u.id
LEFT JOIN users su ON t.checked_in_by = su.id
WHERE t.code = $1;

-- name: GetTicketByID :one
SELECT t.id, t.booking_id, t.seat_no, t.code, t.checked_in_at, t.checked_in_by, t.voided_at, t.created_at,
       b.reference as booking_ref, b.event_id, b.status as booking_status,
       b.seats as total_seats,
       e.title as event_title, COALESCE(NULLIF(t.holder_name, ''), u.full_name)::text as holder_name,
       COALESCE(su.full_name, '')::text as checked_in_by_name
FROM tickets t
JOIN bookings b ON t.booking_id = b.id
JOIN events e ON b.event_id = e.id
JOIN users u ON b.user_id = u.id
LEFT JOIN users su ON t.checked_in_by = su.id
WHERE t.id = $1;

-- name: CheckInTicket :one
UPDATE tickets t
   SET checked_in_at = now(), checked_in_by = $2
  FROM bookings b, events e
 WHERE t.code = $1
   AND t.voided_at IS NULL
   AND t.checked_in_at IS NULL
   AND b.id = t.booking_id AND b.status = 'confirmed'
   AND b.event_id = $4
   AND e.id = b.event_id
   AND (e.id IN (SELECT event_id FROM event_staff WHERE user_id = $2) OR $3::bool)
RETURNING t.id, t.seat_no, b.reference, b.event_id, b.user_id;

-- name: CheckInTicketByID :one
UPDATE tickets t
   SET checked_in_at = now(), checked_in_by = $2
  FROM bookings b, events e
 WHERE t.id = $1
   AND t.voided_at IS NULL
   AND t.checked_in_at IS NULL
   AND b.id = t.booking_id AND b.status = 'confirmed'
   AND b.event_id = $4
   AND e.id = b.event_id
   AND (e.id IN (SELECT event_id FROM event_staff WHERE user_id = $2) OR $3::bool)
RETURNING t.id, t.seat_no, b.reference, b.event_id, b.user_id;

-- name: IsStaffAssignedToEvent :one
SELECT EXISTS(
  SELECT 1 FROM event_staff WHERE event_id = $1 AND user_id = $2
)::bool;

-- name: SearchStaffTickets :many
SELECT t.id, t.seat_no, t.checked_in_at, b.reference, b.seats AS total_seats,
       COALESCE(NULLIF(t.holder_name, ''), u.full_name)::text as holder,
       COALESCE(RIGHT(u.phone, 3), '')::text as phone_last3
FROM tickets t
JOIN bookings b ON t.booking_id = b.id
JOIN users u ON b.user_id = u.id
WHERE b.event_id = $1
  AND b.status = 'confirmed'
  AND t.voided_at IS NULL
  AND (
    COALESCE(NULLIF(t.holder_name, ''), u.full_name) ILIKE '%' || @escaped_query::text || '%' ESCAPE '\'
    OR b.reference ILIKE '%' || @escaped_query::text || '%' ESCAPE '\'
    OR (b.reference || '-' || t.seat_no::text) ILIKE '%' || @escaped_query::text || '%' ESCAPE '\'
    OR (@norm_phone::text <> '' AND (
      u.phone LIKE '%' || @norm_phone::text || '%' ESCAPE '\'
      OR u.phone LIKE '%' || @raw_phone_digits::text || '%' ESCAPE '\'
    ))
  )
ORDER BY LOWER(COALESCE(NULLIF(t.holder_name, ''), u.full_name)) ASC, t.seat_no ASC
LIMIT 20;

-- name: GetStaffEventCounts :one
SELECT
  COUNT(t.id) FILTER (WHERE t.checked_in_at IS NOT NULL) as checked_in_count,
  COUNT(t.id) as total_tickets
FROM tickets t
JOIN bookings b ON t.booking_id = b.id
WHERE b.event_id = $1 AND b.status = 'confirmed' AND t.voided_at IS NULL;

-- name: VoidTicketsForBooking :exec
UPDATE tickets SET voided_at = now() WHERE booking_id = $1;

-- name: CountCheckedInByEvent :many
SELECT b.event_id,
       COUNT(t.id) FILTER (WHERE t.checked_in_at IS NOT NULL)::int AS scanned_count,
       COUNT(t.id)::int AS booked_tickets
FROM tickets t
JOIN bookings b ON t.booking_id = b.id
WHERE b.status = 'confirmed' AND t.voided_at IS NULL
GROUP BY b.event_id;

-- name: GetEventAttendanceSummary :one
SELECT
  COALESCE((SELECT SUM(b.seats) FROM bookings b WHERE b.event_id = $1 AND b.status = 'confirmed'), 0)::int AS booked_slots,
  COALESCE((SELECT SUM(b.seats) FROM bookings b WHERE b.event_id = $1 AND b.status = 'reserved'), 0)::int AS reserved_slots,
  COALESCE((SELECT SUM(b.seats) FROM bookings b WHERE b.event_id = $1 AND b.status = 'pending_payment' AND (b.expires_at >= now() OR EXISTS (SELECT 1 FROM payments p WHERE p.booking_id = b.id AND p.status IN ('initiated','pending','flagged')))), 0)::int AS held_unpaid_slots,
  COALESCE((SELECT COUNT(t.id) FILTER (WHERE t.checked_in_at IS NOT NULL) FROM tickets t JOIN bookings b ON t.booking_id = b.id WHERE b.event_id = $1 AND b.status = 'confirmed' AND t.voided_at IS NULL), 0)::int AS scanned_count,
  COALESCE((SELECT COUNT(t.id) FROM tickets t JOIN bookings b ON t.booking_id = b.id WHERE b.event_id = $1 AND b.status = 'confirmed' AND t.voided_at IS NULL), 0)::int AS total_tickets;

-- name: ListEventAttendance :many
SELECT t.id, t.seat_no, t.checked_in_at, b.reference, b.seats AS total_seats,
       COALESCE(NULLIF(t.holder_name, ''), u.full_name)::text AS holder,
       COALESCE(RIGHT(u.phone, 3), '')::text AS phone_last3,
       COALESCE(su.full_name, '')::text AS checked_in_by_name
FROM tickets t
JOIN bookings b ON t.booking_id = b.id
JOIN users u ON b.user_id = u.id
LEFT JOIN users su ON t.checked_in_by = su.id
WHERE b.event_id = @event_id
  AND b.status = 'confirmed'
  AND t.voided_at IS NULL
  AND (
    @show_filter::text = 'all'
    OR (@show_filter::text = 'scanned' AND t.checked_in_at IS NOT NULL)
    OR (@show_filter::text = 'not_scanned' AND t.checked_in_at IS NULL)
  )
  AND (
    @escaped_query::text = ''
    OR COALESCE(NULLIF(t.holder_name, ''), u.full_name) ILIKE '%' || @escaped_query::text || '%' ESCAPE '\'
    OR b.reference ILIKE '%' || @escaped_query::text || '%' ESCAPE '\'
    OR (b.reference || '-' || t.seat_no::text) ILIKE '%' || @escaped_query::text || '%' ESCAPE '\'
  )
ORDER BY LOWER(COALESCE(NULLIF(t.holder_name, ''), u.full_name)) ASC, b.reference ASC, t.seat_no ASC
LIMIT 500;

-- name: UndoCheckIn :one
UPDATE tickets t
SET checked_in_at = NULL, checked_in_by = NULL
WHERE id = $1
RETURNING *;
