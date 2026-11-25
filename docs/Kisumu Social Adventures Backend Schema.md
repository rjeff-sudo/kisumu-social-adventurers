# Kisumu Social Adventures: Backend Schema

Nov 23, 2026 · @jeff

## 1. Conventions and overview

The database is PostgreSQL. It has 22 tables in five groups. The SQL in sections 2 to 5 is meant to be copied into numbered `goose` migration files; section 6 holds the queries, concurrency rules, jobs and seed data. This version replaces the first sketch from the chat: it adds `staff`, refunds, payment reports, promo codes, albums, lodges, settings and the audit log that the other five documents need.

### 1.1 Conventions

| Topic | Rule |
| --- | --- |
| Names | Plural `snake_case` table names, singular column names, constraints named `<table>_<what>_chk` or `_key`, indexes `idx_<table>_<columns>` |
| Primary keys | `uuid` from `gen_random_uuid()` for business records; `bigserial` for high-volume logs (`mpesa_callbacks`, `payment_events`, `audit_log`, `notifications`, `rate_limit_events`) |
| Time | `timestamptz` everywhere, default `now()`, always UTC; the app converts to East Africa Time when showing |
| Money | `integer` whole Kenyan shillings, never `numeric` or `float`; columns end in `_kes` |
| Text values with a closed set | `text` plus a `CHECK` constraint, not a Postgres `enum`, so that adding a value is a simple migration |
| Email | `citext` (case-insensitive), stored lowercase by the app as well |
| Phone | Stored as `2547XXXXXXXX` or `2541XXXXXXXX`; a `CHECK` enforces the shape |
| Deletes | Business records are never hard-deleted: users are anonymised, bookings are cancelled. Gallery photos and drafts can be deleted. `ON DELETE CASCADE` only for pure children (sessions, tickets of a deleted booking cannot happen in practice) |
| Updated timestamps | A trigger keeps `updated_at` current on tables that have the column |
| Secrets | Tokens are stored as SHA-256 hashes (`bytea`); passwords as argon2id strings |
| Roles | `ksa_owner` owns the schema and runs migrations; `ksa_app` is what the program connects with, with only the table rights in section 5.5 |
| Migrations | `0001_extensions_and_helpers.sql` and so on, one concern per file, each with an `Up` and a `Down` |

### 1.2 Table inventory

| Group | Table | Holds |
| --- | --- | --- |
| Accounts | `users` | Members, door staff, admins |
|  | `sessions` | Login sessions by token hash |
|  | `auth_tokens` | Password reset and email verification tokens |
|  | `rate_limit_events` | Counters for login and form limits |
| Content | `events` | Events and trips with price, capacity and seats held |
|  | `event_staff` | Which door staff may scan which event |
|  | `lodges` | Lodge and campsite listings |
|  | `albums` | Photo albums, optionally linked to an event |
|  | `photos` | Photos in an album |
|  | `faqs` | Support FAQ entries |
|  | `promo_codes` | Discount codes |
| Booking | `bookings` | A member's request for seats, with status and hold |
|  | `tickets` | One per seat, with the QR code value |
| Payments | `payments` | One M-Pesa attempt |
|  | `payment_events` | Every status change of a payment |
|  | `mpesa_callbacks` | Raw callback bodies |
|  | `refunds` | Money owed back or already returned |
|  | `payment_issues` | Reports from the Support page |
| System | `newsletter_subscribers` | Opt-ins |
|  | `notifications` | The email and SMS outbox |
|  | `audit_log` | Append-only record of changes |
|  | `settings` | Admin-editable values |

The relationship diagram is at the end of this section.

### 1.3 Decisions that differ from the first sketch

- Tickets are one row per seat, not one per booking, so each seat has its own QR code.
- `bookings.status` gained `needs_refund`; `payments.status` gained `flagged`.
- A refund has its own table because the money moves later and by hand.
- Event gallery photos live in an album linked to the event, rather than in a second photo table.
- The Support page has only the payment-issue form. Photo removal and lodge enquiries use prefilled email or WhatsApp links, so no general contact-message table exists.
- The refund tiers and hold length live in `settings`, so the admin can change them without a deploy.

## 2. SQL: extensions, helpers and accounts

### 2.1 `0001_extensions_and_helpers.sql`

```sql
-- +goose Up
CREATE EXTENSION IF NOT EXISTS citext;
CREATE EXTENSION IF NOT EXISTS pgcrypto;

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION set_updated_at() RETURNS trigger AS $$
BEGIN
  NEW.updated_at = now();
  RETURN NEW;
END;
$$ LANGUAGE plpgsql;
-- +goose StatementEnd

-- +goose Down
DROP FUNCTION IF EXISTS set_updated_at();
```

In a `goose` file that holds a function body, wrap the function in `-- +goose StatementBegin` and `-- +goose StatementEnd` so the semicolons inside it are not split.

### 2.2 `0002_accounts.sql`

