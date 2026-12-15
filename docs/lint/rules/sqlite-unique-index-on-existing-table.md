# sqlite-unique-index-on-existing-table

Dialect: SQLite. On by default. Turn it off with `excluded_rules` or `--exclude sqlite-unique-index-on-existing-table`, or for one statement with `-- squawk-ignore sqlite-unique-index-on-existing-table`.

## Problem

`CREATE UNIQUE INDEX` on a table that already has rows fails if two rows share the indexed values, and the migration fails with it. Replay cannot see this, because its tables are empty. So the migration passes every check and then fails in production, where the data is.

It is not reported:

- on a table that has never shipped: created earlier in the same file, or, with `--since`, in a migration new in the change (see [Tables and columns that have never shipped](../../lint.md#tables-and-columns-that-have-never-shipped));
- in a table rebuild, which recreates the old table's indexes;
- when an indexed column was added earlier in the same file with no default. Every existing row is NULL there, and NULLs never conflict in a unique index. A column added with a default is still reported, because all existing rows share that value. So is one filled in by an `UPDATE`: the values may copy existing data (and repeat) or number the rows (and not), and peng-lint cannot tell which.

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
