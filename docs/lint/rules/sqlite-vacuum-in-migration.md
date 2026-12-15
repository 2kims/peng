# sqlite-vacuum-in-migration

Dialect: SQLite. On by default. Turn it off with `excluded_rules` or `--exclude sqlite-vacuum-in-migration`, or for one statement with `-- squawk-ignore sqlite-vacuum-in-migration`.

## Problem

`VACUUM` rewrites the whole database and holds an exclusive lock while it does, so every reader and writer waits. (When the tool runs files in a transaction, `sqlite-not-allowed-in-transaction` reports it instead, because it fails there.)

## Example

```sql
DELETE FROM events WHERE created_at < '2020-01-01';
VACUUM;
```

## Fix

Run `VACUUM` outside migrations, during a maintenance window, or use `PRAGMA auto_vacuum = INCREMENTAL` with `PRAGMA incremental_vacuum`.

See [Linting migrations](../../lint.md).
