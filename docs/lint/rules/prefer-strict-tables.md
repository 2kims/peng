# prefer-strict-tables

Dialect: SQLite. Opt-in. Turn it off with `excluded_rules` or `--exclude prefer-strict-tables`, on with `included_rules` or `--include prefer-strict-tables`, or for one statement with `-- squawk-ignore prefer-strict-tables`.

## Problem

Outside STRICT tables SQLite stores any value in any column. `STRICT` (SQLite 3.37) makes it check types. Opt in with `included_rules = ["prefer-strict-tables"]`.

## Example

```sql
CREATE TABLE users (id INTEGER PRIMARY KEY, email TEXT NOT NULL);
```

## Fix

`CREATE TABLE users (id INTEGER PRIMARY KEY, email TEXT NOT NULL) STRICT;`

See [Linting migrations](../../lint.md).
