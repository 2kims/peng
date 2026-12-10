-- Queries used by the books seed. Edit, then run `peng generate`
-- to regenerate query.sql.go in this package.

-- name: GetAuthorBySlug :one
SELECT id, name, slug FROM authors WHERE slug = ?;

-- name: CreateBook :one
INSERT INTO books (author_id, title, published)
VALUES (?, ?, ?)
RETURNING *;
