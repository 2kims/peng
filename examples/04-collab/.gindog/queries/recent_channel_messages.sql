-- description: Recent messages in a channel with author info
-- @org_slug      text  Organization slug
-- @channel_slug  text  Channel slug (e.g. general)
-- @limit         int   Max number of messages to return (e.g. 50)

SELECT
    m.id,
    u.email       AS author,
    m.body,
    m.created_at,
    m.edited_at,
    m.parent_id
FROM messages m
JOIN channels c      ON c.id = m.channel_id
JOIN organizations o ON o.id = c.org_id
JOIN users u         ON u.id = m.author_id
WHERE o.slug = @org_slug
  AND c.slug = @channel_slug
  AND m.parent_id IS NULL
ORDER BY m.created_at DESC
LIMIT @limit;
