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
