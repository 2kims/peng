# peng-concurrently-in-transaction

Dialect: Postgres. Applies in peng projects only. On by default. Turn it off with `excluded_rules` or `--exclude peng-concurrently-in-transaction`, or for one statement with `-- squawk-ignore peng-concurrently-in-transaction`.

## Problem

peng runs every migration in a transaction, and `CREATE INDEX CONCURRENTLY`, `DROP INDEX CONCURRENTLY`, `REINDEX CONCURRENTLY` and `DETACH PARTITION … CONCURRENTLY` cannot run in one, so `peng up` fails. squawk's `ban-concurrent-index-creation-in-transaction` covers `CREATE INDEX` in files with more than one statement; this rule covers the rest, including single-statement files, which squawk assumes run outside a transaction.

## Example

```sql
CREATE INDEX CONCURRENTLY IF NOT EXISTS users_email ON users (email);
```

## Fix

For a small table, drop `CONCURRENTLY` and set a short `lock_timeout` first. For a large one, build the index outside peng with `CREATE INDEX CONCURRENTLY IF NOT EXISTS …`, and keep the migration's statement without `CONCURRENTLY` and with `IF NOT EXISTS`, so it is a no-op where the index already exists.

See [Linting migrations](../../lint.md).
