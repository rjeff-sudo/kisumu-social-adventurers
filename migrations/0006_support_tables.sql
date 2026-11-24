-- +goose Up
CREATE TABLE newsletter_subscribers (
  id               uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  email            citext      NOT NULL UNIQUE,
  consent_at       timestamptz NOT NULL DEFAULT now(),
  consent_ip       inet,
  source           text        NOT NULL DEFAULT 'footer',
  unsubscribe_hash text        NOT NULL UNIQUE,   -- SHA-256 of the token in the email link
  unsubscribed_at  timestamptz,
  created_at       timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE notifications (
  id              bigserial PRIMARY KEY,
  kind            text        NOT NULL,   -- 'booking_confirmed','payment_failed','event_changed','password_reset','verify_email','refund_due','refund_paid'
  channel         text        NOT NULL CHECK (channel IN ('email','sms')),
  user_id         uuid        REFERENCES users(id),
  to_address      text        NOT NULL,
  payload         jsonb       NOT NULL DEFAULT '{}',
  status          text        NOT NULL DEFAULT 'queued'
                              CHECK (status IN ('queued','sending','sent','failed','dead')),
  attempts        smallint    NOT NULL DEFAULT 0,
  next_attempt_at timestamptz NOT NULL DEFAULT now(),
  last_error      text,
  dedupe_key      text        UNIQUE,     -- e.g. 'booking_confirmed:<booking id>'
  sent_at         timestamptz,
  created_at      timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX idx_notifications_due ON notifications (next_attempt_at)
  WHERE status IN ('queued','failed');

CREATE TABLE audit_log (
  id          bigserial PRIMARY KEY,
  actor_id    uuid        REFERENCES users(id),
  actor_role  text,
  action      text        NOT NULL,   -- 'event.update','booking.cancel','refund.paid','payment.resolve','user.role_change',...
  entity      text        NOT NULL,
  entity_id   text        NOT NULL,
  before      jsonb,
  after       jsonb,
  ip          inet,
  created_at  timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX idx_audit_entity ON audit_log (entity, entity_id, created_at DESC);
CREATE INDEX idx_audit_actor ON audit_log (actor_id, created_at DESC);

-- append-only: block UPDATE and DELETE even for the table owner
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION audit_log_immutable() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  RAISE EXCEPTION 'audit_log is append-only';
END;
$$;
-- +goose StatementEnd
CREATE TRIGGER audit_log_no_change BEFORE UPDATE OR DELETE ON audit_log
  FOR EACH ROW EXECUTE FUNCTION audit_log_immutable();

CREATE TABLE settings (
  key         text PRIMARY KEY,
  value       jsonb       NOT NULL,
  updated_by  uuid        REFERENCES users(id),
  updated_at  timestamptz NOT NULL DEFAULT now()
);

-- +goose Down
DROP TABLE settings;
DROP TABLE audit_log;
DROP FUNCTION audit_log_immutable();
DROP TABLE notifications;
DROP TABLE newsletter_subscribers;
