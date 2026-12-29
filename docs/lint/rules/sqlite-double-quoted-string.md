# sqlite-double-quoted-string

Dialect: SQLite. On by default. Turn it off with `excluded_rules` or `--exclude sqlite-double-quoted-string`, or for one statement with `-- squawk-ignore sqlite-double-quoted-string`.

## Problem

In SQL, double quotes mark identifiers, and single quotes mark strings. For compatibility, SQLite reads a double-quoted word as a string when no column of that name is in scope. So `WHERE status = "active"` works today, until someone adds a column named `active`. Then it silently compares two columns. SQLite's documentation calls this a misfeature ([quirks.html, section 8](https://www.sqlite.org/quirks.html#dblquote)). It recommends building SQLite without it (`SQLITE_DQS=0`), and such builds reject these statements.

peng-lint prepares each replayed statement, and with `--sqlc` each query, a second time with double-quoted strings turned off. It reports each word SQLite would have read as a string. This covers updates, inserts, queries, CHECK constraints and partial-index conditions. Nothing extra runs. SQLite always reads `DEFAULT "x"` as a string, so it is not reported. Trigger bodies are checked when the trigger runs, not when it is created, so they are not reported either.

## Example

```sql
UPDATE accounts SET status = "active" WHERE status = "pending";
```

## Fix

Use single quotes for strings. The finding carries this as a safe fix:

```sql
UPDATE accounts SET status = 'active' WHERE status = 'pending';
```

See [Linting migrations](../../lint.md).
