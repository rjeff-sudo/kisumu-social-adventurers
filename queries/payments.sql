-- name: CreatePayment :one
INSERT INTO payments (booking_id, amount_kes, phone, status, merchant_request_id, checkout_request_id)
VALUES ($1, $2, $3, 'initiated', $4, $5)
RETURNING *;

-- name: GetPaymentByID :one
SELECT * FROM payments WHERE id = $1;

-- name: GetPaymentByIDForUpdate :one
SELECT * FROM payments WHERE id = $1 FOR UPDATE;

-- name: GetPaymentByReceipt :one
SELECT * FROM payments WHERE mpesa_receipt = $1;

-- name: GetPaymentByCheckoutReqID :one
SELECT * FROM payments WHERE checkout_request_id = $1;

-- name: GetPaymentByCheckoutReqIDForUpdate :one
SELECT * FROM payments WHERE checkout_request_id = $1 FOR UPDATE;

-- name: GetLivePaymentForBooking :one
SELECT * FROM payments
WHERE booking_id = $1 AND status IN ('initiated','pending')
ORDER BY created_at DESC LIMIT 1;

-- name: GetBlockingPaymentForBooking :one
SELECT * FROM payments
WHERE booking_id = $1
  AND (
    status IN ('initiated','pending')
    OR (status = 'flagged' AND resolved_at IS NULL)
  )
ORDER BY created_at DESC LIMIT 1;

-- name: GetLatestPaymentForBooking :one
SELECT * FROM payments
WHERE booking_id = $1
ORDER BY created_at DESC LIMIT 1;

-- name: UpdatePaymentPending :one
UPDATE payments
SET status = 'pending',
    merchant_request_id = COALESCE($2, merchant_request_id),
    checkout_request_id = COALESCE($3, checkout_request_id)
WHERE id = $1
RETURNING *;

-- name: UpdatePaymentStatus :one
UPDATE payments
SET status = $2,
    mpesa_receipt = COALESCE($3, mpesa_receipt),
    result_code = COALESCE($4, result_code),
    result_desc = COALESCE($5, result_desc),
    callback_amount_kes = COALESCE($6, callback_amount_kes),
    callback_phone = COALESCE($7, callback_phone),
    transaction_at = COALESCE($8, transaction_at),
    completed_at = CASE WHEN $2 IN ('succeeded','failed','cancelled','timeout') THEN now() ELSE completed_at END,
    flagged_reason = COALESCE($9, flagged_reason)
WHERE id = $1
RETURNING *;

-- name: UpdatePaymentQueryAttempt :exec
UPDATE payments
SET query_attempts = query_attempts + 1,
    last_queried_at = $2,
    result_code = COALESCE($3, result_code),
    result_desc = COALESCE($4, result_desc)
WHERE id = $1;

-- name: LogPaymentEvent :one
INSERT INTO payment_events (payment_id, from_status, to_status, source, detail, created_by)
VALUES ($1, $2, $3, $4, $5, $6)
RETURNING *;

-- name: ListPaymentEventsByPaymentID :many
SELECT * FROM payment_events
WHERE payment_id = $1
ORDER BY created_at ASC;

-- name: SaveMpesaCallback :one
INSERT INTO mpesa_callbacks (checkout_request_id, payload, source_ip, process_result)
VALUES ($1, $2, $3, $4)
RETURNING *;

-- name: PaymentsToQuery :many
SELECT id, booking_id, checkout_request_id, status, result_code, result_desc, query_attempts, last_queried_at, created_at
  FROM payments
 WHERE status = 'pending'
   AND created_at <= sqlc.arg(min_created_at)::timestamptz
   AND (
     last_queried_at IS NULL
     OR last_queried_at <= sqlc.arg(now)::timestamptz - (
       LEAST(30 * power(2, LEAST(GREATEST(query_attempts - 1, 0), 3))::int, 240) * interval '1 second'
     )
   )
 ORDER BY created_at
 LIMIT 20
 FOR UPDATE SKIP LOCKED;

-- name: ListPaymentsAdmin :many
SELECT p.*, b.reference as booking_ref, u.full_name as user_name
FROM payments p
JOIN bookings b ON p.booking_id = b.id
JOIN users u ON b.user_id = u.id
ORDER BY p.created_at DESC
LIMIT $1 OFFSET $2;

-- name: ListFlaggedPaymentsAdmin :many
SELECT p.*, b.reference as booking_ref, u.full_name as user_name
FROM payments p
JOIN bookings b ON p.booking_id = b.id
JOIN users u ON b.user_id = u.id
WHERE p.resolved_at IS NULL
  AND (p.status = 'flagged' OR p.flagged_reason IS NOT NULL)
ORDER BY p.created_at DESC;

-- name: ResolvePaymentFlag :one
UPDATE payments
SET status = $2,
    resolved_by = $3,
    resolved_at = now(),
    resolution_note = $4
WHERE id = $1
RETURNING *;

-- name: ClearPaymentResolution :one
UPDATE payments
SET resolved_by = NULL,
    resolved_at = NULL,
    resolution_note = $2
WHERE id = $1
RETURNING *;


-- name: UpdateMpesaCallbackResult :exec
UPDATE mpesa_callbacks
SET process_result = $2,
    processed_at = now()
