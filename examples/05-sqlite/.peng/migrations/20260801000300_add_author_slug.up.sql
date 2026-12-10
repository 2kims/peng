-- peng:foreign_keys off
--
-- Migration: add_author_slug (up)
--
-- Adds authors.slug as NOT NULL UNIQUE. ALTER TABLE ... ADD COLUMN can
-- do neither, so this is SQLite's table rebuild: create the new shape,
-- copy the rows, drop the old table, rename.
--
-- The directive on the first line matters. With foreign keys on,
-- DROP TABLE authors would delete every author row first, and
-- ON DELETE CASCADE would take every book with it. peng runs this file
-- with foreign_keys=OFF, then checks PRAGMA foreign_key_check before
-- committing, so a rebuild that breaks a reference still fails.

CREATE TABLE authors_new (
    id   INTEGER PRIMARY KEY,
    name TEXT    NOT NULL,
    slug TEXT    NOT NULL UNIQUE
);

INSERT INTO authors_new (id, name, slug)
SELECT id, name, lower(replace(replace(name, '.', ''), ' ', '-')) FROM authors;

DROP TABLE authors;

ALTER TABLE authors_new RENAME TO authors;
