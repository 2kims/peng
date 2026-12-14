# sqlite-type-affinity-surprise

Dialect: SQLite. On by default. Turn it off with `excluded_rules` or `--exclude sqlite-type-affinity-surprise`, or for one statement with `-- squawk-ignore sqlite-type-affinity-surprise`.

## Problem

Outside STRICT tables, SQLite gives a column an affinity from its type name, and some names mislead: `STRING` gets NUMERIC affinity, so `'007'` is stored as `7`; any name containing `INT`, such as `POINT` or `INTERVAL`, gets INTEGER affinity.

## Example

```sql
CREATE TABLE codes (code STRING, location POINT);
```

## Fix

Use `TEXT`, `INTEGER`, `REAL`, `BLOB` or `NUMERIC`, or make the table `STRICT`.

See [Linting migrations](../../lint.md).
