-- name: GetPromoByCode :one
SELECT * FROM promo_codes
WHERE code = $1 AND is_active = true
  AND (valid_from IS NULL OR valid_from <= now())
  AND (valid_to IS NULL OR valid_to > now())
  AND (max_uses IS NULL OR used_count < max_uses);

-- name: UsePromo :one
UPDATE promo_codes
   SET used_count = used_count + 1
 WHERE id = $1
   AND is_active = true
   AND (valid_from IS NULL OR valid_from <= now())
   AND (valid_to   IS NULL OR valid_to   >  now())
   AND (max_uses IS NULL OR used_count < max_uses)
RETURNING id, kind, value;

-- name: ReleasePromo :one
UPDATE promo_codes
   SET used_count = GREATEST(0, used_count - 1)
 WHERE id = $1
RETURNING id, used_count;

-- name: ListPromoCodesAdmin :many
SELECT * FROM promo_codes ORDER BY created_at DESC;

-- name: CreatePromoCode :one
INSERT INTO promo_codes (
  code, kind, value, event_id, valid_from, valid_to, max_uses, is_active, note, created_by
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
RETURNING *;

-- name: DeactivatePromoCode :one
UPDATE promo_codes SET is_active = false WHERE id = $1 RETURNING *;

-- name: ListActiveLodges :many
SELECT * FROM lodges WHERE is_active = true ORDER BY sort_order ASC, name ASC;

-- name: ListLodgesAdmin :many
SELECT * FROM lodges ORDER BY sort_order ASC, name ASC;

-- name: GetLodgeByID :one
SELECT * FROM lodges WHERE id = $1;

-- name: GetLodgeBySlug :one
SELECT * FROM lodges WHERE slug = $1;

-- name: ToggleLodgeActive :one
UPDATE lodges SET is_active = NOT is_active WHERE id = $1 RETURNING *;

-- name: CreateLodge :one
INSERT INTO lodges (
  slug, name, location, description, amenities, price_from_kes,
  image_key, image_alt, focal_x, focal_y, is_featured, is_active, sort_order
) VALUES (
  @slug, @name, @location, @description, COALESCE(@amenities::text[], '{}'), @price_from_kes,
  @image_key, @image_alt, @focal_x, @focal_y, @is_featured, @is_active, @sort_order
) RETURNING *;

-- name: UpdateLodge :one
UPDATE lodges SET
  slug = @slug, name = @name, location = @location, description = @description,
  amenities = COALESCE(@amenities::text[], '{}'),
  price_from_kes = @price_from_kes, image_key = @image_key, image_alt = @image_alt, focal_x = @focal_x,
  focal_y = @focal_y, is_featured = @is_featured, is_active = @is_active, sort_order = @sort_order
WHERE id = @id
RETURNING *;

-- name: DeleteLodge :exec
DELETE FROM lodges WHERE id = $1;

-- name: ListPublishedAlbums :many
SELECT a.*, p.file_key as cover_file_key, p.alt_text as cover_alt,
       COALESCE(e.title, '')::text as event_title,
       (SELECT COUNT(*) FROM photos WHERE album_id = a.id AND is_hidden = false) as photo_count
FROM albums a
LEFT JOIN photos p ON a.cover_photo_id = p.id
LEFT JOIN events e ON a.event_id = e.id
WHERE a.is_published = true
ORDER BY a.album_date DESC;

-- name: GetPublishedAlbumByEventID :one
SELECT a.*,
       (SELECT COUNT(*) FROM photos WHERE album_id = a.id AND is_hidden = false) as photo_count
FROM albums a
WHERE a.event_id = $1 AND a.is_published = true
ORDER BY a.created_at DESC
LIMIT 1;

-- name: ListEventAlbumSlugs :many
SELECT DISTINCT ON (a.event_id) a.event_id, a.slug
FROM albums a
WHERE a.event_id IS NOT NULL
  AND a.is_published = true
  AND EXISTS (SELECT 1 FROM photos p WHERE p.album_id = a.id AND p.is_hidden = false)
ORDER BY a.event_id, a.created_at DESC;

-- name: GetAlbumBySlug :one
SELECT * FROM albums WHERE slug = $1 AND is_published = true;

-- name: GetAlbumByID :one
SELECT * FROM albums WHERE id = $1;

-- name: ListPhotosForAlbum :many
SELECT * FROM photos
WHERE album_id = $1 AND is_hidden = false
ORDER BY sort_order ASC, created_at ASC;

-- name: GetAlbumByEventIDAny :one
SELECT * FROM albums
WHERE event_id = $1
ORDER BY created_at ASC
LIMIT 1;

-- name: ListPhotosForAlbumAdmin :many
SELECT * FROM photos
WHERE album_id = $1
ORDER BY sort_order ASC, created_at ASC;

-- name: GetPhotoByID :one
SELECT * FROM photos WHERE id = $1;

-- name: DeletePhotoByID :exec
DELETE FROM photos WHERE id = $1 AND album_id = $2;

-- name: CreateAlbum :one
INSERT INTO albums (slug, title, album_date, event_id, is_published)
VALUES ($1, $2, $3, $4, $5)
RETURNING *;

-- name: UpdateAlbumCover :exec
UPDATE albums SET cover_photo_id = $2 WHERE id = $1;

-- name: CreatePhoto :one
INSERT INTO photos (
  album_id, file_key, width, height, alt_text, focal_x, focal_y, sort_order, is_hidden, uploaded_by
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
RETURNING *;

-- name: DeletePhoto :exec
DELETE FROM photos WHERE id = $1;

-- name: ListPublishedFaqs :many
SELECT * FROM faqs WHERE is_published = true ORDER BY sort_order ASC;

-- name: ListAllFaqsAdmin :many
SELECT * FROM faqs ORDER BY sort_order ASC;

-- name: CreateFaq :one
INSERT INTO faqs (question, answer, sort_order, is_published)
VALUES ($1, $2, $3, $4)
RETURNING *;

-- name: UpdateFaq :one
UPDATE faqs SET question = $2, answer = $3, sort_order = $4, is_published = $5
WHERE id = $1 RETURNING *;

-- name: DeleteFaq :exec
DELETE FROM faqs WHERE id = $1;

-- name: GetSetting :one
SELECT value FROM settings WHERE key = $1;

-- name: ListAllSettings :many
SELECT * FROM settings;

-- name: UpdateSetting :exec
INSERT INTO settings (key, value, updated_by, updated_at)
VALUES ($1, $2, $3, now())
ON CONFLICT (key) DO UPDATE
SET value = EXCLUDED.value, updated_by = EXCLUDED.updated_by, updated_at = now();

-- name: AddNewsletterSubscriber :one
INSERT INTO newsletter_subscribers (email, consent_ip, source, unsubscribe_hash)
VALUES ($1, $2, $3, $4)
ON CONFLICT (email) DO UPDATE SET consent_at = now(), unsubscribed_at = NULL
RETURNING *;

-- name: UnsubscribeNewsletter :exec
UPDATE newsletter_subscribers SET unsubscribed_at = now() WHERE unsubscribe_hash = $1;

-- name: QueueNotification :one
INSERT INTO notifications (kind, channel, user_id, to_address, payload, dedupe_key)
VALUES ($1, $2, $3, $4, $5, $6)
ON CONFLICT (dedupe_key) DO NOTHING
RETURNING *;

-- name: FetchDueNotifications :many
SELECT * FROM notifications
WHERE status IN ('queued','failed') AND next_attempt_at <= now()
ORDER BY next_attempt_at ASC
LIMIT 50
FOR UPDATE SKIP LOCKED;

-- name: MarkNotificationSent :exec
UPDATE notifications SET
  status = 'sent',
  sent_at = now(),
  payload = payload - 'reset_url' - 'verify_url' - 'tickets' - 'qr_codes'
WHERE id = $1;

-- name: MarkNotificationFailed :exec
UPDATE notifications SET
  status = CASE WHEN attempts + 1 >= @max_attempts::int THEN 'dead' ELSE 'failed' END,
  attempts = attempts + 1,
  next_attempt_at = now() + (interval '1 minute' * (attempts + 1) * (attempts + 1)),
  last_error = @last_error,
  payload = CASE WHEN attempts + 1 >= @max_attempts::int THEN payload - 'reset_url' - 'verify_url' - 'tickets' - 'qr_codes' ELSE payload END
WHERE id = @id;

-- name: ListFailedNotificationsAdmin :many
SELECT n.*, u.full_name as user_name, u.email as user_email
FROM notifications n
LEFT JOIN users u ON n.user_id = u.id
WHERE n.status IN ('failed', 'dead')
ORDER BY n.created_at DESC
LIMIT 50;

-- name: LogAudit :one
INSERT INTO audit_log (actor_id, actor_role, action, entity, entity_id, before, after, ip)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
RETURNING *;

-- name: ListAuditLogs :many
SELECT * FROM audit_log ORDER BY created_at DESC LIMIT $1 OFFSET $2;

-- name: CreatePaymentIssue :one
INSERT INTO payment_issues (
  user_id, contact_email, phone, mpesa_receipt, amount_kes, booking_reference, note, ip, user_agent
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
RETURNING *;

-- name: FindMatchingPaymentForIssue :one
SELECT * FROM payments WHERE mpesa_receipt = $1;

-- name: ListPaymentIssuesAdmin :many
SELECT pi.*, p.status as payment_status, p.booking_id
FROM payment_issues pi
LEFT JOIN payments p ON pi.matched_payment_id = p.id
ORDER BY pi.created_at DESC;

-- name: ResolvePaymentIssue :one
UPDATE payment_issues SET
  status = $2,
  matched_payment_id = COALESCE($3, matched_payment_id),
  resolved_by = $4,
  resolved_at = now(),
  resolution_note = $5
WHERE id = $1
RETURNING *;

-- name: CreateRefund :one
INSERT INTO refunds (
  booking_id, payment_id, amount_kes, kind, status, tier, reason, method, due_at
) VALUES ($1, $2, $3, $4, 'due', $5, $6, $7, now())
RETURNING *;

-- name: ListDueRefundsAdmin :many
SELECT r.*, b.reference as booking_ref, u.full_name as user_name, u.phone as user_phone
FROM refunds r
JOIN bookings b ON r.booking_id = b.id
JOIN users u ON b.user_id = u.id
WHERE r.status = 'due'
ORDER BY r.due_at ASC;

-- name: MarkRefundPaid :one
UPDATE refunds SET
  status = 'paid',
  paid_at = now(),
  recorded_by = $2,
  method = $3,
  mpesa_code = $4,
  note = $5
WHERE id = $1
RETURNING *;


-- name: GetLatestTermsVersion :one
SELECT * FROM terms_versions ORDER BY published_at DESC LIMIT 1;

-- name: GetTermsVersion :one
SELECT * FROM terms_versions WHERE version = $1;
