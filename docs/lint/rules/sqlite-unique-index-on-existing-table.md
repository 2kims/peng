# sqlite-unique-index-on-existing-table

Dialect: SQLite. On by default. Turn it off with `excluded_rules` or `--exclude sqlite-unique-index-on-existing-table`, or for one statement with `-- squawk-ignore sqlite-unique-index-on-existing-table`.

## Problem

`CREATE UNIQUE INDEX` on a table that already has rows fails if two rows share the indexed values, and the migration fails with it. Replay cannot see this, because its tables are empty. So the migration passes every check and then fails in production, where the data is.

It is not reported:

- on a table that has never shipped: created earlier in the same file, or, with `--since`, in a migration new in the change (see [Tables and columns that have never shipped](../../lint.md#tables-and-columns-that-have-never-shipped));
- in a table rebuild, which recreates the old table's indexes;
- when the file added columns to the table or wrote to it before the index, and what the migration does leaves no duplicates, whatever the old rows hold. peng-lint tests this on the replayed schema, inside a savepoint it rolls back. It sets the table's rows aside and inserts pairs of rows built to collide: equal in every column except the ones a unique key forces apart. One pair has no NULLs, one pair per nullable column has only that column NULL, and one pair has all of them NULL. Columns with a default keep it, so the table's CHECKs hold. Then it runs the file's writes to the table (`UPDATE`, `DELETE`, `INSERT`, `REPLACE`), and the index without its `WHERE`. If the index builds, the old data cannot make it fail. If the writes delete every row, the probe learns nothing and the index is reported.

  So a column added with no default (NULL in every row) passes, and so does a `DELETE` that removes the duplicates first (the fix below). So do row numbers from a subquery, `random()`, and a copy of a unique column. A constant, a copy of a column that can repeat, `length(name)` or `id % 2` fail and are reported, and so does an `UPDATE … WHERE` that leaves rows at the shared default. If a made-up value breaks one of the table's CHECKs, SQLite names the check. The probe then retries with that check's own literals (`'task'` for `CHECK (kind IN ('task', 'bug'))`), named checks included. With `--no-replay`, or after a failing earlier migration turns replay off, the probe runs on a schema built quietly on the side: every statement runs, and those that fail are skipped. If the probe still cannot run (a CHECK that no literal in it satisfies, or a table it never saw), the index is reported, unless an indexed column was added with no default and nothing in the file writes to the table.

## Example

```sql
CREATE UNIQUE INDEX users_email ON users (email);
-- fails: UNIQUE constraint failed: users.email
```

## Fix

Check the production data first, or remove the duplicates in the same migration before you create the index (the probe sees that this leaves none, and the index is no longer reported):

```sql
DELETE FROM users WHERE rowid NOT IN (SELECT min(rowid) FROM users GROUP BY email);
CREATE UNIQUE INDEX users_email ON users (email);
```

If you know there are no duplicates (for example, a partial index over rows that do not exist yet), add an ignore comment that says why.

See [Linting migrations](../../lint.md).
