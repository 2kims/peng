# sqlite-backfill-in-migration

Dialect: SQLite. Off by default (opt-in). Turn it on with `included_rules` or `--include sqlite-backfill-in-migration`, and off for one statement with `-- squawk-ignore sqlite-backfill-in-migration`.

## Problem

An `UPDATE` or `DELETE` of a table that has shipped rewrites its rows inside the migration. On a large table, it holds the write lock for as long as it runs, and the migration's transaction keeps every change until the end. Writers wait or fail with `SQLITE_BUSY`. If it fails partway through, the whole migration rolls back, and the next start runs it again.

Tables created in the same file, or in a migration new in the change, are skipped. So are a rebuild's temporary tables and SQLite's own tables (`sqlite_sequence`, `sqlite_schema`). Copying rows into a rebuilt table with `INSERT … SELECT` is part of the rebuild, so it is not reported. The rule is opt-in, because a backfill of a small table belongs in a migration.

## Example

```sql
UPDATE events SET kind = lower(kind);
```

## Fix

Backfill in batches from the application or a background job, or keep it in the migration when the table is known to be small.

See [Linting migrations](../../lint.md).