```sql
-- +goose Up
CREATE TABLE users (
  id                  uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  full_name           text        NOT NULL CHECK (char_length(full_name) BETWEEN 2 AND 80),
  email               citext      NOT NULL UNIQUE CHECK (char_length(email) <= 254),
  phone               text        UNIQUE CHECK (phone ~ '^254[17][0-9]{8}$'),
  password_hash       text        NOT NULL,
  role                text        NOT NULL DEFAULT 'member'
                                  CHECK (role IN ('member','staff','admin')),
  email_verified_at   timestamptz,
  terms_accepted_at   timestamptz NOT NULL,
  newsletter_opt_in   boolean     NOT NULL DEFAULT false,
  is_active           boolean     NOT NULL DEFAULT true,
  deletion_requested_at timestamptz,
  anonymised_at       timestamptz,
  last_login_at       timestamptz,
  created_at          timestamptz NOT NULL DEFAULT now(),
  updated_at          timestamptz NOT NULL DEFAULT now(),
  CONSTRAINT users_phone_required_chk
    CHECK (anonymised_at IS NOT NULL OR phone IS NOT NULL)
);
CREATE INDEX idx_users_role ON users (role) WHERE role <> 'member';
CREATE TRIGGER users_set_updated_at BEFORE UPDATE ON users
  FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE sessions (
  id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  user_id      uuid        NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  token_hash   bytea       NOT NULL UNIQUE,      -- SHA-256 of the cookie token
  user_agent   text,
  ip           inet,
  created_at   timestamptz NOT NULL DEFAULT now(),
  last_seen_at timestamptz NOT NULL DEFAULT now(),
  expires_at   timestamptz NOT NULL,             -- absolute limit
  revoked_at   timestamptz
);
CREATE INDEX idx_sessions_user ON sessions (user_id) WHERE revoked_at IS NULL;
CREATE INDEX idx_sessions_expires ON sessions (expires_at);

CREATE TABLE auth_tokens (
  id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  user_id    uuid        NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  purpose    text        NOT NULL CHECK (purpose IN ('password_reset','email_verify')),
  token_hash bytea       NOT NULL UNIQUE,
  expires_at timestamptz NOT NULL,
  used_at    timestamptz,
  created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX idx_auth_tokens_user ON auth_tokens (user_id, purpose);

CREATE TABLE rate_limit_events (
  id         bigserial PRIMARY KEY,
  bucket     text        NOT NULL,   -- e.g. 'login_account', 'login_ip', 'register_ip'
  key        text        NOT NULL,   -- the account email hash or the IP
  created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX idx_rate_limit_lookup ON rate_limit_events (bucket, key, created_at DESC);

-- +goose Down
DROP TABLE rate_limit_events;
DROP TABLE auth_tokens;
DROP TABLE sessions;
DROP TABLE users;
```

### 2.3 Notes on accounts

- The phone pattern accepts `2547` and `2541` numbers with 8 more digits, the 12-digit shape Daraja expects. It does not check the network; that is left to Daraja's answer.
- `phone` is nullable only so that an anonymised user can release the number; the check constraint stops any active user from having none.
- Anonymising a user sets `full_name` to "Deleted member", `email` to `deleted-<id>@invalid.example`, `phone` to `NULL`, `password_hash` to a random unusable value, `is_active` to false and `anonymised_at` to now. Bookings and payments keep pointing at the row, so the money records stay intact.
- `sessions.last_seen_at` is updated at most once a minute so reads do not become writes on every request. The idle rule (30 days for members, 12 hours for admin and staff) is checked against it in Go.
- `rate_limit_events` can be replaced by an in-memory counter while there is one server process; the table is there so limits survive a restart and so two processes would agree. Rows older than a day are deleted by the cleanup job.

## 3. SQL: events, lodges, gallery, FAQ and promo codes

### 3.1 `0003_content.sql`

