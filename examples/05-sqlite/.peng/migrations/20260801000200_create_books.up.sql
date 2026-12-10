-- Migration: create_books (up)
--
-- Deleting an author deletes their books. peng opens every SQLite
-- connection with foreign keys on, so the cascade actually fires.

CREATE TABLE books (
    id         INTEGER PRIMARY KEY,
    author_id  INTEGER NOT NULL REFERENCES authors (id) ON DELETE CASCADE,
    title      TEXT    NOT NULL,
    published  INTEGER
);

CREATE INDEX books_author_id_idx ON books (author_id);
