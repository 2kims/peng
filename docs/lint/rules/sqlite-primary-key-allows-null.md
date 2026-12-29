# sqlite-primary-key-allows-null

Dialect: SQLite. On by default. Turn it off with `excluded_rules` or `--exclude sqlite-primary-key-allows-null`, or for one statement with `-- squawk-ignore sqlite-primary-key-allows-null`.

## Problem

In an ordinary SQLite table, a PRIMARY KEY column accepts NULL. This is a long-standing bug that SQLite keeps for compatibility ([lang_createtable.html](https://www.sqlite.org/lang_createtable.html#the_primary_key)). NULLs are distinct from each other, so any number of rows can have a NULL key, and lookups by key never find them. The exceptions:

- a single `INTEGER PRIMARY KEY` column, which is the rowid: NULL becomes a new rowid. It must be spelled `INTEGER`. `INT PRIMARY KEY` and `BIGINT PRIMARY KEY` are ordinary columns that accept NULL. So is `INTEGER PRIMARY KEY DESC`, a quirk of the column-constraint form;
- a column declared `NOT NULL`;
- `STRICT` and `WITHOUT ROWID` tables, which refuse NULL keys.

peng-lint reports each primary-key column of a `CREATE TABLE` that accepts NULL. A test checks the rule against what SQLite actually stores.

## Example

```sql
CREATE TABLE sessions (id TEXT PRIMARY KEY, user_id INTEGER NOT NULL);
INSERT INTO sessions (user_id) VALUES (1), (2);  -- two rows, both with id NULL
```

## Fix

Declare the column `NOT NULL`. The finding carries this as a fix:

```sql
CREATE TABLE sessions (id TEXT PRIMARY KEY NOT NULL, user_id INTEGER NOT NULL);
```

The fix is safe, except in a table rebuild (the new table is filled with `INSERT … SELECT`), where copied rows may hold NULL keys and the copy would fail. There it is shown but not applied. Making the table `STRICT` or `WITHOUT ROWID` also works.

See [Linting migrations](../../lint.md).
