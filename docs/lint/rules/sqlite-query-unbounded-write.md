# sqlite-query-unbounded-write

Dialect: SQLite, with `--sqlc`. Opt-in: turn it on with `included_rules = ["sqlite-query-unbounded-write"]` or `--include sqlite-query-unbounded-write`. For a query meant to write every row, put `-- squawk-ignore sqlite-query-unbounded-write` on the line above its `-- name:` comment.

## Problem

An `UPDATE` or `DELETE` with no `WHERE` clause writes every row of its table. Usually that is a missing condition. A `WHERE` inside a subquery does not count: it does not limit the rows the statement itself writes.

## Example

```sql
-- name: CloseTask :exec
UPDATE tasks SET closed_at = sqlc.arg(at);   -- closes every task
```

## Fix

Add the condition (`WHERE id = sqlc.arg(id)`). If the query really is meant to write every row (clearing a table before an import, say), keep it, and add the ignore comment so the intent is recorded.

See [Linting migrations](../../lint.md).
