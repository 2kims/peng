-- description: List open issues for a project with assignee and labels
-- @project_key  text  Project key (e.g. COLLAB)
-- @status       text  Issue status: open | in_progress | closed | wontfix

SELECT
    i.number,
    i.title,
    i.priority,
    i.status,
    u_author.email   AS author,
    u_assign.email   AS assignee,
    i.created_at
FROM issues i
JOIN projects p       ON p.id = i.project_id
JOIN users u_author   ON u_author.id = i.author_id
LEFT JOIN users u_assign ON u_assign.id = i.assignee_id
WHERE p.key    = @project_key
  AND i.status = @status
ORDER BY
    CASE i.priority
        WHEN 'urgent' THEN 1
        WHEN 'high'   THEN 2
        WHEN 'medium' THEN 3
        WHEN 'low'    THEN 4
    END,
    i.created_at DESC;
