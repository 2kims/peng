# peng-down-not-a-marker

Dialect: both. Applies in peng projects only. On by default. Turn it off with `excluded_rules` or `--exclude peng-down-not-a-marker`, or for one statement with `-- squawk-ignore peng-down-not-a-marker`.

## Problem

A down migration that cannot be reversed should hold only `--` comments: `peng down` then refuses it (`empty_migration`) and the version stays applied ([docs/migrations.md](../../migrations.md)). A `/* … */` block comment or `SELECT 'irreversible';` is SQL to peng: `peng down` runs it, deletes the bookkeeping row and leaves the schema unchanged. (`SELECT 1;` is not reported: peng suggests it for a deliberate no-op down, one that should succeed.)

## Example

```sql
SELECT 'irreversible';
```

## Fix

-- forward-only: 20260604000100_drop_ssn drops data that cannot be restored

The finding carries a fix that turns the file into `--` comments. It is not applied by `--fix`, because it changes what `peng down` does; apply it yourself.

See [Linting migrations](../../lint.md).
