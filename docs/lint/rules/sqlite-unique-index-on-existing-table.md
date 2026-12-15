# sqlite-unique-index-on-existing-table

Dialect: SQLite. On by default. Turn it off with `excluded_rules` or `--exclude sqlite-unique-index-on-existing-table`, or for one statement with `-- squawk-ignore sqlite-unique-index-on-existing-table`.

## Problem

`CREATE UNIQUE INDEX` on a table that already has rows fails if two rows share the indexed values, and the migration fails with it. Replay cannot see this, because its tables are empty. So the migration passes every check and then fails in production, where the data is.

It is not reported:

- on a table that has never shipped: created earlier in the same file, or, with `--since`, in a migration new in the change (see [Tables and columns that have never shipped](../../lint.md#tables-and-columns-that-have-never-shipped));
- in a table rebuild, which recreates the old table's indexes;
- when an indexed column was added earlier in the same file, and the migration's own values cannot collide, whatever the old rows hold. peng-lint tests this on the replayed schema, inside a savepoint it rolls back. It inserts pairs of rows built to collide: equal in every column except the ones a unique key forces apart. One pair has no NULLs, one pair per nullable column has only that column NULL, and one pair has all of them NULL. Columns with a default keep it, so the table's CHECKs hold. Then it runs the file's `UPDATE`s of the table, and the index without its `WHERE`. If the index builds, the old data cannot make it fail.

  So a column added with no default (NULL in every row) passes. So do row numbers from a subquery, `random()`, and a copy of a unique column. A constant, a copy of a column that can repeat, `length(name)` or `id % 2` fail and are reported, and so does an `UPDATE … WHERE` that leaves rows at the shared default. Without replay (`--no-replay`), only the no-default case is recognized. If the probe rows cannot be inserted (a CHECK that a made-up value breaks, say), the index is reported.

## Example

```sql
CREATE UNIQUE INDEX users_email ON users (email);
-- fails: UNIQUE constraint failed: users.email
```

## Fix

Check the production data first, or remove the duplicates in the same migration before you create the index:

```sql
DELETE FROM users WHERE rowid NOT IN (SELECT min(rowid) FROM users GROUP BY email);
CREATE UNIQUE INDEX users_email ON users (email);
```

If you know there are no duplicates (for example, a partial index over rows that do not exist yet), add an ignore comment that says why.

See [Linting migrations](../../lint.md).
