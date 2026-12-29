-- squawk-ignore ban-drop-column
ALTER TABLE users DROP COLUMN legacy;
-- squawk-ignore renaming-column, prefer-robust-stmts
ALTER TABLE users RENAME COLUMN name TO full_name;
-- squawk-ignore not-a-rule
SELECT 1;
