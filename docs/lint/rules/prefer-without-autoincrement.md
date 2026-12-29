# prefer-without-autoincrement

Dialect: SQLite. Opt-in. Turn it off with `excluded_rules` or `--exclude prefer-without-autoincrement`, on with `included_rules` or `--include prefer-without-autoincrement`, or for one statement with `-- squawk-ignore prefer-without-autoincrement`.

## Problem

`INTEGER PRIMARY KEY` already assigns ids. `AUTOINCREMENT` only adds a guarantee that ids are never reused, at the cost of the `sqlite_sequence` table and extra work on every insert. Opt in with `included_rules`.

## Example

```sql
CREATE TABLE events (id INTEGER PRIMARY KEY AUTOINCREMENT, body TEXT);
```

## Fix

Drop `AUTOINCREMENT` unless ids must never be reused.

See [Linting migrations](../../lint.md).