```sql
-- +goose Up
CREATE TABLE events (
  id                uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  slug              text        NOT NULL UNIQUE
                                CHECK (slug ~ '^[a-z0-9]+(-[a-z0-9]+)*$'),
  title             text        NOT NULL CHECK (char_length(title) BETWEEN 3 AND 120),
  category          text        NOT NULL
                                CHECK (category IN ('social','adventure','safari','clubbing')),
  is_trip           boolean     NOT NULL DEFAULT false,
  is_adult_only     boolean     NOT NULL DEFAULT false,
  description       text        NOT NULL DEFAULT '',
  included          text[]      NOT NULL DEFAULT '{}',
  to_bring          text[]      NOT NULL DEFAULT '{}',
  location_name     text        NOT NULL,
  meeting_point     text        NOT NULL DEFAULT '',
  latitude          numeric(9,6),
  longitude         numeric(9,6),
  starts_at         timestamptz NOT NULL,
  ends_at           timestamptz,
  booking_closes_at timestamptz,
  price_kes         integer     NOT NULL CHECK (price_kes >= 0),
  capacity          integer     NOT NULL CHECK (capacity > 0),
  seats_held        integer     NOT NULL DEFAULT 0,   -- confirmed seats plus seats on hold
  status            text        NOT NULL DEFAULT 'draft'
                                CHECK (status IN ('draft','published','cancelled','completed')),
  cancel_reason     text,
  published_at      timestamptz,
  cover_key         text,                              -- photo file key, see photos.file_key
  cover_alt         text        NOT NULL DEFAULT '',
  cover_focal_x     smallint    NOT NULL DEFAULT 50 CHECK (cover_focal_x BETWEEN 0 AND 100),
  cover_focal_y     smallint    NOT NULL DEFAULT 50 CHECK (cover_focal_y BETWEEN 0 AND 100),
  refund_policy     jsonb,                             -- NULL means use settings.refund_tiers
  created_by        uuid        REFERENCES users(id),
  created_at        timestamptz NOT NULL DEFAULT now(),
  updated_at        timestamptz NOT NULL DEFAULT now(),
  CONSTRAINT events_seats_chk   CHECK (seats_held BETWEEN 0 AND capacity),
  CONSTRAINT events_ends_chk    CHECK (ends_at IS NULL OR ends_at > starts_at),
  CONSTRAINT events_closes_chk  CHECK (booking_closes_at IS NULL OR booking_closes_at <= starts_at),
  CONSTRAINT events_cancel_chk  CHECK (status <> 'cancelled' OR cancel_reason IS NOT NULL)
);
CREATE INDEX idx_events_status_starts ON events (status, starts_at);
CREATE INDEX idx_events_category ON events (category) WHERE status = 'published';
CREATE TRIGGER events_set_updated_at BEFORE UPDATE ON events
  FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE event_staff (
  event_id    uuid NOT NULL REFERENCES events(id) ON DELETE CASCADE,
  user_id     uuid NOT NULL REFERENCES users(id)  ON DELETE CASCADE,
  assigned_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (event_id, user_id)
);
CREATE INDEX idx_event_staff_user ON event_staff (user_id);

CREATE TABLE lodges (
  id             uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  slug           text        NOT NULL UNIQUE CHECK (slug ~ '^[a-z0-9]+(-[a-z0-9]+)*$'),
  name           text        NOT NULL,
  location       text        NOT NULL,
  description    text        NOT NULL DEFAULT '',
  amenities      text[]      NOT NULL DEFAULT '{}',
  price_from_kes integer     CHECK (price_from_kes IS NULL OR price_from_kes >= 0),
  image_key      text,
  image_alt      text        NOT NULL DEFAULT '',
  focal_x        smallint    NOT NULL DEFAULT 50 CHECK (focal_x BETWEEN 0 AND 100),
  focal_y        smallint    NOT NULL DEFAULT 50 CHECK (focal_y BETWEEN 0 AND 100),
  is_featured    boolean     NOT NULL DEFAULT false,
  is_active      boolean     NOT NULL DEFAULT true,
  sort_order     integer     NOT NULL DEFAULT 0,
  created_at     timestamptz NOT NULL DEFAULT now(),
  updated_at     timestamptz NOT NULL DEFAULT now()
);
CREATE TRIGGER lodges_set_updated_at BEFORE UPDATE ON lodges
  FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE albums (
  id             uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  slug           text        NOT NULL UNIQUE CHECK (slug ~ '^[a-z0-9]+(-[a-z0-9]+)*$'),
  title          text        NOT NULL,
  album_date     date        NOT NULL,
  event_id       uuid        REFERENCES events(id) ON DELETE SET NULL,
  cover_photo_id uuid,       -- foreign key added below
  is_published   boolean     NOT NULL DEFAULT true,
  created_at     timestamptz NOT NULL DEFAULT now(),
  updated_at     timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX idx_albums_date ON albums (album_date DESC) WHERE is_published;
CREATE INDEX idx_albums_event ON albums (event_id);
CREATE TRIGGER albums_set_updated_at BEFORE UPDATE ON albums
  FOR EACH ROW EXECUTE FUNCTION set_updated_at();

CREATE TABLE photos (
  id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  album_id    uuid        NOT NULL REFERENCES albums(id) ON DELETE CASCADE,
  file_key    text        NOT NULL UNIQUE,   -- files are <key>_400.jpg, _800.jpg, _1600.jpg
  width       integer     NOT NULL CHECK (width > 0),
  height      integer     NOT NULL CHECK (height > 0),
  alt_text    text        NOT NULL DEFAULT '',
  focal_x     smallint    NOT NULL DEFAULT 50 CHECK (focal_x BETWEEN 0 AND 100),
  focal_y     smallint    NOT NULL DEFAULT 50 CHECK (focal_y BETWEEN 0 AND 100),
  sort_order  integer     NOT NULL DEFAULT 0,
  is_hidden   boolean     NOT NULL DEFAULT false,
  uploaded_by uuid        REFERENCES users(id),
  created_at  timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX idx_photos_album ON photos (album_id, sort_order) WHERE NOT is_hidden;

ALTER TABLE albums
  ADD CONSTRAINT albums_cover_fk FOREIGN KEY (cover_photo_id)
  REFERENCES photos(id) ON DELETE SET NULL;

CREATE TABLE faqs (
  id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  question     text    NOT NULL,
  answer       text    NOT NULL,
  sort_order   integer NOT NULL DEFAULT 0,
  is_published boolean NOT NULL DEFAULT true,
  updated_at   timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE promo_codes (
  id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  code       citext      NOT NULL UNIQUE CHECK (code ~ '^[A-Za-z0-9]{3,20}$'),
  kind       text        NOT NULL CHECK (kind IN ('percent','fixed')),
  value      integer     NOT NULL CHECK (value > 0),
  event_id   uuid        REFERENCES events(id) ON DELETE CASCADE,  -- NULL means any event
  valid_from timestamptz,
  valid_to   timestamptz,
  max_uses   integer     CHECK (max_uses IS NULL OR max_uses > 0),
  used_count integer     NOT NULL DEFAULT 0 CHECK (used_count >= 0),
  is_active  boolean     NOT NULL DEFAULT true,
  note       text,
  created_by uuid        REFERENCES users(id),
  created_at timestamptz NOT NULL DEFAULT now(),
  CONSTRAINT promo_percent_chk CHECK (kind <> 'percent' OR value <= 100),
  CONSTRAINT promo_window_chk  CHECK (valid_from IS NULL OR valid_to IS NULL OR valid_to > valid_from),
  CONSTRAINT promo_uses_chk    CHECK (max_uses IS NULL OR used_count <= max_uses)
);

-- +goose Down
ALTER TABLE albums DROP CONSTRAINT albums_cover_fk;
DROP TABLE promo_codes, faqs, photos, albums, lodges, event_staff, events;
```

