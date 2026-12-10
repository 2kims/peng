-- peng:foreign_keys off
--
-- Migration: add_author_slug (down)
--
-- The reverse rebuild: drop the slug column (and its UNIQUE index) by
-- copying back into the original shape.

CREATE TABLE authors_old (
    id   INTEGER PRIMARY KEY,
    name TEXT    NOT NULL
);

INSERT INTO authors_old (id, name) SELECT id, name FROM authors;

DROP TABLE authors;

ALTER TABLE authors_old RENAME TO authors;
