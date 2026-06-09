-- description: Recent audit log entries for an org, optionally filtered by action
-- @org_slug  text  Organization slug
-- @action    text  Action filter (e.g. issue.created) or % for all

SELECT
    al.created_at,
    u.email      AS actor,
    al.action,
    al.target_type,
    al.target_id,
    al.metadata
FROM audit_logs al
JOIN organizations o ON o.id = al.org_id
LEFT JOIN users u    ON u.id = al.actor_id
WHERE o.slug     = @org_slug
  AND al.action LIKE @action
ORDER BY al.created_at DESC
LIMIT 100;
