# peng-migration-files

Dialect: both. Applies in peng projects only. On by default. Turn it off with `excluded_rules` or `--exclude peng-migration-files`, or for one statement with `-- squawk-ignore peng-migration-files`.

## Problem

peng reads files named `<version>_<name>.up.sql` and `.down.sql` from the migrations directory. A `.sql` file with another name is silently ignored, a migration missing its up or down half stops `peng up`, and two migrations with the same version are refused.

## Example

```sql
20260101000000_add-users.up.sql      -- '-' is not allowed: ignored
20260102000000_orders.up.sql         -- no .down.sql
```

## Fix

Use `peng create <name>` to make migration files. A forward-only down file holds only `--` comments.

See [Linting migrations](../../lint.md).
