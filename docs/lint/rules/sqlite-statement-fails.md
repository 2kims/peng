# sqlite-statement-fails

Dialect: SQLite. On by default. Turn it off with `excluded_rules` or `--exclude sqlite-statement-fails`, or for one statement with `-- squawk-ignore sqlite-statement-fails`.

## Problem

A statement fails when peng-lint replays the migrations, in order, on a scratch database built like peng's (SQLite 3.54.1). It would fail the same way when the migration runs.

## Example

```sql
CREATE TABLE users (id INTEGER PRIMARY KEY);
INSERT INTO user (id) VALUES (1);   -- no such table: user
```

## Fix

Fix the statement. The message is SQLite's. Only the first failure in a file is reported, because later ones are usually caused by it. If the statement needs an extension peng's SQLite does not include, exclude this rule or run with `--no-replay`.

See [Linting migrations](../../lint.md).
