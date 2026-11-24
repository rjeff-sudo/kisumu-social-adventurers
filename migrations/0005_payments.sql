-- +goose Up
CREATE SEQUENCE support_ref_seq START 1001;

CREATE TABLE payments (
  id                  uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  booking_id          uuid        NOT NULL REFERENCES bookings(id),
  amount_kes          integer     NOT NULL CHECK (amount_kes > 0),
  phone               text        NOT NULL CHECK (phone ~ '^254[17][0-9]{8}$'),
  status              text        NOT NULL DEFAULT 'initiated'
                                  CHECK (status IN ('initiated','pending','succeeded','failed',
                                                    'cancelled','timeout','flagged')),
  merchant_request_id text,
  checkout_request_id text        UNIQUE,
  mpesa_receipt       text        UNIQUE,
  result_code         text,                 -- text because some Daraja codes are not plain integers
  result_desc         text,
  callback_amount_kes integer,
  callback_phone      text,
  transaction_at      timestamptz,
  flagged_reason      text,
  resolved_by         uuid        REFERENCES users(id),
  resolved_at         timestamptz,
  resolution_note     text,
  query_attempts      smallint    NOT NULL DEFAULT 0,
  last_queried_at     timestamptz,
  created_at          timestamptz NOT NULL DEFAULT now(),
  updated_at          timestamptz NOT NULL DEFAULT now(),
  completed_at        timestamptz,
  CONSTRAINT payments_success_chk
    CHECK (status <> 'succeeded' OR mpesa_receipt IS NOT NULL),
  CONSTRAINT payments_flag_chk
    CHECK (status <> 'flagged' OR flagged_reason IS NOT NULL)
);
-- at most one live attempt per booking
CREATE UNIQUE INDEX payments_one_live_per_booking
  ON payments (booking_id) WHERE status IN ('initiated','pending');
CREATE INDEX idx_payments_booking ON payments (booking_id);
CREATE INDEX idx_payments_pending_age ON payments (created_at) WHERE status = 'pending';
CREATE INDEX idx_payments_flagged ON payments (created_at) WHERE status = 'flagged';
CREATE TRIGGER payments_set_updated_at BEFORE UPDATE ON payments
  FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE payment_events (
  id          bigserial PRIMARY KEY,
  payment_id  uuid        NOT NULL REFERENCES payments(id),
  from_status text,
  to_status   text        NOT NULL,
  source      text        NOT NULL CHECK (source IN ('request','callback','query','worker','admin')),
  detail      jsonb,
  created_by  uuid        REFERENCES users(id),
  created_at  timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX idx_payment_events_payment ON payment_events (payment_id, created_at);

CREATE TABLE mpesa_callbacks (
  id                  bigserial PRIMARY KEY,
  checkout_request_id text,
  payload             jsonb       NOT NULL,
  source_ip           inet,
  received_at         timestamptz NOT NULL DEFAULT now(),
  processed_at        timestamptz,
  process_result      text        -- 'applied', 'duplicate', 'unknown_payment', 'amount_mismatch', 'error'
);
CREATE INDEX idx_mpesa_callbacks_checkout ON mpesa_callbacks (checkout_request_id);
CREATE INDEX idx_mpesa_callbacks_received ON mpesa_callbacks (received_at);

CREATE TABLE refunds (
  id               uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  booking_id       uuid        NOT NULL REFERENCES bookings(id),
  payment_id       uuid        REFERENCES payments(id),
  amount_kes       integer     NOT NULL CHECK (amount_kes >= 0),
  kind             text        NOT NULL CHECK (kind IN ('cash','voucher')),
  status           text        NOT NULL DEFAULT 'due' CHECK (status IN ('due','paid','waived')),
  tier             text,
  reason           text        NOT NULL,
  method           text        CHECK (method IN ('mpesa_manual','voucher_code','other')),
  mpesa_code       text        UNIQUE,
  voucher_promo_id uuid        REFERENCES promo_codes(id),
  note             text,
  due_at           timestamptz NOT NULL DEFAULT now(),
  paid_at          timestamptz,
  recorded_by      uuid        REFERENCES users(id),
  created_at       timestamptz NOT NULL DEFAULT now(),
  updated_at       timestamptz NOT NULL DEFAULT now(),
  CONSTRAINT refunds_paid_chk   CHECK (status <> 'paid' OR (paid_at IS NOT NULL AND recorded_by IS NOT NULL)),
  CONSTRAINT refunds_waived_chk CHECK (status <> 'waived' OR note IS NOT NULL)
);
CREATE UNIQUE INDEX refunds_one_due_per_booking ON refunds (booking_id) WHERE status = 'due';
CREATE TRIGGER refunds_set_updated_at BEFORE UPDATE ON refunds
  FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE payment_issues (
  id                 uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  ref                text        NOT NULL UNIQUE DEFAULT ('SUP-' || nextval('support_ref_seq')),
  user_id            uuid        REFERENCES users(id),
  contact_email      citext,
  phone              text        NOT NULL CHECK (phone ~ '^254[17][0-9]{8}$'),
  mpesa_receipt      text        NOT NULL CHECK (mpesa_receipt ~ '^[A-Z0-9]{10}$'),
  amount_kes         integer     NOT NULL CHECK (amount_kes > 0),
  booking_reference  text,
  note               text        CHECK (char_length(note) <= 500),
  status             text        NOT NULL DEFAULT 'open'
                                 CHECK (status IN ('open','auto_closed','needs_review','unmatched','resolved')),
  matched_payment_id uuid        REFERENCES payments(id),
  resolved_by        uuid        REFERENCES users(id),
  resolved_at        timestamptz,
  resolution_note    text,
  ip                 inet,
  user_agent         text,
  created_at         timestamptz NOT NULL DEFAULT now(),
  updated_at         timestamptz NOT NULL DEFAULT now(),
  CONSTRAINT payment_issues_contact_chk CHECK (user_id IS NOT NULL OR contact_email IS NOT NULL)
);
CREATE INDEX idx_payment_issues_status ON payment_issues (status, created_at);
CREATE INDEX idx_payment_issues_receipt ON payment_issues (mpesa_receipt);
CREATE TRIGGER payment_issues_set_updated_at BEFORE UPDATE ON payment_issues
  FOR EACH ROW EXECUTE FUNCTION set_updated_at();

-- +goose Down
DROP TABLE payment_issues, refunds, mpesa_callbacks, payment_events, payments;
DROP SEQUENCE support_ref_seq;
