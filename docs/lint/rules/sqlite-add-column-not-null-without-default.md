# sqlite-add-column-not-null-without-default

Dialect: SQLite. On by default. Turn it off with `excluded_rules` or `--exclude sqlite-add-column-not-null-without-default`, or for one statement with `-- squawk-ignore sqlite-add-column-not-null-without-default`.

## Problem

SQLite cannot add a `NOT NULL` column without a default to a table that has rows: `Cannot add a NOT NULL column with default value NULL`. On an empty table (a fresh database, or CI) it succeeds, so the failure shows up only in production.

## Example

```sql
ALTER TABLE users ADD COLUMN email TEXT NOT NULL;
```

## Fix

Give the column a default (`… NOT NULL DEFAULT ''`), or add it nullable, backfill it, and rebuild the table to make it `NOT NULL`.

See [Linting migrations](../../lint.md).
