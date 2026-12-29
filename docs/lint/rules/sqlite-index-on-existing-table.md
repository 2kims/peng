# sqlite-index-on-existing-table

Dialect: SQLite. Off by default (opt-in). Turn it on with `included_rules` or `--include sqlite-index-on-existing-table`, and off for one statement with `-- squawk-ignore sqlite-index-on-existing-table`.

## Problem

SQLite has no `CREATE INDEX CONCURRENTLY`. Building an index reads the whole table and holds the write lock until it is done, so every writer waits, or fails with `SQLITE_BUSY` once its busy timeout runs out. On a small table this takes no time. On a table with millions of rows it can take long enough to matter, during a deploy or when an app migrates its database at startup.

Like squawk's `require-concurrent-index-creation`, this reports an index built on a table that has shipped. Tables created in the same file, or in a migration new in the change, are skipped, and so is a rebuild, which recreates the old table's indexes. It is opt-in because most SQLite tables are small.

## Example

```sql
CREATE INDEX events_created_at ON events (created_at);
```

## Fix

Build it when writes are quiet, and make sure the app's busy timeout covers the build. For a table known to be small, ignore the finding or leave the rule off.

See [Linting migrations](../../lint.md).
