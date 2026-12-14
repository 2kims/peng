# sqlite-query-fails

Dialect: SQLite. On by default. Turn it off with `excluded_rules` or `--exclude sqlite-query-fails`, or for one query with `-- squawk-ignore sqlite-query-fails` on the line above its `-- name:` comment.

## Problem

With `--sqlc` (or `sqlc = "sqlc.yaml"` in `.peng-lint.toml`), peng-lint replays each SQLite entry's schema files, then prepares, without running, every query in the entry's query files against that schema. A query that names a table or column a migration dropped or renamed no longer prepares, and fails in the app as soon as it runs. sqlc's macros are rewritten first: `sqlc.arg(x)`, `sqlc.narg(x)` and `sqlc.slice(x)` become `?`, and `sqlc.embed(t)` becomes `t.*`.

## Example

```sql
-- migrations/0042_rename.sql
ALTER TABLE users RENAME COLUMN name TO full_name;

-- queries/users.sql
-- name: ListNames :many
SELECT name FROM users;   -- no such column: name
```

## Fix

Update the query (and regenerate the sqlc code), or change the migration. The finding is reported at the query's `-- name:` line.

See [Linting migrations](../../lint.md).
