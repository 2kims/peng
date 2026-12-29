# sqlite-add-column-unsupported-constraint

Dialect: SQLite. On by default. Turn it off with `excluded_rules` or `--exclude sqlite-add-column-unsupported-constraint`, or for one statement with `-- squawk-ignore sqlite-add-column-unsupported-constraint`.

## Problem

SQLite's `ALTER TABLE … ADD COLUMN` cannot add a `PRIMARY KEY` or `UNIQUE` column.

## Example

```sql
ALTER TABLE users ADD COLUMN email TEXT UNIQUE;
```

## Fix

Add the column without the constraint and create a unique index: `CREATE UNIQUE INDEX users_email ON users (email);`. For a primary key, rebuild the table.

See [Linting migrations](../../lint.md).
