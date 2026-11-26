-- name: ListUpcomingEvents :many
SELECT * FROM events
WHERE status = 'published' AND starts_at > now()
ORDER BY starts_at ASC;

-- name: ListPastEvents :many
SELECT * FROM events
WHERE status = 'published' AND starts_at <= now()
ORDER BY starts_at DESC;

-- name: ListTrips :many
SELECT * FROM events
WHERE status = 'published' AND is_trip = true AND starts_at > now()
ORDER BY starts_at ASC;

-- name: GetEventBySlug :one
SELECT * FROM events WHERE slug = $1;

-- name: GetEventByID :one
SELECT * FROM events WHERE id = $1;

-- name: HoldSeats :one
UPDATE events
   SET seats_held = seats_held + $2
 WHERE id = $1
   AND status = 'published'
   AND starts_at > now()
   AND seats_held + $2 <= capacity
RETURNING id, price_kes, capacity, seats_held;

-- name: ReleaseSeats :one
UPDATE events
   SET seats_held = GREATEST(0, seats_held - $2)
 WHERE id = $1
RETURNING id, capacity, seats_held;

-- name: ListAllEventsAdmin :many
SELECT * FROM events ORDER BY starts_at DESC;

-- name: CreateEvent :one
INSERT INTO events (
  slug, title, category, is_trip, is_adult_only, description,
  included, to_bring, location_name, meeting_point, latitude, longitude,
  starts_at, ends_at, booking_closes_at, price_kes, capacity, status,
  cover_key, cover_alt, cover_focal_x, cover_focal_y, refund_policy, created_by,
  allow_instalments, balance_due_at, show_countdown
) VALUES (
  $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23, $24,
  $25, $26, $27
) RETURNING *;

-- name: UpdateEvent :one
UPDATE events SET
  slug = $2, title = $3, category = $4, is_trip = $5, is_adult_only = $6,
  description = $7, included = $8, to_bring = $9, location_name = $10,
  meeting_point = $11, latitude = $12, longitude = $13, starts_at = $14,
  ends_at = $15, booking_closes_at = $16, price_kes = $17, capacity = $18,
  status = $19, cover_key = $20, cover_alt = $21, cover_focal_x = $22,
  cover_focal_y = $23, refund_policy = $24,
  allow_instalments = $25, balance_due_at = $26, show_countdown = $27
WHERE id = $1
RETURNING *;

-- name: ToggleEventCountdown :one
UPDATE events SET show_countdown = $2, updated_at = now() WHERE id = $1 RETURNING *;

-- name: UpdateEventStatus :one
UPDATE events SET status = $2, cancel_reason = $3, published_at = CASE WHEN $2 = 'published' AND published_at IS NULL THEN now() ELSE published_at END
WHERE id = $1 RETURNING *;

-- name: DeleteDraftEvent :exec
DELETE FROM events WHERE id = $1 AND status = 'draft';

-- name: AssignEventStaff :exec
INSERT INTO event_staff (event_id, user_id) VALUES ($1, $2) ON CONFLICT DO NOTHING;

-- name: RemoveEventStaff :exec
DELETE FROM event_staff WHERE event_id = $1 AND user_id = $2;

-- name: ListStaffForEvent :many
SELECT u.id, u.full_name, u.email, u.phone
FROM event_staff es
JOIN users u ON es.user_id = u.id
WHERE es.event_id = $1;

-- name: ListEventsForStaff :many
SELECT e.*
FROM event_staff es
JOIN events e ON es.event_id = e.id
WHERE es.user_id = $1 AND e.status = 'published'
ORDER BY e.starts_at DESC;

-- name: GetEventForUpdate :one
SELECT * FROM events WHERE id = $1 FOR UPDATE;

-- name: UpdateEventDatesAndPostpone :one
UPDATE events
   SET starts_at = $2,
       ends_at = $3,
       balance_due_at = $4,
       status = 'postponed',
       updated_at = now()
 WHERE id = $1
 RETURNING *;

-- name: ResetEventSeatsHeld :one
UPDATE events
   SET seats_held = 0,
       updated_at = now()
 WHERE id = $1
 RETURNING *;
