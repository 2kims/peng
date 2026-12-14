# sqlite-not-allowed-in-transaction

Dialect: SQLite. On by default. Turn it off with `excluded_rules` or `--exclude sqlite-not-allowed-in-transaction`, or for one statement with `-- squawk-ignore sqlite-not-allowed-in-transaction`.

## Problem

When the migration tool runs each file in a transaction (`assume_in_transaction`, always on in peng projects), some statements fail or do nothing: `BEGIN`, `COMMIT`, `END`, `ROLLBACK`, `SAVEPOINT` and `RELEASE` end or nest the tool's transaction; `VACUUM`, `ATTACH` and `DETACH` cannot run in one; and `PRAGMA foreign_keys`, `journal_mode`, `synchronous`, `locking_mode`, `temp_store`, `auto_vacuum` and `page_size` are no-ops or errors there. In peng projects this matches peng's validator, which refuses the migration.

## Example

```sql
PRAGMA foreign_keys = OFF;   -- does nothing inside the transaction
BEGIN;
UPDATE accounts SET balance = 0;
COMMIT;
```

## Fix

Remove the transaction control: the tool already wraps the file. For foreign keys in a peng project, use `-- peng:foreign_keys off` on the first line. Run `VACUUM` outside migrations.

`peng-lint --fix` removes `BEGIN`, `COMMIT` and `END`. It leaves `ROLLBACK`, `SAVEPOINT` and `RELEASE`, because removing them changes what the migration does.

See [Linting migrations](../../lint.md).
