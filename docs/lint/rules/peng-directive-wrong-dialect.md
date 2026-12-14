# peng-directive-wrong-dialect

Dialect: Postgres. Applies in peng projects only. On by default. Turn it off with `excluded_rules` or `--exclude peng-directive-wrong-dialect`, or for one statement with `-- squawk-ignore peng-directive-wrong-dialect`.

## Problem

peng reads `-- peng:` directives only in SQLite projects. In a Postgres project the line is an ordinary comment.

## Example

```sql
-- peng:foreign_keys off
```

## Fix

Remove it. In Postgres, constraint changes need no directive (see `NOT VALID` and `VALIDATE CONSTRAINT`).

See [Linting migrations](../../lint.md).
