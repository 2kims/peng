# sqlite-table-rebuild-with-foreign-keys-on

Dialect: SQLite. On by default. Turn it off with `excluded_rules` or `--exclude sqlite-table-rebuild-with-foreign-keys-on`, or for one statement with `-- squawk-ignore sqlite-table-rebuild-with-foreign-keys-on`.

## Problem

SQLite changes most column definitions by rebuilding the table: create the new table, copy the rows, drop the old table, rename the new one. With foreign keys on, `DROP TABLE` on a table that others reference first deletes its rows: child rows with `ON DELETE CASCADE` are deleted, `SET NULL` columns are cleared, and other references make the drop fail. peng-lint sees the references in the schema built by replay.

## Example

```sql
CREATE TABLE authors_new (id INTEGER PRIMARY KEY, name TEXT NOT NULL DEFAULT '');
INSERT INTO authors_new (id) SELECT id FROM authors;
DROP TABLE authors;                -- books.author_id REFERENCES authors ON DELETE CASCADE
ALTER TABLE authors_new RENAME TO authors;
```

## Fix

In a peng project, put `-- peng:foreign_keys off` on the first line: peng turns foreign keys off for the migration and checks them before commit ([docs/sqlite.md](../../sqlite.md)). Elsewhere, turn foreign keys off outside any transaction (`PRAGMA foreign_keys = OFF`), and run `PRAGMA foreign_key_check` before committing. peng-lint does not report the drop when an earlier statement in the file sets `PRAGMA foreign_keys = OFF`.

`peng-lint --fix` inserts the directive line (peng's, or your `foreign_keys_off_directive`) as the first line.

See [Linting migrations](../../lint.md).
