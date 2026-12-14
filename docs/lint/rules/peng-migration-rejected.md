# peng-migration-rejected

Dialect: SQLite. Applies in peng projects only. On by default. Turn it off with `excluded_rules` or `--exclude peng-migration-rejected`, or for one statement with `-- squawk-ignore peng-migration-rejected`.

## Problem

Anything else peng's own validator refuses in a SQLite migration, reported with the engine's message: today `PRAGMA legacy_alter_table`, `PRAGMA writable_schema`, and `PRAGMA defer_foreign_keys` set to anything but on.

## Example

```sql
PRAGMA writable_schema = ON;
```

## Fix

Follow the message. `PRAGMA defer_foreign_keys = ON` is allowed and lasts until the migration's transaction ends.

See [Linting migrations](../../lint.md).
