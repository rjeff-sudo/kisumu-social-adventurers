-- +goose Up
-- 1. Events additions: instalments, balance due override, and countdown toggle
ALTER TABLE events ADD COLUMN allow_instalments boolean NOT NULL DEFAULT false;
ALTER TABLE events ADD COLUMN balance_due_at timestamptz;
ALTER TABLE events ADD COLUMN show_countdown boolean NOT NULL DEFAULT false;

-- 2. Bookings status check update to support 'reserved' and 'forfeited'
ALTER TABLE bookings DROP CONSTRAINT bookings_status_check;
ALTER TABLE bookings ADD CONSTRAINT bookings_status_check
  CHECK (status IN ('pending_payment', 'reserved', 'confirmed', 'cancelled', 'forfeited', 'expired', 'refunded', 'needs_refund'));

-- 3. Bookings instalment additions
ALTER TABLE bookings ADD COLUMN plan text NOT NULL DEFAULT 'full' CHECK (plan IN ('full', 'instalment'));
ALTER TABLE bookings ADD COLUMN paid_kes integer NOT NULL DEFAULT 0;
ALTER TABLE bookings ADD COLUMN balance_due_at timestamptz;
ALTER TABLE bookings ADD CONSTRAINT bookings_paid_kes_chk CHECK (paid_kes >= 0 AND paid_kes <= total_kes);

-- For existing confirmed bookings, backfill paid_kes = total_kes
UPDATE bookings SET paid_kes = total_kes WHERE status = 'confirmed';

CREATE INDEX idx_bookings_reserved_deadline ON bookings (balance_due_at) WHERE status = 'reserved';

-- 4. Terms versions table
CREATE TABLE terms_versions (
  version       text PRIMARY KEY,
  published_at  timestamptz NOT NULL DEFAULT now(),
  body_hash     text NOT NULL,
  created_at    timestamptz NOT NULL DEFAULT now()
);

INSERT INTO terms_versions (version, published_at, body_hash)
VALUES ('v1.0', now(), 'ksa-terms-v1.0-sha256-initial')
ON CONFLICT (version) DO NOTHING;

-- 5. Terms tracking on users and bookings
ALTER TABLE users ADD COLUMN terms_version text REFERENCES terms_versions(version);
UPDATE users SET terms_version = 'v1.0' WHERE terms_version IS NULL;

ALTER TABLE bookings ADD COLUMN terms_version text REFERENCES terms_versions(version);
ALTER TABLE bookings ADD COLUMN terms_accepted_at timestamptz;
UPDATE bookings SET terms_version = 'v1.0', terms_accepted_at = created_at WHERE terms_version IS NULL;

-- 6. Carry-forward credits ledger
CREATE TABLE credits (
  id                uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  user_id           uuid NOT NULL REFERENCES users(id) ON DELETE RESTRICT,
  source_booking_id uuid REFERENCES bookings(id) ON DELETE SET NULL,
  amount_kes        integer NOT NULL CHECK (amount_kes > 0),
  remaining_kes     integer NOT NULL CHECK (remaining_kes >= 0),
  status            text NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'used', 'expired', 'void')),
  expires_at        timestamptz NOT NULL,
  created_at        timestamptz NOT NULL DEFAULT now(),
  updated_at        timestamptz NOT NULL DEFAULT now(),
  CONSTRAINT credits_remaining_chk CHECK (remaining_kes >= 0 AND remaining_kes <= amount_kes)
);
CREATE INDEX idx_credits_user_status ON credits (user_id, status, expires_at);
CREATE TRIGGER credits_set_updated_at BEFORE UPDATE ON credits
  FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE credit_uses (
  id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  credit_id   uuid NOT NULL REFERENCES credits(id) ON DELETE RESTRICT,
  booking_id  uuid NOT NULL REFERENCES bookings(id) ON DELETE RESTRICT,
  amount_kes  integer NOT NULL CHECK (amount_kes > 0),
  created_at  timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX idx_credit_uses_booking ON credit_uses (booking_id);
CREATE INDEX idx_credit_uses_credit ON credit_uses (credit_id);

-- 7. Grant permissions to ksa_app if exists
GRANT SELECT, INSERT, UPDATE, DELETE ON credits, credit_uses, terms_versions TO ksa_app;

-- 8. Business settings defaults
INSERT INTO settings (key, value) VALUES
  ('instalment_deposit_percent', '50'),
  ('instalment_min_kes', '500'),
  ('balance_due_hours_before_event', '72'),
  ('grace_hours', '0'),
  ('credit_validity_days', '90'),
  ('countdown_enabled', 'true')
ON CONFLICT (key) DO NOTHING;

-- +goose Down
DELETE FROM settings WHERE key IN (
  'instalment_deposit_percent',
  'instalment_min_kes',
  'balance_due_hours_before_event',
  'grace_hours',
  'credit_validity_days',
  'countdown_enabled'
);

ALTER TABLE bookings DROP COLUMN IF EXISTS terms_accepted_at;
ALTER TABLE bookings DROP COLUMN IF EXISTS terms_version;
ALTER TABLE users DROP COLUMN IF EXISTS terms_version;

DROP TABLE IF EXISTS credit_uses;
DROP TABLE IF EXISTS credits;
DROP TABLE IF EXISTS terms_versions;

ALTER TABLE bookings DROP CONSTRAINT IF EXISTS bookings_paid_kes_chk;
ALTER TABLE bookings DROP COLUMN IF EXISTS balance_due_at;
ALTER TABLE bookings DROP COLUMN IF EXISTS paid_kes;
ALTER TABLE bookings DROP COLUMN IF EXISTS plan;

ALTER TABLE bookings DROP CONSTRAINT IF EXISTS bookings_status_check;
ALTER TABLE bookings ADD CONSTRAINT bookings_status_check
  CHECK (status IN ('pending_payment', 'confirmed', 'cancelled', 'expired', 'refunded', 'needs_refund'));

ALTER TABLE events DROP COLUMN IF EXISTS show_countdown;
ALTER TABLE events DROP COLUMN IF EXISTS balance_due_at;
ALTER TABLE events DROP COLUMN IF EXISTS allow_instalments;
