# sqlite-foreign-key-mismatch

Dialect: SQLite. On by default. Turn it off with `excluded_rules` or `--exclude sqlite-foreign-key-mismatch`, or for one statement with `-- squawk-ignore sqlite-foreign-key-mismatch`.

## Problem

SQLite accepts a foreign key it cannot enforce, and fails later. A foreign key must reference the parent's PRIMARY KEY, or columns with a UNIQUE constraint or a unique index that is not partial (with the same collation). A bare `REFERENCES parent` means the parent's explicit PRIMARY KEY; the rowid does not count. When the parent key does not qualify, `CREATE TABLE` succeeds, but with foreign keys on, every insert, update or delete that touches the key fails with `foreign key mismatch`. When the parent table does not exist, every insert into the child fails with `no such table`.

Replay creates the tables without complaint, so peng-lint checks each foreign key the linted migrations declare against the final schema. It asks SQLite itself (`PRAGMA foreign_key_check`). A unique index added in a later migration fixes the key. A key is reported once, at the statement that last declares it. A broken key gets no `sqlite-foreign-key-without-index` advice.

## Example

```sql
CREATE TABLE accounts (id INTEGER PRIMARY KEY, email TEXT);
CREATE TABLE invites (id INTEGER PRIMARY KEY, email TEXT REFERENCES accounts (email));
-- INSERT INTO invites … fails: foreign key mismatch - "invites" referencing "accounts"
```

## Fix

Reference the parent's primary key, or make the parent columns unique:

```sql
CREATE UNIQUE INDEX accounts_email ON accounts (email);
```

For a missing parent table, create it in an earlier migration, or correct the name.

See [Linting migrations](../../lint.md).
