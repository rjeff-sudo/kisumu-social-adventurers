-- name: ListUpcomingEvents :many
SELECT * FROM events
WHERE status = 'published'
  AND COALESCE(ends_at, starts_at + interval '24 hours') > now()
ORDER BY starts_at ASC;

-- name: ListPastEvents :many
SELECT * FROM events
WHERE status = 'published'
  AND COALESCE(ends_at, starts_at + interval '24 hours') <= now()
ORDER BY starts_at DESC;

-- name: ListTrips :many
SELECT * FROM events
WHERE status = 'published'
  AND is_trip = true
  AND COALESCE(ends_at, starts_at + interval '24 hours') > now()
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
  @slug, @title, @category, @is_trip, @is_adult_only, @description,
  COALESCE(@included::text[], '{}'), COALESCE(@to_bring::text[], '{}'),
  @location_name, @meeting_point, @latitude, @longitude,
  @starts_at, @ends_at, @booking_closes_at, @price_kes, @capacity, @status,
  @cover_key, @cover_alt, @cover_focal_x, @cover_focal_y, @refund_policy, @created_by,
  @allow_instalments, @balance_due_at, @show_countdown
) RETURNING *;

-- name: UpdateEvent :one
UPDATE events SET
  slug = @slug, title = @title, category = @category, is_trip = @is_trip, is_adult_only = @is_adult_only,
  description = @description,
  included = COALESCE(@included::text[], '{}'),
  to_bring = COALESCE(@to_bring::text[], '{}'),
  location_name = @location_name,
  meeting_point = @meeting_point, latitude = @latitude, longitude = @longitude, starts_at = @starts_at,
  ends_at = @ends_at, booking_closes_at = @booking_closes_at, price_kes = @price_kes, capacity = @capacity,
  status = @status, cover_key = @cover_key, cover_alt = @cover_alt, cover_focal_x = @cover_focal_x,
  cover_focal_y = @cover_focal_y, refund_policy = @refund_policy,
  allow_instalments = @allow_instalments, balance_due_at = @balance_due_at, show_countdown = @show_countdown
WHERE id = @id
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

-- name: ListStaffEventAssignments :many
SELECT es.user_id, es.event_id, e.title AS event_title, e.starts_at, e.ends_at, e.status AS event_status
FROM event_staff es
JOIN events e ON es.event_id = e.id
ORDER BY e.starts_at ASC;

-- name: ListPublishedNotEndedEvents :many
SELECT * FROM events
WHERE status = 'published'
  AND COALESCE(ends_at, starts_at + interval '24 hours') > now()
ORDER BY starts_at ASC;

-- name: DeleteAllEventStaffForUser :exec
DELETE FROM event_staff WHERE user_id = $1;

-- name: CountStaffByEvent :many
SELECT event_id, COUNT(*)::int AS staff_count
FROM event_staff
GROUP BY event_id;

-- name: ListEventsForStaff :many
SELECT e.*
FROM event_staff es
JOIN events e ON es.event_id = e.id
WHERE es.user_id = $1 AND e.status = 'published'
ORDER BY e.starts_at DESC;

-- name: ListActiveScannerEventsAdmin :many
SELECT * FROM events
WHERE status = 'published'
  AND starts_at <= now() + interval '12 hours'
  AND COALESCE(ends_at, starts_at + interval '24 hours') > now()
ORDER BY starts_at ASC;

-- name: ListActiveScannerEventsStaff :many
SELECT e.*
FROM event_staff es
JOIN events e ON es.event_id = e.id
WHERE es.user_id = $1
  AND e.status = 'published'
  AND e.starts_at <= now() + interval '12 hours'
  AND COALESCE(e.ends_at, e.starts_at + interval '24 hours') > now()
ORDER BY e.starts_at ASC;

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

-- name: ListExpiredUnblockedHeldSeatsByEvent :many
SELECT b.event_id, COALESCE(SUM(b.seats), 0)::int AS seats
  FROM bookings b
 WHERE b.status = 'pending_payment'
   AND b.expires_at < now()
   AND NOT EXISTS (
     SELECT 1 FROM payments p
      WHERE p.booking_id = b.id
        AND p.status IN ('initiated', 'pending', 'flagged')
   )
 GROUP BY b.event_id;
