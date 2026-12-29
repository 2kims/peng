# sqlite-bound-parameter

Dialect: SQLite. On by default. Turn it off with `excluded_rules` or `--exclude sqlite-bound-parameter`, or for one statement with `-- squawk-ignore sqlite-bound-parameter`.

## Problem

`?`, `?1`, `:name`, `@name` and `$name` are bound parameters. Migration tools run the file with nothing bound, so each is `NULL`.

## Example

```sql
INSERT INTO settings (key, value) VALUES ('mode', :mode);
```

## Fix

Write the value into the SQL. If you meant the text `:mode`, quote it: `':mode'`.

See [Linting migrations](../../lint.md).
