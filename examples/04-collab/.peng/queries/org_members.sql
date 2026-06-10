-- description: List all members of an org with their role and join date
-- @org_slug  text  Organization slug (e.g. acme)

SELECT
    u.email,
    u.name,
    om.role,
    om.joined_at
FROM org_members om
JOIN organizations o ON o.id = om.org_id
JOIN users u         ON u.id = om.user_id
WHERE o.slug = @org_slug
ORDER BY om.role, u.email;
