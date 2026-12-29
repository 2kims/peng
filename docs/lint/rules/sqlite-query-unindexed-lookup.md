# sqlite-query-unindexed-lookup

Dialect: SQLite, with `--sqlc`. Opt-in: turn it on with `included_rules = ["sqlite-query-unindexed-lookup"]` or `--include sqlite-query-unindexed-lookup`. For one query, put `-- squawk-ignore sqlite-query-unindexed-lookup` on the line above its `-- name:` comment; for a whole file, `-- squawk-ignore-file sqlite-query-unindexed-lookup`.

## Problem

A query that looks rows up by a key the caller passes, such as `WHERE task_id = ?`, should find them through an index. Without one, SQLite reads every row of the table each time the query runs. That is fast while the table is small, and slows the query and everything waiting on the database as the table grows.

peng-lint asks SQLite itself. It runs `EXPLAIN QUERY PLAN` on each query against the schema the migrations build, and reports a query when all of these hold:

- the plan scans a table in full (`SCAN <table>`);
- the query compares a column of that table to a parameter (`col = ?`, `? = col`, `col IN (sqlc.slice(…))`);
- no index starts with that column. A partial index (`… WHERE …`) does not count, because the lookup has no condition that implies its condition.

It does not report literals (`kind = 'agent'`), `IS NULL`, ranges, `SET col = ?` assignments or joins: an index on those is often not worth it, or does not help.

## Example

```sql
-- name: SumTaskCost :one
SELECT coalesce(sum(cost_usd), 0) AS cost FROM usage WHERE task_id = sqlc.arg(task_id);
-- usage has no index on task_id: every call scans every usage row.
```

## Fix

Add an index in a new migration:

```sql
CREATE INDEX IF NOT EXISTS usage_task_id_idx ON usage (task_id);
```

If the schema is not yours (a database another program owns that your app only reads), ignore the rule for that query file.

See [Linting migrations](../../lint.md).
