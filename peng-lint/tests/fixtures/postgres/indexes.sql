CREATE INDEX users_email_idx ON users (email);
CREATE UNIQUE INDEX CONCURRENTLY users_ref_idx ON users (ref);
DROP INDEX users_old_idx;
DROP INDEX CONCURRENTLY IF EXISTS users_older_idx;