### 3.2 Notes on content tables

- `events.seats_held` and its check constraint are the overbooking guard. Because the constraint says `seats_held <= capacity`, lowering capacity below the seats already held fails in the database as well as in the admin form.
- `is_trip` marks events that appear in the Trips section of the Trips and Lodges page; `is_adult_only` drives the 18+ badge and the booking checkbox.
- `status = 'completed'` is set by the daily cleanup job for events whose start has passed. Pages decide upcoming or past from `starts_at`, never from `status`, so a late job run cannot show a past event as bookable.
- `refund_policy` is optional JSON in the same shape as `settings.refund_tiers`; an event with `NULL` uses the global tiers.
- Prices are copied into bookings, so editing `price_kes` never changes an old booking.
- Photo files are not stored in the database. `file_key` is a random string; the processed files are `<key>_400.jpg`, `<key>_800.jpg` and `<key>_1600.jpg` in the uploads folder. `events.cover_key` and `lodges.image_key` use the same naming.
- `promo_codes.used_count` is increased in the same transaction that creates a booking using it, with the guard in section 6.2, and decreased if that booking expires or is cancelled before payment.

## 4. SQL: bookings, tickets, payments, refunds and payment reports

### 4.1 `0004_bookings_and_tickets.sql`

```sql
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
```

### 4.2 `0005_payments.sql`

```sql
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
```

### 4.3 Notes on bookings and payments

- `bookings_total_chk` makes the database refuse any booking whose total is not seats times unit price minus discount, so a bug in Go cannot store a wrong total.
- The unique index `bookings_one_pending_per_user_event` lets a member hold an event only once at a time (PRD BKG-6). A second attempt finds the existing booking and reuses it.
- `payments_one_live_per_booking` allows only one `initiated` or `pending` payment per booking. The database, not the code, stops a double STK prompt.
- `payments.mpesa_receipt` is unique across the whole table. A receipt can be attached to one payment only, which also stops one real payment confirming two bookings. Safaricom receipt codes are 10 characters, which `payment_issues` checks; the callback path stores whatever Safaricom sends.
- `payments_success_chk` means a payment cannot be marked `succeeded` without a receipt number.
- `mpesa_callbacks.payload` keeps the exact body received. It is the evidence in a dispute and is trimmed to key fields after a year (section 6.6).
- `refunds.kind = 'voucher'` covers the "voucher" tier in PRD 5.2: the admin creates a promo code for that value and stores its ID in `voucher_promo_id`.
- The reference alphabet `[A-HJ-NP-Z2-9]` leaves out `0`, `1`, `I` and `O`, so references can be read aloud and typed without confusion. The app generates six characters from `crypto/rand` and retries on a unique violation.

## 5. SQL: newsletter, notifications, audit log, settings, indexes and grants

### 5.1 `0006_support_tables.sql`

```sql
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
CREATE FUNCTION audit_log_immutable() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  RAISE EXCEPTION 'audit_log is append-only';
END;
$$;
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
```

The `audit_log_immutable` function body contains semicolons, so in the real file it is wrapped in `-- +goose StatementBegin` and `-- +goose StatementEnd`, the same as the helpers in 0001.

