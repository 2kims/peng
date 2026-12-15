# peng-directive-typo

Dialect: SQLite. Applies in peng projects only. On by default. Turn it off with `excluded_rules` or `--exclude peng-directive-typo`, or for one statement with `-- squawk-ignore peng-directive-typo`.

## Problem

A comment that starts with `-- peng:` but is not a directive peng reads is an ordinary comment, so the migration runs with foreign keys on. The common case is `off strict` written as two words.

## Example

```sql
-- peng:foreign_keys off strict
```

## Fix

`-- peng:foreign_keys off-strict` (one word), or `-- peng:foreign_keys off`.

`peng-lint --fix` rewrites `off strict` as `off-strict`.

See [Linting migrations](../../lint.md).
