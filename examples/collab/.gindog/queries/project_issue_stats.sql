-- description: Issue counts by status and priority for a project
-- @project_key  text  Project key (e.g. COLLAB)

SELECT
    i.status,
    i.priority,
    COUNT(*) AS count
FROM issues i
JOIN projects p ON p.id = i.project_id
WHERE p.key = @project_key
GROUP BY i.status, i.priority
ORDER BY i.status, i.priority;
