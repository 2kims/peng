# sqlite-foreign-key-without-index

Dialect: SQLite. On by default. Turn it off with `excluded_rules` or `--exclude sqlite-foreign-key-without-index`, or for one statement with `-- squawk-ignore sqlite-foreign-key-without-index`.

## Problem

SQLite does not index the child columns of a foreign key. Each time a parent row is deleted, or its key changes, SQLite must find the child rows that point at it: to delete them (`ON DELETE CASCADE`), clear them (`SET NULL`), or refuse the change. Without an index on the child columns, each of those lookups scans the whole child table. Deleting one parent row with ten unindexed children means ten full table scans. SQLite's own documentation recommends indexing child keys ([foreignkeys.html, section 3](https://www.sqlite.org/foreignkeys.html#fk_indexes)).

peng-lint replays the migrations, then checks each foreign key that the linted migrations declare against the final schema. A key is reported only if no index serves it at the end, so an index added later in the same migration, or in a later one, is enough. It is reported once, at the statement that last declares it (a table rebuild declares its keys again). The primary key counts as an index. A partial index (`… WHERE …`) does not: the lookup has no condition that implies the index's condition, so SQLite cannot use it.

## Example

```sql
CREATE TABLE tasks (id INTEGER PRIMARY KEY, project_id INTEGER REFERENCES projects (id) ON DELETE CASCADE);
-- Deleting a project scans every task.
```

## Fix

Index the child columns. The finding carries this as a fix:

```sql
CREATE INDEX IF NOT EXISTS tasks_project_id_idx ON tasks (project_id);
```

An index whose leading columns are the key's columns also works, for example `(project_id, name)` for `project_id`.

`peng-lint --fix` adds the index after the statement.

See [Linting migrations](../../lint.md).
