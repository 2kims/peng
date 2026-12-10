-- Migration: create_books (down)

DROP INDEX books_author_id_idx;
DROP TABLE books;
