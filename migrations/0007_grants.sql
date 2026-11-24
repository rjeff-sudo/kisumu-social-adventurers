-- +goose Up
-- ksa_owner runs migrations. ksa_app is what the Go service connects as.
-- +goose StatementBegin
DO $$
BEGIN
  IF NOT EXISTS (SELECT FROM pg_catalog.pg_roles WHERE rolname = 'ksa_app') THEN
    CREATE ROLE ksa_app;
  END IF;
END
$$;
-- +goose StatementEnd

GRANT USAGE ON SCHEMA public TO ksa_app;
GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA public TO ksa_app;
GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA public TO ksa_app;

-- the app can never rewrite history
REVOKE UPDATE, DELETE, TRUNCATE ON audit_log FROM ksa_app;
REVOKE UPDATE, DELETE, TRUNCATE ON payment_events FROM ksa_app;
REVOKE UPDATE, DELETE, TRUNCATE ON mpesa_callbacks FROM ksa_app;
-- keep the retention job working: it runs as ksa_owner, not ksa_app

ALTER DEFAULT PRIVILEGES IN SCHEMA public
  GRANT SELECT, INSERT, UPDATE, DELETE ON TABLES TO ksa_app;
ALTER DEFAULT PRIVILEGES IN SCHEMA public
  GRANT USAGE, SELECT ON SEQUENCES TO ksa_app;

-- +goose Down
REVOKE ALL ON ALL TABLES IN SCHEMA public FROM ksa_app;