### 5.2 Settings keys

| Key | Value | Used for |
| --- | --- | --- |
| `hold_minutes` | `10` | How long a pending booking holds seats |
| `max_seats_per_booking` | `5` | Upper limit shown on the booking form (database allows 20) |
| `low_seats` | `{"count":5,"percent":20}` | When the "Few seats left" label appears |
| `refund_tiers` | `[{"min_hours":168,"percent":100,"kind":"cash"},{"min_hours":48,"percent":50,"kind":"cash"},{"min_hours":0,"percent":50,"kind":"voucher"}]` | Refund tier table from PRD 5.2 (hours before the event start) |
| `contact` | `{"email":"","whatsapp":"","phone":""}` | Support and footer links. Left empty until the client gives them |
| `payment_support_hours` | `""` | Text shown on the payment help page |
| `launch_mode` | `"sandbox"` or `"live"` | Shows a banner on the site while in sandbox |

The tier values above are the figures in the PRD. If the client changes them (open question), only this row changes, not the code.

### 5.3 Index review

Every index is created next to its table in sections 2 to 5. The ones that matter for speed on the pages members use:

| Page or job | Index it relies on |
| --- | --- |
| My bookings | `idx_bookings_user` |
| Seat count and sales per event (admin) | `idx_bookings_event_status` |
| Hold expiry worker | `idx_bookings_hold_expiry` |
| Payment reconciliation worker | `idx_payments_pending_age` |
| Callback lookup | unique `checkout_request_id` on payments |
| Check-in scan | unique `tickets.code` |
| Admin attention queue | `idx_payments_flagged`, `idx_bookings_needs_attention`, `idx_payment_issues_status` |
| Outbox sender | `idx_notifications_due` |

The site is small, so there are no extra indexes beyond these. More are added only after `EXPLAIN ANALYZE` shows a slow query.

### 5.4 `0007_grants.sql`

```sql
-- +goose Up
-- ksa_owner runs migrations. ksa_app is what the Go service connects as.
GRANT USAGE ON SCHEMA public TO ksa_app;
GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA public TO ksa_app;
GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA public TO ksa_app;

-- the app can never rewrite history
REVOKE UPDATE, DELETE, TRUNCATE ON audit_log FROM ksa_app;
REVOKE UPDATE, DELETE, TRUNCATE ON payment_events FROM ksa_app;
REVOKE UPDATE, DELETE, TRUNCATE ON mpesa_callbacks FROM ksa_app;
-- keep the retention job working: it runs as ksa_owner, not ksa_app

ALTER DEFAULT PRIVILEGES FOR ROLE ksa_owner IN SCHEMA public
  GRANT SELECT, INSERT, UPDATE, DELETE ON TABLES TO ksa_app;
ALTER DEFAULT PRIVILEGES FOR ROLE ksa_owner IN SCHEMA public
  GRANT USAGE, SELECT ON SEQUENCES TO ksa_app;

-- +goose Down
REVOKE ALL ON ALL TABLES IN SCHEMA public FROM ksa_app;
```

Two things to note. First, the default-privileges lines mean future tables are usable by the app without a new grant, but the three REVOKE lines must be repeated if a table is ever recreated. Second, `payment_events` and `mpesa_callbacks` are insert-only for the app, so a bug or an attacker with app credentials cannot erase payment evidence.

## 6. Key queries, concurrency, jobs, migrations, seed data, retention and sqlc

### 6.1 Atomic seat hold

The booking handler runs this inside one transaction. If it returns no row, the event is sold out, closed or past, and nothing is written.

```sql
-- name: HoldSeats :one
UPDATE events
   SET seats_held = seats_held + $2
 WHERE id = $1
   AND status = 'published'
   AND starts_at > now()
   AND seats_held + $2 <= capacity
RETURNING id, price_kes, capacity, seats_held;
```

Because the `UPDATE` takes a row lock, two members racing for the last seat are serialised by PostgreSQL: the second one sees the new `seats_held` and gets no row. The `CHECK (seats_held <= capacity)` on `events` is the second line of defence.

The booking row is then inserted in the same transaction with `expires_at = now() + hold_minutes`.

### 6.2 Promo code use

```sql
-- name: UsePromo :one
UPDATE promo_codes
   SET used_count = used_count + 1
 WHERE id = $1
   AND active
   AND (starts_at IS NULL OR starts_at <= now())
   AND (ends_at   IS NULL OR ends_at   >  now())
   AND (max_uses IS NULL OR used_count < max_uses)
RETURNING id, kind, value;
```

It runs in the same transaction as the seat hold. If the booking later expires or is cancelled, `ReleasePromo` subtracts one (never below zero) in the same transaction as the seat release.

### 6.3 Confirming a payment

One transaction, called from the callback handler and from the reconciliation worker. Both paths use the same Go function, so the rules cannot drift apart.

