-- name: CreateTicket :one
INSERT INTO tickets (booking_id, seat_no, code)
VALUES ($1, $2, $3)
RETURNING *;

-- name: GetTicketsForBooking :many
SELECT * FROM tickets WHERE booking_id = $1 ORDER BY seat_no ASC;

-- name: GetTicketByCode :one
SELECT t.*, b.reference as booking_ref, b.event_id, b.status as booking_status,
       e.title as event_title, u.full_name as holder_name
FROM tickets t
JOIN bookings b ON t.booking_id = b.id
JOIN events e ON b.event_id = e.id
JOIN users u ON b.user_id = u.id
WHERE t.code = $1;

-- name: GetTicketByID :one
SELECT t.*, b.reference as booking_ref, b.event_id, b.status as booking_status,
       e.title as event_title, u.full_name as holder_name
FROM tickets t
JOIN bookings b ON t.booking_id = b.id
JOIN events e ON b.event_id = e.id
JOIN users u ON b.user_id = u.id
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
SELECT t.id, t.seat_no, t.checked_in_at, b.reference, u.full_name as holder,
       RIGHT(u.phone, 3) as phone_last3
FROM tickets t
JOIN bookings b ON t.booking_id = b.id
JOIN users u ON b.user_id = u.id
WHERE b.event_id = $1
  AND b.status = 'confirmed'
  AND (u.full_name ILIKE '%' || $2 || '%' OR u.phone ILIKE '%' || $2 || '%' OR b.reference ILIKE '%' || $2 || '%')
ORDER BY t.seat_no ASC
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

-- name: UndoCheckIn :one
UPDATE tickets t
SET checked_in_at = NULL, checked_in_by = NULL
WHERE id = $1
RETURNING *;
