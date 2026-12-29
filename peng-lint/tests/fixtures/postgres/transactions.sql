BEGIN;
SET LOCAL lock_timeout = '2s';
SET LOCAL statement_timeout = '30s';
CREATE INDEX CONCURRENTLY users_email_idx ON users (email);
CREATE TABLE IF NOT EXISTS events (id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, at timestamptz NOT NULL, body text);
COMMIT;
BEGIN;
ALTER TABLE events ADD COLUMN kind text;