1. Lock the payment: `SELECT ... FROM payments WHERE checkout_request_id = $1 FOR UPDATE`.
2. If its status is already `succeeded`, record the callback as `duplicate` and stop. This makes repeated callbacks harmless.
3. If the callback amount differs from `payments.amount_kes`, set the payment to `flagged` with reason `amount_mismatch`, log a `payment_events` row, and stop. No tickets are issued.
4. Lock the booking: `SELECT ... FROM bookings WHERE id = $1 FOR UPDATE`.
5. If the booking is `pending_payment`: set `confirmed`, `confirmed_at = now()`, then insert one ticket per seat (`generate_series(1, seats)`) with fresh random codes.
6. If the booking is `expired` or `cancelled` (the member paid after the hold lapsed): try the seat hold again. If seats are free, confirm as in step 5 and keep the seats. If not, set the booking to `needs_refund`, set `refund_due_kes` to the full amount, and insert a `due` refund row.
7. Set the payment to `succeeded` with receipt, `transaction_at` and `completed_at`; insert a `payment_events` row; queue a `booking_confirmed` notification (the `dedupe_key` stops duplicates).

A failed or cancelled callback only sets the payment status, writes the event row, and leaves the booking in `pending_payment` so the member can retry until the hold expires.

```sql
-- name: CreateTicketsForBooking :exec
INSERT INTO tickets (booking_id, seat_no, code)
SELECT $1, n, $2::text[] [n]
  FROM generate_series(1, $3::int) AS n;
```

The Go code generates the array of codes (`KSA1:` plus 24 random bytes in base64url form) and passes it in. The `KSA1:` prefix is stored as part of the code, so the check-in screen can reject a QR that is not from this system before it touches the database.

### 6.4 Hold expiry

A worker runs every minute.

```sql
-- name: ExpireHeldBookings :many
WITH due AS (
  SELECT id, event_id, seats, promo_code_id
    FROM bookings
   WHERE status = 'pending_payment' AND expires_at < now()
   ORDER BY expires_at
   LIMIT 100
   FOR UPDATE SKIP LOCKED
), upd AS (
  UPDATE bookings b SET status = 'expired'
    FROM due WHERE b.id = due.id
  RETURNING b.id, due.event_id, due.seats, due.promo_code_id
)
SELECT * FROM upd;
```

For each row returned, the same transaction subtracts the seats from `events.seats_held` and releases the promo use. A booking that still has a payment in `pending` is skipped by an extra `NOT EXISTS (SELECT 1 FROM payments p WHERE p.booking_id = bookings.id AND p.status IN ('initiated','pending'))` condition, because the member may be entering a PIN right now. That payment is given up by the reconciliation worker first (6.5), and the booking expires on the next run.

### 6.5 Payment reconciliation

A worker runs every 30 seconds. It finds payments still `pending` after 60 seconds:

```sql
-- name: PaymentsToQuery :many
SELECT id, checkout_request_id
  FROM payments
 WHERE status = 'pending'
   AND created_at < now() - interval '60 seconds'
   AND (last_queried_at IS NULL OR last_queried_at < now() - interval '30 seconds')
   AND query_attempts < 10
 ORDER BY created_at
 LIMIT 20
 FOR UPDATE SKIP LOCKED;
```

For each one it calls Daraja STK Query. A definite answer is passed to the function in 6.3. An answer saying the request is still being processed only updates `last_queried_at` and `query_attempts`. After 10 tries, or 15 minutes since creation, the payment is set to `timeout`, which frees the booking to be retried or to expire.

### 6.6 Check-in

```sql
-- name: CheckInTicket :one
UPDATE tickets t
   SET checked_in_at = now(), checked_in_by = $2
  FROM bookings b, events e
 WHERE t.code = $1
   AND t.voided_at IS NULL
   AND t.checked_in_at IS NULL
   AND b.id = t.booking_id AND b.status = 'confirmed'
   AND e.id = b.event_id
   AND (e.id IN (SELECT event_id FROM event_staff WHERE user_id = $2) OR $3::bool)  -- $3 = caller is admin
RETURNING t.id, t.seat_no, b.reference, b.event_id;
```

If no row comes back, a second query (`LookupTicketStatus`) finds out why, so the scanner can say "already used at 18:42", "cancelled", "wrong event" or "not a valid ticket". Two people scanning the same code at the same moment cannot both succeed, because the `checked_in_at IS NULL` condition is evaluated under the row lock.

### 6.7 Background jobs

All jobs are goroutines inside the one service, started in `main`. Each takes a Postgres advisory lock (`pg_try_advisory_lock`) so that a second copy of the service during a deploy does not run the same job twice.

