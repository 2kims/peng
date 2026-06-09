-- description: Open issues assigned to a user across all projects
-- @user_email  text  User email address

SELECT
    p.key        AS project,
    i.number,
    i.title,
    i.status,
    i.priority,
    i.created_at
FROM issues i
JOIN projects p ON p.id = i.project_id
JOIN users u    ON u.id = i.assignee_id
WHERE u.email  = @user_email
  AND i.status NOT IN ('closed', 'wontfix')
ORDER BY
    CASE i.priority
        WHEN 'urgent' THEN 1
        WHEN 'high'   THEN 2
        WHEN 'medium' THEN 3
        WHEN 'low'    THEN 4
    END,
    i.created_at DESC;
