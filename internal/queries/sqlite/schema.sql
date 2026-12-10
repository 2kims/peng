-- peng's bookkeeping tables for the SQLite dialect. Same columns as
-- internal/queries/postgres/schema.sql.
--
-- applied_at is TEXT holding a UTC timestamp in RFC 3339 form with
-- millisecond precision, e.g. '2026-12-10T09:30:00.123Z'. The DEFAULT
-- writes it (SQLite's strftime has no finer precision); the reader in
-- store.go also accepts other common SQLite timestamp spellings
-- ('2026-01-01 00:00:00+00:00', '2026-01-01 00:00:00', ...), and always
-- returns time.Time in UTC.
CREATE TABLE peng_migrations (
    version     TEXT PRIMARY KEY NOT NULL,
    name        TEXT NOT NULL,
    applied_at  TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    duration_ms INTEGER NOT NULL,
    checksum    TEXT NOT NULL DEFAULT ''
);

CREATE TABLE peng_seeds (
    version     TEXT PRIMARY KEY NOT NULL,
    name        TEXT NOT NULL,
    applied_at  TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    duration_ms INTEGER NOT NULL
);