| Job | Every | What it does |
| --- | --- | --- |
| Hold expiry | 1 min | Query 6.4 |
| Payment reconciliation | 30 s | Query 6.5 |
| Notification sender | 10 s | Sends due rows from `notifications`, retries with growing delay, marks `dead` after 8 tries |
| Session cleanup | 1 hour | Deletes expired sessions and used or expired `auth_tokens` |
| Rate-limit cleanup | 1 hour | Deletes `rate_limit_events` older than 24 hours |
| Past-event closer | 1 hour | Sets `published` events whose end time has passed to `completed` |
| Retention | Daily 03:00 EAT | Section 6.9 |
| Database backup | Daily 02:00 EAT | `pg_dump` to a file, encrypted, copied off the server (see the technical doc) |

### 6.8 Seed data

The seed migration `0008_seed.sql` contains only what the site needs to start. No fake events, bookings or members go into it.

```sql
-- +goose Up
INSERT INTO settings (key, value) VALUES
 ('hold_minutes',          '10'),
 ('max_seats_per_booking', '5'),
 ('low_seats',             '{"count":5,"percent":20}'),
 ('refund_tiers',          '[{"min_hours":168,"percent":100,"kind":"cash"},{"min_hours":48,"percent":50,"kind":"cash"},{"min_hours":0,"percent":50,"kind":"voucher"}]'),
 ('contact',               '{"email":"","whatsapp":"","phone":""}'),
 ('payment_support_hours', '""'),
 ('launch_mode',           '"sandbox"');

INSERT INTO faqs (question, answer, sort_order, published) VALUES
 ('How do I pay for an event?', 'Pay with M-Pesa. After you choose seats you get a prompt on your phone. Enter your M-Pesa PIN to confirm.', 10, true),
 ('How long are my seats held?', 'Seats are held for 10 minutes while you pay. After that they go back on sale.', 20, true),
 ('Where is my ticket?', 'Open My bookings after paying. Each seat has its own QR code. Show it at the entrance.', 30, true),
 ('Can I get a refund?', 'Refunds follow the policy on the Refunds page. The amount depends on how long before the event you cancel.', 40, true),
 ('I paid but have no ticket. What now?', 'Use Report a payment problem and give your M-Pesa code. We check it and get back to you.', 50, true);
```

The FAQ wording is placeholder text for the client to edit in the admin dashboard. It must be reviewed before launch.

The first admin is not in a migration because a migration would contain a password. A command-line tool creates it:

```
ksa admin create --email owner@example.com
```

It asks for the password in the terminal (no echo), hashes it with argon2id, inserts the user with role `admin` and a verified email, and writes an `audit_log` row. It refuses to run if an admin already exists, unless `--force` is given. The password never appears in shell history, a file or a log.

### 6.9 Retention

The Kenya Data Protection Act expects personal data to be kept only as long as needed. The retention job, running as `ksa_owner`, does the following. The periods below are proposals that the client must confirm (open question).

| Data | Kept for | Then |
| --- | --- | --- |
| `mpesa_callbacks.payload` | 12 months | Payload replaced by a small JSON with only receipt, amount, result code and time |
| `rate_limit_events` | 24 hours | Deleted |
| Expired sessions and tokens | Deleted when expired | Deleted |
| `payment_issues` ip and user\_agent | 6 months | Set to NULL |
| Booking, payment, ticket and refund rows | 7 years | Kept for accounts and tax. Never deleted by the job |
| `audit_log` | 7 years | Kept |
| User accounts the member deletes | On request | Personal fields anonymised (see 6.10) |
| Unsubscribed newsletter emails | 30 days after unsubscribing | Deleted |

### 6.10 Account deletion

A member who asks to delete their account cannot simply have the `users` row removed, because bookings and payments refer to it and must be kept for accounts. Instead the job anonymises it:

- `email` becomes `deleted-<id>@invalid`, `name` becomes `Deleted member`, `phone` becomes NULL, `password_hash` is set to an unusable value.
- All sessions and auth tokens for that user are deleted.
- The row stays so that old bookings still point to something valid.

If the member has a future confirmed booking, the request is refused until it is cancelled or the event is over.

### 6.11 Migrations: how they are run

- Files live in `db/migrations`, numbered `0001` and up, one concern per file.
- `goose up` runs as `ksa_owner`, started by the deploy script before the new service version is switched in.
- A migration is never edited after it has run on production. A fix is a new file.
- Every migration has a `Down` section. It is used on the laptop and staging. On production, going back is done by restoring the backup taken just before the deploy, not by running `Down`.
- Changes are made in two steps when data is in use: first add the column as nullable and deploy code that fills it, then in a later migration make it `NOT NULL`.
- Staging never receives a copy of production data.

### 6.12 sqlc notes

- `sqlc.yaml` points at `db/migrations` for the schema and `db/queries/*.sql` for the queries, with engine `postgresql` and the `pgx/v5` driver.
- Overrides: `uuid` maps to `github.com/google/uuid.UUID`, `timestamptz` to `time.Time`, `citext` to `string`, `jsonb` to `json.RawMessage`.
- Query files are split by area: `events.sql`, `bookings.sql`, `payments.sql`, `tickets.sql`, `admin.sql`, `auth.sql`, `jobs.sql`.
- Money is always `int32` (whole shillings). There are no floats anywhere near money.
- `sqlc generate` and `sqlc vet` run in CI. A change to a query that does not match the schema fails the build.
- Anything that must lock rows (6.1 to 6.6) is written as a named query and called inside a `pgx.Tx`; no handler builds SQL strings.

