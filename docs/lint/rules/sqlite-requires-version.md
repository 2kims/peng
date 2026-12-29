# sqlite-requires-version

Dialect: SQLite. On by default. Turn it off with `excluded_rules` or `--exclude sqlite-requires-version`, or for one statement with `-- squawk-ignore sqlite-requires-version`.

## Problem

Set `sqlite_version` (or `--sqlite-version`) to the oldest SQLite your migrations must run on, and peng-lint flags syntax that version does not have: upserts (3.24), `RENAME COLUMN` (3.25), generated columns (3.31), `DROP COLUMN` and `RETURNING` (3.35), `STRICT` tables (3.37), `->`/`->>` and `unixepoch()` (3.38), `RIGHT`/`FULL JOIN` and `IS [NOT] DISTINCT FROM` (3.39). Off unless a version is set.

## Example

```sql
-- sqlite_version = "3.31"
ALTER TABLE users DROP COLUMN legacy;   -- needs 3.35
```

## Fix

Rewrite the statement for the older SQLite (for example, rebuild the table instead of `DROP COLUMN`), or raise `sqlite_version` if every database is newer.

See [Linting migrations](../../lint.md).
