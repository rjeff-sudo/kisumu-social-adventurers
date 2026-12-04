-- +goose Up
INSERT INTO settings (key, value) VALUES
  ('member_cancellation_enabled', 'false'),
  ('carry_forward_enabled', 'false'),
  ('support_phone', '"254714434805"')
ON CONFLICT (key) DO NOTHING;

INSERT INTO terms_versions (version, published_at, body_hash)
VALUES (
  'v2.0',
  GREATEST(now(), COALESCE((SELECT MAX(published_at) + interval '1 second' FROM terms_versions), now())),
  'ksa-terms-v2.0-sha256-no-refunds'
)
ON CONFLICT (version) DO NOTHING;

-- +goose Down
DELETE FROM settings WHERE key IN (
  'member_cancellation_enabled',
  'carry_forward_enabled',
  'support_phone'
);
DELETE FROM terms_versions WHERE version = 'v2.0';
