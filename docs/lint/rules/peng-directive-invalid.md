# peng-directive-invalid

Dialect: SQLite. Applies in peng projects only. On by default. Turn it off with `excluded_rules` or `--exclude peng-directive-invalid`, or for one statement with `-- squawk-ignore peng-directive-invalid`.

## Problem

peng refuses a `-- peng:foreign_keys` directive that is not on the first line or has an unknown value. The message is the engine's.

## Example

```sql
CREATE TABLE t (x);
-- peng:foreign_keys off   -- not the first line
```

## Fix

Put `-- peng:foreign_keys off` (or `off-strict`) on the first line of the file.

See [Linting migrations](../../lint.md).
