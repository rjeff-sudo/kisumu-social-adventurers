-- +goose Up
CREATE TABLE bookings (
  id              uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  reference       text        NOT NULL UNIQUE
                              CHECK (reference ~ '^KSA-[A-HJ-NP-Z2-9]{6}$'),
  user_id         uuid        NOT NULL REFERENCES users(id),
  event_id        uuid        NOT NULL REFERENCES events(id),
  seats           smallint    NOT NULL CHECK (seats BETWEEN 1 AND 20),  -- app limit is in settings
  unit_price_kes  integer     NOT NULL CHECK (unit_price_kes >= 0),     -- price at booking time
  discount_kes    integer     NOT NULL DEFAULT 0 CHECK (discount_kes >= 0),
  total_kes       integer     NOT NULL CHECK (total_kes >= 0),
  promo_code_id   uuid        REFERENCES promo_codes(id),
  adult_confirmed boolean     NOT NULL DEFAULT false,
  status          text        NOT NULL DEFAULT 'pending_payment'
                              CHECK (status IN ('pending_payment','confirmed','cancelled',
                                                'expired','refunded','needs_refund')),
  expires_at      timestamptz,                                          -- the seat hold
  confirmed_at    timestamptz,
  cancelled_at    timestamptz,
  cancelled_by    uuid        REFERENCES users(id),
  cancel_reason   text,
  refund_tier     text,                                                 -- label of the tier applied
  refund_due_kes  integer     NOT NULL DEFAULT 0 CHECK (refund_due_kes >= 0),
  created_at      timestamptz NOT NULL DEFAULT now(),
  updated_at      timestamptz NOT NULL DEFAULT now(),
  CONSTRAINT bookings_total_chk  CHECK (total_kes = unit_price_kes * seats - discount_kes),
  CONSTRAINT bookings_hold_chk   CHECK (status <> 'pending_payment' OR expires_at IS NOT NULL),
  CONSTRAINT bookings_confirmed_chk CHECK (status <> 'confirmed' OR confirmed_at IS NOT NULL)
);
CREATE INDEX idx_bookings_user ON bookings (user_id, created_at DESC);
CREATE INDEX idx_bookings_event_status ON bookings (event_id, status);
CREATE INDEX idx_bookings_hold_expiry ON bookings (expires_at) WHERE status = 'pending_payment';
CREATE UNIQUE INDEX bookings_one_pending_per_user_event
  ON bookings (user_id, event_id) WHERE status = 'pending_payment';
CREATE INDEX idx_bookings_needs_attention ON bookings (updated_at)
  WHERE status = 'needs_refund' OR refund_due_kes > 0;
CREATE TRIGGER bookings_set_updated_at BEFORE UPDATE ON bookings
  FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE tickets (
  id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  booking_id    uuid        NOT NULL REFERENCES bookings(id) ON DELETE RESTRICT,
  seat_no       smallint    NOT NULL CHECK (seat_no >= 1),
  code          text        NOT NULL UNIQUE CHECK (char_length(code) >= 32),  -- 24 random bytes, base64url
  checked_in_at timestamptz,
  checked_in_by uuid        REFERENCES users(id),
  voided_at     timestamptz,
  created_at    timestamptz NOT NULL DEFAULT now(),
  UNIQUE (booking_id, seat_no),
  CONSTRAINT tickets_checkin_chk CHECK ((checked_in_at IS NULL) = (checked_in_by IS NULL))
);
CREATE INDEX idx_tickets_booking ON tickets (booking_id);

-- +goose Down
DROP TABLE tickets;
DROP TABLE bookings;
