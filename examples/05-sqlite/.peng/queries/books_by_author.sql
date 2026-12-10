-- description: List an author's books, oldest first
-- @slug  text  Author slug (e.g. ted-chiang)

SELECT
    b.title,
    b.published
FROM books b
JOIN authors a ON a.id = b.author_id
WHERE a.slug = @slug
ORDER BY b.published, b.title;
