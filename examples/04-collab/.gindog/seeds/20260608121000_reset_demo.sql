-- Seed: reset_demo
--
-- Wipes every row across the demo schema in dependency order so the
-- next `gindog seed apply demo_content --force` lands on a clean slate.
-- Use this between viz sessions when you want fresh data without
-- re-running every migration.

TRUNCATE TABLE
    audit_logs,
    api_tokens,
    message_reactions,
    messages,
    channel_members,
    channels,
    issue_attachments,
    issue_comments,
    issue_labels,
    issues,
    labels,
    project_members,
    projects,
    team_members,
    teams,
    org_members,
    users,
    organizations
RESTART IDENTITY CASCADE;
