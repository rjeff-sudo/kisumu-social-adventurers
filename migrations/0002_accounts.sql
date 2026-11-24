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