WHERE id = $1;

-- name: InsertRefundForBooking :one
INSERT INTO refunds (booking_id, payment_id, amount_kes, kind, status, reason)
VALUES ($1, $2, $3, 'cash', 'due', $4)
ON CONFLICT (booking_id) WHERE status = 'due' DO UPDATE
SET amount_kes = refunds.amount_kes + EXCLUDED.amount_kes,
    updated_at = now()
RETURNING *;

-- name: CreateCashRefundForBooking :one
INSERT INTO refunds (booking_id, amount_kes, kind, status, tier, reason)
VALUES ($1, $2, 'cash', 'due', 'event_cancelled_by_ksa', $3)
ON CONFLICT (booking_id) WHERE status = 'due' DO UPDATE
SET amount_kes = refunds.amount_kes + EXCLUDED.amount_kes,
    reason = EXCLUDED.reason,
    tier = 'event_cancelled_by_ksa',
    updated_at = now()
RETURNING *;

-- name: GetRefundsForBooking :many
SELECT * FROM refunds WHERE booking_id = $1 ORDER BY created_at DESC;

-- name: UpsertDueCashRefund :one
INSERT INTO refunds (booking_id, amount_kes, kind, status, tier, reason)
VALUES ($1, $2, 'cash', 'due', 'admin_refund_void', $3)
ON CONFLICT (booking_id) WHERE status = 'due' DO UPDATE
SET amount_kes = EXCLUDED.amount_kes,
    reason = EXCLUDED.reason,
    tier = 'admin_refund_void',
    updated_at = now()
RETURNING *;

-- name: DeleteDueRefundForBooking :exec
DELETE FROM refunds
WHERE booking_id = $1 AND status = 'due';

-- name: FlagPendingPaymentByID :one
UPDATE payments
SET status = 'flagged',
    flagged_reason = COALESCE(flagged_reason, $2),
    result_code = COALESCE($3, result_code),
    result_desc = COALESCE($4, result_desc),
    updated_at = now()
WHERE id = $1
  AND status = 'pending'
RETURNING *;

-- name: AcquirePhoneSTKLock :exec
SELECT pg_advisory_xact_lock(hashtext('stk_phone:' || $1::text));

-- name: RecordSTKPushAttempt :one
INSERT INTO stk_push_attempts (phone, booking_id, user_id, created_at)
VALUES ($1, $2, $3, $4)
RETURNING *;

-- name: DeleteSTKPushAttemptByID :exec
DELETE FROM stk_push_attempts WHERE id = $1;

-- name: MarkPaymentTokenUnavailable :one
UPDATE payments
SET status = 'failed',
    result_code = 'STK_UNAVAILABLE',
    result_desc = $2,
    completed_at = now(),
    updated_at = now()
WHERE id = $1
  AND status = 'initiated'
RETURNING *;

-- name: CountRecentSTKPushAttemptsForPhone :one
SELECT COUNT(*)::bigint AS attempt_count,
       COALESCE(MIN(created_at), '1970-01-01T00:00:00Z'::timestamptz)::timestamptz AS earliest_attempt_at
FROM stk_push_attempts
WHERE phone = $1
  AND overridden_at IS NULL
  AND created_at > $2;

-- name: CountRecentFinalFailedPaymentsForBooking :one
SELECT COUNT(*)::bigint AS failure_count,
       COALESCE(MAX(COALESCE(completed_at, updated_at)), '1970-01-01T00:00:00Z'::timestamptz)::timestamptz AS latest_failure_at
FROM payments
WHERE booking_id = $1
  AND status IN ('failed', 'cancelled')
  AND (result_code IS NULL OR result_code NOT IN ('4999', 'STK_UNAVAILABLE'))
  AND COALESCE(completed_at, updated_at) > $2;

-- name: OverrideSTKPushAttemptsForBooking :exec
UPDATE stk_push_attempts
SET overridden_at = $2
WHERE booking_id = $1
  AND overridden_at IS NULL;

-- name: OverrideSTKPushAttemptsForPhone :exec
UPDATE stk_push_attempts
SET overridden_at = $2
WHERE phone = $1
  AND overridden_at IS NULL
  AND created_at > $3;

-- name: PurgeOldSTKPushAttempts :exec
DELETE FROM stk_push_attempts
WHERE created_at < $1;

-- name: FlagTimedOutPendingPayments :many
UPDATE payments
SET status = 'flagged',
    flagged_reason = COALESCE(flagged_reason, $2),
    updated_at = now()
WHERE status = 'pending'
  AND created_at <= $1
RETURNING *;

-- name: TimeoutPendingPayments :many
UPDATE payments
SET status = 'timeout',
    result_code = 9999,
    result_desc = 'Payment timed out after 15 minutes / max attempts',
    completed_at = now(),
    updated_at = now()
WHERE status = 'pending'
  AND (query_attempts >= $1 OR created_at < now() - interval '15 minutes')
RETURNING *;

-- name: FlagStaleInitiatedPayments :many
UPDATE payments
SET status = 'flagged',
    flagged_reason = 'Stale initiated payment: dispatch unconfirmed after 3 minutes',
    updated_at = now()
WHERE status = 'initiated'
  AND created_at < now() - interval '3 minutes'
RETURNING *;
