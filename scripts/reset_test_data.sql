-- One-time pre-launch script to wipe sandbox test data while keeping accounts,
-- configuration, content, and append-only audit_log.
-- Run as the database owner role (ksa_owner), NEVER by goose.
--
-- Dry run (default, ends with ROLLBACK):
--   psql "$DATABASE_URL" -v confirm=WIPE-SANDBOX-DATA -v cutoff='2026-12-08 12:00+03' -f scripts/reset_test_data.sql
--
-- Commit:
--   psql "$DATABASE_URL" -v confirm=WIPE-SANDBOX-DATA -v cutoff='2026-12-08 12:00+03' -v do_commit=1 -f scripts/reset_test_data.sql

\set ON_ERROR_STOP on

\if :{?confirm}
\else
  \set confirm ''
\endif
\if :{?cutoff}
\else
  \set cutoff ''
\endif
\if :{?do_commit}
\else
  \set do_commit 0
\endif

BEGIN;

SELECT set_config('ksa.reset_confirm', :'confirm', true) AS _set_confirm;
SELECT set_config('ksa.reset_cutoff_raw', :'cutoff', true) AS _set_cutoff;

DO $$
DECLARE
  v_confirm text := COALESCE(current_setting('ksa.reset_confirm', true), '');
  v_cutoff_raw text := COALESCE(current_setting('ksa.reset_cutoff_raw', true), '');
  v_cutoff timestamptz;
  v_newer_bookings bigint;
  v_newer_payments bigint;
BEGIN
  IF current_database() <> 'ksa' THEN
    RAISE EXCEPTION 'Refusing to run: current_database() is %, expected ksa', current_database();
  END IF;

  IF v_confirm <> 'WIPE-SANDBOX-DATA' THEN
    RAISE EXCEPTION 'Refusing to run: pass -v confirm=WIPE-SANDBOX-DATA';
  END IF;

  IF v_cutoff_raw IS NULL OR btrim(v_cutoff_raw) = '' THEN
    RAISE EXCEPTION 'Refusing to run: pass -v cutoff=''YYYY-MM-DD HH:MI+03''';
  END IF;

  BEGIN
    v_cutoff := v_cutoff_raw::timestamptz;
  EXCEPTION WHEN OTHERS THEN
    RAISE EXCEPTION 'Refusing to run: invalid cutoff % (expected YYYY-MM-DD HH:MI+03)', v_cutoff_raw;
  END;

  SELECT count(*) INTO v_newer_bookings FROM bookings WHERE created_at > v_cutoff;
  IF v_newer_bookings > 0 THEN
    RAISE EXCEPTION 'Refusing to run: found % booking(s) created after cutoff %', v_newer_bookings, v_cutoff;
  END IF;

  SELECT count(*) INTO v_newer_payments
  FROM payments
  WHERE created_at > v_cutoff
     OR (status = 'succeeded' AND mpesa_receipt IS NOT NULL AND created_at > v_cutoff);
  IF v_newer_payments > 0 THEN
    RAISE EXCEPTION 'Refusing to run: found % payment(s) created after cutoff %', v_newer_payments, v_cutoff;
  END IF;

  PERFORM set_config('ksa.reset_cutoff', v_cutoff::text, true);
END $$;

\echo '=== BEFORE WIPE (TOUCHED TABLES) ==='
SELECT table_name, row_count FROM (
  SELECT 1 AS ord, 'tickets' AS table_name, count(*)::bigint AS row_count FROM tickets
  UNION ALL SELECT 2, 'credit_uses', count(*) FROM credit_uses
  UNION ALL SELECT 3, 'credits', count(*) FROM credits
  UNION ALL SELECT 4, 'refunds', count(*) FROM refunds
  UNION ALL SELECT 5, 'payment_issues', count(*) FROM payment_issues
  UNION ALL SELECT 6, 'payment_events', count(*) FROM payment_events
  UNION ALL SELECT 7, 'mpesa_callbacks', count(*) FROM mpesa_callbacks
  UNION ALL SELECT 8, 'stk_push_attempts', count(*) FROM stk_push_attempts
  UNION ALL SELECT 9, 'payments', count(*) FROM payments
  UNION ALL SELECT 10, 'notifications (booking/event)', count(*) FROM notifications
    WHERE kind IN ('booking_confirmed','payment_failed','event_changed','refund_due','refund_paid')
       OR payload ? 'booking_id' OR payload ? 'booking_ref' OR payload ? 'event_id'
  UNION ALL SELECT 11, 'bookings', count(*) FROM bookings
  UNION ALL SELECT 12, 'event_staff', count(*) FROM event_staff
  UNION ALL SELECT 13, 'photos (event-linked)', count(*) FROM photos
    WHERE album_id IN (SELECT id FROM albums WHERE event_id IS NOT NULL)
  UNION ALL SELECT 14, 'albums (event-linked)', count(*) FROM albums WHERE event_id IS NOT NULL
  UNION ALL SELECT 15, 'events', count(*) FROM events
  UNION ALL SELECT 16, 'rate_limit_events', count(*) FROM rate_limit_events
) t ORDER BY ord;

-- Delete in FK-safe order (children before parents)
DELETE FROM tickets
WHERE created_at <= current_setting('ksa.reset_cutoff')::timestamptz;

DELETE FROM credit_uses
WHERE booking_id IN (
  SELECT id FROM bookings WHERE created_at <= current_setting('ksa.reset_cutoff')::timestamptz
);

DELETE FROM credits
WHERE created_at <= current_setting('ksa.reset_cutoff')::timestamptz;