---

## 7. Migration 0009: Instalments, Credits, Countdown & Versioned Terms (Implemented)

### 7.1 Schema Changes

#### 1. Events Table Updates
```sql
ALTER TABLE events
  ADD COLUMN allow_instalments boolean NOT NULL DEFAULT false,
  ADD COLUMN balance_due_at timestamptz NULL,
  ADD COLUMN show_countdown boolean NOT NULL DEFAULT true;
```

#### 2. Bookings Table Updates
```sql
-- Status domain expanded to include 'reserved' and 'forfeited'
ALTER TABLE bookings DROP CONSTRAINT IF EXISTS bookings_status_check;
ALTER TABLE bookings ADD CONSTRAINT bookings_status_check
  CHECK (status IN ('pending_payment', 'reserved', 'confirmed', 'cancelled', 'forfeited', 'expired', 'refunded', 'needs_refund'));

-- Add instalment plan tracking, paid KES amount, balance deadline, and versioned terms acceptance
ALTER TABLE bookings
  ADD COLUMN plan text NOT NULL DEFAULT 'full' CHECK (plan IN ('full', 'instalment')),
  ADD COLUMN paid_kes integer NOT NULL DEFAULT 0 CHECK (paid_kes >= 0 AND paid_kes <= total_kes),
  ADD COLUMN balance_due_at timestamptz NULL,
  ADD COLUMN terms_version text REFERENCES terms_versions(version),
  ADD COLUMN terms_accepted_at timestamptz NULL;
```

#### 3. Users Table Updates
```sql
ALTER TABLE users
  ADD COLUMN terms_version text REFERENCES terms_versions(version),
  ADD COLUMN terms_accepted_at timestamptz NOT NULL DEFAULT now();
```

#### 4. Credits & Credit Uses Ledger Tables
```sql
CREATE TABLE credits (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  user_id uuid NOT NULL REFERENCES users(id) ON DELETE RESTRICT,
  source_booking_id uuid REFERENCES bookings(id) ON DELETE SET NULL,
  amount_kes integer NOT NULL CHECK (amount_kes > 0),
  remaining_kes integer NOT NULL CHECK (remaining_kes >= 0 AND remaining_kes <= amount_kes),
  status text NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'used', 'expired', 'void')),
  expires_at timestamptz NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX idx_credits_user_active ON credits(user_id, expires_at) WHERE status = 'active';

CREATE TABLE credit_uses (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  credit_id uuid NOT NULL REFERENCES credits(id) ON DELETE RESTRICT,
  booking_id uuid NOT NULL REFERENCES bookings(id) ON DELETE CASCADE,
  amount_kes integer NOT NULL CHECK (amount_kes > 0),
  created_at timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX idx_credit_uses_booking ON credit_uses(booking_id);
```

#### 5. Terms Versions Table
```sql
CREATE TABLE terms_versions (
  version text PRIMARY KEY,
  content_markdown text NOT NULL,
  published_at timestamptz NOT NULL DEFAULT now(),
  created_by uuid REFERENCES users(id)
);
```

### 7.2 Database Invariants & Concurrency Guards
1. **Paid Amount Invariant**:
   `paid_kes = SUM(payments.amount_kes FILTER (WHERE status = 'succeeded'))`
   Enforced in `ProcessPaymentResult` transaction and audited by scheduled check:
   ```sql
   SELECT b.id, b.reference, b.status, b.paid_kes,
          COALESCE(SUM(p.amount_kes) FILTER (WHERE p.status = 'succeeded'), 0)::integer AS expected_paid_kes
     FROM bookings b
     LEFT JOIN payments p ON p.booking_id = b.id
    WHERE b.status IN ('reserved', 'confirmed')
    GROUP BY b.id
   HAVING b.paid_kes <> COALESCE(SUM(p.amount_kes) FILTER (WHERE p.status = 'succeeded'), 0);
   ```
2. **Partial Unique Index on Live Payments**:
   ```sql
   CREATE UNIQUE INDEX payments_one_live_per_booking
       ON payments (booking_id)
    WHERE status IN ('initiated', 'pending');
   ```
   Prevents concurrent double-taps on STK push initiation.
3. **Check-In Ticket Predicate**:
   ```sql
   UPDATE tickets t
      SET checked_in_at = now(), checked_in_by = $2
     FROM bookings b, events e
    WHERE t.code = $1
      AND t.voided_at IS NULL
      AND t.checked_in_at IS NULL
      AND b.id = t.booking_id AND b.status = 'confirmed'
      AND e.id = b.event_id;
   ```
   Strictly prevents check-in on tickets belonging to non-confirmed (`reserved`, `cancelled`, `forfeited`) bookings.
