# SQLite

peng supports SQLite alongside Postgres. Everything that works on
Postgres works on SQLite, except `peng adopt --mode=baseline` (see
[Differences](#differences-from-postgres)). The driver is the pure-Go
[`modernc.org/sqlite`](https://pkg.go.dev/modernc.org/sqlite), so peng
and the seed runner build without cgo on every platform.

## Quick start

```bash
peng init --dialect=sqlite
export PENG_DATABASE_URL=sqlite:dev.db

peng create add_users
# edit .peng/migrations/<version>_add_users.up.sql / .down.sql
peng up
peng status
```

`peng init --dialect=sqlite` writes `dialect: sqlite` to
`.peng/peng.yaml` and pins `modernc.org/sqlite` in `.peng/go.mod` for
Go seeds. A complete project lives in
[`examples/05-sqlite`](../examples/05-sqlite).

## Database URL

Any of these forms work:

| Form | Example |
|---|---|
| bare path | `dev.db`, `data/app.sqlite` |
| `sqlite:` / `sqlite3:` | `sqlite:dev.db` |
| `sqlite://` / `sqlite3://` | `sqlite:///var/lib/app/app.db` |
| `file:` URI | `file:dev.db?_pragma=cache_size(-20000)` |

- **Relative paths resolve against the project root**, the directory
  that contains `.peng/`. They don't resolve against the current
  directory. So `peng up` from a subdirectory, and the TUI's server,
  all use the same file.
- In a `file:` URI the path is percent-decoded. In the other forms it
  is taken literally. A `?` always starts query parameters, which are
  passed to the driver.
- peng adds `_pragma=busy_timeout(5000)`, `_pragma=foreign_keys(1)` and
  `_txlock=immediate` unless you set them yourself.
- In-memory databases (`:memory:`, `mode=memory`) are rejected: a
  migration tool needs a database that outlives the process.

When `dialect` is not set (for example `peng serve --live-dsn`), peng
infers it from the URL: `postgres://`, `postgresql://` and libpq
`key=value` strings are Postgres, and `sqlite:`, `file:` or a path
ending in `.db`, `.sqlite` or `.sqlite3` is SQLite.

### When the file is created

Read-only commands (`status`, `drift`, `seed status`, `schema dump`,
`query`, the server's read endpoints) never create the database. On a
missing file they report an empty database, with every migration
pending. Commands that write (`up`, `down`, `seed apply`,
`squash mark-applied`, `schema apply`) create it, including parent
directories.

Read-only commands never *create* the database, but reading an
existing database in WAL mode may recreate its `-wal` and `-shm` files.
That is how SQLite works.

## Migrations

Each migration file runs in one transaction together with its
bookkeeping row, exactly as on Postgres, so a failing migration leaves
nothing behind.

Because peng owns the transaction, a migration file **must not**
contain:

- transaction control at the top level: `BEGIN`, `COMMIT`, `END`,
  `ROLLBACK`, `SAVEPOINT`, `RELEASE`;
- `VACUUM`;
- PRAGMAs that do nothing or fail inside a transaction, such as
  `foreign_keys`, `journal_mode` and `synchronous`.

peng rejects such a file before running it and names the line.
`CREATE TRIGGER ... BEGIN ... END;` bodies are fine.

`peng up` takes opt-in guards for installers and scripts:
`--require-dir` (also on `peng status`) fails when the migrations
directory is missing or empty; `--newer error|warn` stops when the
database has a version above the newest migration file;
`--checksum-changed error|warn` stops when an applied file changed (its
exact bytes: a CRLF rewrite counts); `--atomic` applies all pending
migrations in one transaction, so a failure leaves none applied (it
refuses `-- peng:foreign_keys off` migrations). `peng drift --json
--exit-code` exits 1 on drift. See
[rust-engine.md](rust-engine.md#guards-for-install-and-upgrade-time).

### Foreign keys and table rebuilds

Foreign keys are **on** for every connection peng opens, so
`ON DELETE CASCADE` and `SET NULL` work inside migrations and seeds.

SQLite's [table-rebuild procedure](https://www.sqlite.org/lang_altertable.html#otheralter)
(create a new table, copy, drop, rename) needs foreign keys off. Opt in
per migration with a directive on the **first line**:

```sql
-- peng:foreign_keys off
CREATE TABLE books_new (...);
INSERT INTO books_new SELECT ... FROM books;
DROP TABLE books;
ALTER TABLE books_new RENAME TO books;
```

peng then turns foreign keys off outside the transaction and runs
`PRAGMA foreign_key_check` before committing. The migration fails only
if it **introduced** new violations; rows that were already orphaned
don't block it. peng turns foreign keys back on afterwards, even when
the migration fails. The directive works in `.down.sql` files too.

To fail on **any** violation, including orphans the database already
had, use `off-strict` instead:

```sql
-- peng:foreign_keys off-strict
CREATE TABLE books_new (...);
...
```

It runs exactly like `off`, but the migration is rolled back if
`PRAGMA foreign_key_check` reports any row before commit. The error
lists each violating key with how many of its rows were already there
and how many the migration added, for example
`books(author_id) = (42) → authors (existing rows: 1, new rows: 0)`.
A migration that deletes or fixes the old orphans passes. The value is
case-insensitive and must be written as one word: `off strict` is an
ordinary comment, so the file would run with foreign keys on. Engines
older than `off-strict` reject it as an unknown value rather than
running the rebuild with foreign keys on.

### Locking

Concurrent `peng up` runs, for example two deploys at once, are
serialized by an OS file lock on a sidecar file `<database>.peng-lock`
next to the database. The lock is held for the whole command, so a Go
seed can write to the database while peng waits for it. You can delete
the sidecar file whenever no peng process is running. It is safe to
gitignore.

## Seeds

SQL seeds work exactly as on Postgres.

Go seeds use `database/sql` instead of pgx:

```go
func Run(ctx context.Context, db *sql.DB) error {
	q := New(db) // sqlc-generated, engine: sqlite
	return q.InsertAuthor(ctx, "Ursula K. Le Guin")
}
```

`peng seed create --go` scaffolds this in a SQLite project, and
`peng generate` writes an sqlc config with `engine: sqlite`. The seed
runner opens the database with the same normalized URL, pragmas
included, so foreign keys are enforced inside seeds too.

## Schema tools

- `peng schema dump` prints the `CREATE` statements of every user
  table, index, view and trigger (peng's own `peng_*` tables and
  SQLite's `sqlite_*` tables are excluded), in a fixed order. The
  output is deterministic and replays on an empty database.
- `peng schema diff`, `schema preview` and `up --diff` work on a
  temporary copy of the database, made with `VACUUM INTO` in the
  system temp directory. The live file is never modified.
- `peng squash` works as on Postgres. The baseline is the schema dump.
- The TUI shows SQLite tables under the `main` schema.

## Differences from Postgres

| | Postgres | SQLite |
|---|---|---|
| Lock | advisory lock | `<db>.peng-lock` file lock |
| Go seed signature | `Run(ctx, *pgx.Conn)` | `Run(ctx, *sql.DB)` |
| Schema name in the model | `public` (and others) | `main` |
| Functions, enums in the model | yes | none |
| `adopt --mode=baseline` | yes | **no**, use `--mode=import` |
| Schema dump tool | `pg_dump` | built in |

## Background

Design decisions: [sqlite-design-WIP.md](sqlite-design-WIP.md). How the feature was built and verified: [sqlite-delivery-report.md](sqlite-delivery-report.md).
