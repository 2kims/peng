# peng-empty-migration

Dialect: both. Applies in peng projects only. On by default. Turn it off with `excluded_rules` or `--exclude peng-empty-migration`, or for one statement with `-- squawk-ignore peng-empty-migration`.

## Problem

An up migration with no SQL, only whitespace and comments, is refused by `peng up` (`empty_migration`).

## Example

```sql
-- TODO
```

## Fix

Write the migration, or delete both files.

See [Linting migrations](../../lint.md).
