# sqlite-drop-column-unsupported

Dialect: SQLite. On by default. Turn it off with `excluded_rules` or `--exclude sqlite-drop-column-unsupported`, or for one statement with `-- squawk-ignore sqlite-drop-column-unsupported`.

## Problem

SQLite refuses `ALTER TABLE … DROP COLUMN` for a column that is indexed, part of a primary key or unique constraint, used in a foreign key, a generated column, or referenced by a view or trigger.

## Example

```sql
CREATE INDEX users_email ON users (email);
ALTER TABLE users DROP COLUMN email;
```

## Fix

Drop the index, view or trigger first, or rebuild the table without the column.

See [Linting migrations](../../lint.md).