DELETE FROM refunds
WHERE created_at <= current_setting('ksa.reset_cutoff')::timestamptz;

DELETE FROM payment_issues
WHERE created_at <= current_setting('ksa.reset_cutoff')::timestamptz;

DELETE FROM payment_events
WHERE created_at <= current_setting('ksa.reset_cutoff')::timestamptz;

DELETE FROM mpesa_callbacks
WHERE received_at <= current_setting('ksa.reset_cutoff')::timestamptz;

DELETE FROM stk_push_attempts
WHERE created_at <= current_setting('ksa.reset_cutoff')::timestamptz;

DELETE FROM payments
WHERE created_at <= current_setting('ksa.reset_cutoff')::timestamptz;

DELETE FROM notifications
WHERE created_at <= current_setting('ksa.reset_cutoff')::timestamptz
  AND (
    kind IN ('booking_confirmed','payment_failed','event_changed','refund_due','refund_paid')
    OR payload ? 'booking_id'
    OR payload ? 'booking_ref'
    OR payload ? 'event_id'
  );

DELETE FROM bookings
WHERE created_at <= current_setting('ksa.reset_cutoff')::timestamptz;

-- Reset promo_codes usage counter for kept global promo codes
UPDATE promo_codes SET used_count = 0 WHERE event_id IS NULL;

DELETE FROM event_staff
WHERE event_id IN (
  SELECT id FROM events WHERE created_at <= current_setting('ksa.reset_cutoff')::timestamptz
);

DELETE FROM photos
WHERE album_id IN (
  SELECT id FROM albums
  WHERE event_id IS NOT NULL
    AND created_at <= current_setting('ksa.reset_cutoff')::timestamptz
);

DELETE FROM albums
WHERE event_id IS NOT NULL
  AND created_at <= current_setting('ksa.reset_cutoff')::timestamptz;

DELETE FROM events
WHERE created_at <= current_setting('ksa.reset_cutoff')::timestamptz;

DELETE FROM rate_limit_events
WHERE created_at <= current_setting('ksa.reset_cutoff')::timestamptz;

\echo '=== AFTER WIPE (TOUCHED TABLES) ==='
SELECT table_name, row_count FROM (
  SELECT 1 AS ord, 'tickets' AS table_name, count(*)::bigint AS row_count FROM tickets
  UNION ALL SELECT 2, 'credit_uses', count(*) FROM credit_uses
  UNION ALL SELECT 3, 'credits', count(*) FROM credits
  UNION ALL SELECT 4, 'refunds', count(*) FROM refunds
  UNION ALL SELECT 5, 'payment_issues', count(*) FROM payment_issues
  UNION ALL SELECT 6, 'payment_events', count(*) FROM payment_events
  UNION ALL SELECT 7, 'mpesa_callbacks', count(*) FROM mpesa_callbacks
  UNION ALL SELECT 8, 'stk_push_attempts', count(*) FROM stk_push_attempts
  UNION ALL SELECT 9, 'payments', count(*) FROM payments
  UNION ALL SELECT 10, 'notifications (booking/event)', count(*) FROM notifications
    WHERE kind IN ('booking_confirmed','payment_failed','event_changed','refund_due','refund_paid')
       OR payload ? 'booking_id' OR payload ? 'booking_ref' OR payload ? 'event_id'
  UNION ALL SELECT 11, 'bookings', count(*) FROM bookings
  UNION ALL SELECT 12, 'event_staff', count(*) FROM event_staff
  UNION ALL SELECT 13, 'photos (event-linked)', count(*) FROM photos
    WHERE album_id IN (SELECT id FROM albums WHERE event_id IS NOT NULL)
  UNION ALL SELECT 14, 'albums (event-linked)', count(*) FROM albums WHERE event_id IS NOT NULL
  UNION ALL SELECT 15, 'events', count(*) FROM events
  UNION ALL SELECT 16, 'rate_limit_events', count(*) FROM rate_limit_events
) t ORDER BY ord;

\echo '=== KEPT TABLES ==='
SELECT table_name, row_count FROM (
  SELECT 1 AS ord, 'users' AS table_name, count(*)::bigint AS row_count FROM users
  UNION ALL SELECT 2, 'sessions', count(*) FROM sessions
  UNION ALL SELECT 3, 'auth_tokens', count(*) FROM auth_tokens
  UNION ALL SELECT 4, 'settings', count(*) FROM settings
  UNION ALL SELECT 5, 'terms_versions', count(*) FROM terms_versions
  UNION ALL SELECT 6, 'lodges', count(*) FROM lodges
  UNION ALL SELECT 7, 'faqs', count(*) FROM faqs
  UNION ALL SELECT 8, 'newsletter_subscribers', count(*) FROM newsletter_subscribers
  UNION ALL SELECT 9, 'promo_codes', count(*) FROM promo_codes
  UNION ALL SELECT 10, 'albums (standalone)', count(*) FROM albums WHERE event_id IS NULL
  UNION ALL SELECT 11, 'photos (standalone)', count(*) FROM photos
    WHERE album_id IN (SELECT id FROM albums WHERE event_id IS NULL)
  UNION ALL SELECT 12, 'audit_log', count(*) FROM audit_log
) t ORDER BY ord;

\if :do_commit
COMMIT;
\echo 'COMMITTED sandbox data reset.'
\else
ROLLBACK;
\echo 'DRY RUN ONLY: ROLLED BACK (pass -v do_commit=1 to commit).'
\endif
