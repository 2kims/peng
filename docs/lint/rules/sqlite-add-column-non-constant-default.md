# sqlite-add-column-non-constant-default

Dialect: SQLite. On by default. Turn it off with `excluded_rules` or `--exclude sqlite-add-column-non-constant-default`, or for one statement with `-- squawk-ignore sqlite-add-column-non-constant-default`.

## Problem

`ADD COLUMN` with a default of `CURRENT_TIME`, `CURRENT_DATE`, `CURRENT_TIMESTAMP` or an expression in parentheses fails on a table that has rows: `Cannot add a column with non-constant default`. On an empty table it succeeds.

## Example

```sql
ALTER TABLE users ADD COLUMN created_at TEXT DEFAULT CURRENT_TIMESTAMP;
```

## Fix

Add the column with a constant default (or none) and `UPDATE` the existing rows, or rebuild the table with the default you want.

See [Linting migrations](../../lint.md).
