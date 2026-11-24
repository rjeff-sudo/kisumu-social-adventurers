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
