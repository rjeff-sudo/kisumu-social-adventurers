-- +goose Up
-- 1. Set default hold period to 5 minutes (editable in settings).
UPDATE settings
SET value = '5', updated_at = now()
WHERE key = 'hold_minutes' AND value::text IN ('"10"', '10');

-- 2. Track STK push initiations per phone in Postgres for restart-safe,
-- transactional record-then-check rate limiting across bookings and users.
CREATE TABLE stk_push_attempts (
  id            bigserial PRIMARY KEY,
  phone         text        NOT NULL CHECK (phone ~ '^254[17][0-9]{8}$'),
  booking_id    uuid        NOT NULL REFERENCES bookings(id) ON DELETE CASCADE,
  user_id       uuid        NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  overridden_at timestamptz,
  created_at    timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX idx_stk_push_attempts_phone_recent
  ON stk_push_attempts (phone, created_at DESC)
  WHERE overridden_at IS NULL;

-- 3. Support admin payment limit overrides per booking.
ALTER TABLE bookings ADD COLUMN payment_limit_overridden_at timestamptz;
ALTER TABLE bookings ADD COLUMN payment_limit_overridden_by uuid REFERENCES users(id);

GRANT SELECT, INSERT, UPDATE, DELETE ON stk_push_attempts TO ksa_app;
GRANT USAGE, SELECT ON SEQUENCE stk_push_attempts_id_seq TO ksa_app;

-- +goose Down
ALTER TABLE bookings DROP COLUMN IF EXISTS payment_limit_overridden_by;
ALTER TABLE bookings DROP COLUMN IF EXISTS payment_limit_overridden_at;
DROP TABLE IF EXISTS stk_push_attempts;
UPDATE settings SET value = '10' WHERE key = 'hold_minutes' AND value::text IN ('"5"', '5');
