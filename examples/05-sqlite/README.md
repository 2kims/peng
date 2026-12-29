# SQLite example: a bookshelf

The v1 peng workflow on SQLite, from migrations to a Go seed that
calls sqlc-generated queries. The database is one file next to this
README, so there is no server to start.

The schema has `authors` and `books`, with a foreign key from
`books.author_id` to `authors.id` that uses `ON DELETE CASCADE`, and an
index on it. The third migration rebuilds `authors` with SQLite's
create-copy-drop-rename recipe and needs foreign keys turned off while
it runs (see [The table rebuild](#the-table-rebuild)).

Like the Postgres examples, there is **no per-project peng binary**:
install the peng CLI once. The only Go module here is `.peng/go.mod`,
which exists so `peng build` can compile the seed-runner. It pins the
pure-Go driver `modernc.org/sqlite`, so the seed-runner builds with
`CGO_ENABLED=0` and needs no C compiler.

## Layout

```
05-sqlite/
├─ .gitignore                                    hides bookshelf.db and its lock file
└─ .peng/
   ├─ peng.yaml                                  dialect: sqlite, DSN from PENG_DATABASE_URL
   ├─ go.mod                                     module peng-cli, modernc.org/sqlite
   ├─ .gitignore                                 hides bin/, the generated dispatcher, go.sum
   ├─ sqlc.yaml                                  written by `peng seed create --go` / `peng generate`
   ├─ migrations/
   │   ├─ 20260801000100_create_authors.{up,down}.sql
   │   ├─ 20260801000200_create_books.{up,down}.sql     FK + ON DELETE CASCADE + index
   │   └─ 20260801000300_add_author_slug.{up,down}.sql  table rebuild, `-- peng:foreign_keys off`
   ├─ seeds/
   │   ├─ 20260801001000_authors.sql             SQL seed
   │   └─ 20260801001100_books/                  Go seed
   │       ├─ query.sql                          hand-edited (sqlc input)
   │       ├─ seed.go                            hand-edited; `Run(ctx, *sql.DB)`
   │       └─ query.sql.go, db.go, models.go     sqlc-generated (after `peng generate`), not committed
   └─ queries/
       └─ books_by_author.sql                    named query for `peng query`
```

## How it was created

You don't need to run this part; it is how the files above came to be.

```sh
peng init --dialect=sqlite
peng create create_authors
peng create create_books
peng create add_author_slug
peng seed create authors          # SQL seed: one .sql file
peng seed create --go books       # Go seed: a package with seed.go + query.sql
```

`peng init --dialect=sqlite` writes `dialect: sqlite` to
`.peng/peng.yaml` and pins `modernc.org/sqlite` in `.peng/go.mod`:

```
  ✓  Created .peng/migrations/
  ✓  Created .peng/seeds/
  ✓  Created .peng/peng.yaml
  ✓  Created .peng/go.mod
  ✓  Created .peng/.gitignore
```

## Running it

Run every command from this directory (the one that contains `.peng/`).
You need the peng CLI, plus `go` and `sqlc` on `PATH` for the Go seed.

```sh
# A relative path resolves against the project root (this directory),
# whichever directory peng runs from. The file is created by `peng up`.
export PENG_DATABASE_URL=sqlite:bookshelf.db
```

### 1. Status before anything exists

`peng status` does not create the database file; a missing file reads
as an empty database with everything pending.

```console
$ peng status
  status   version              name                            flags
  ──────   ──────────────────   ────────────────────────────   ──────────────
  •        20260801000100       create_authors
  •        20260801000200       create_books
  •        20260801000300       add_author_slug

3 migration(s) — 0 applied, 3 pending.
```

### 2. Apply the migrations

`peng up` prints each pending migration and asks before applying; in
scripts, pass `--no-preview` to skip the prompt.

```console
$ peng up
3 pending migration(s):
...
Apply these 3 migration(s)? [y/N]: y
  ✓  20260801000100_create_authors
  ✓  20260801000200_create_books
  ✓  20260801000300_add_author_slug

Applied 3 migration(s).
```

`bookshelf.db` now exists, next to `bookshelf.db.peng-lock`, the file
peng locks so two peng processes never migrate at once. Both are
gitignored.

### 3. Generate the sqlc code and build the seed-runner

```console
$ peng generate
  ✓  Wrote .peng/sqlc.yaml
  ✓  Ran sqlc generate

$ peng build
  ✓  Wrote .peng/cmd/seed-runner/main.go
  ✓  Ran go mod tidy
  ✓  Built .peng/bin/seed-runner
```

`peng seed apply` also rebuilds the seed-runner when it is missing or
older than a seed's `.go` files, so `peng build` is optional here. It
does not run sqlc for you: run `peng generate` after editing a
`query.sql`.

### 4. Apply the seeds

`--all` runs every seed in version order: first the SQL seed (authors),
then the Go seed (books), which looks the authors up by slug.

```console
$ peng seed apply --all
  ✓  authors  (0ms)
  ✓  books  (12ms)

Applied 2, skipped 0.
```

Seeds run once. Applying them again skips both and exits 0; add
`--force` to re-run one.

```console
$ peng seed apply --all
  •  authors  already applied (skipped)
  •  books  already applied (skipped)

Applied 0, skipped 2.
```

### 5. Check status and the data

```console
$ peng seed status
  status   version          name             applied_at
  ──────   ──────────────   ──────────────   ─────────────────────
  ✓        20260801001000   authors          2026-08-01 09:00:00 UTC
  ✓        20260801001100   books            2026-08-01 09:00:01 UTC

2 seed(s) — 2 applied, 0 pending.

$ peng status
  ...
3 migration(s) — 3 applied, 0 pending.

$ peng query books_by_author --slug=ted-chiang
  title                            published
  ───────────────────────────────  ─────────
  Stories of Your Life and Others  2002
  Exhalation                       2019

(2 row(s))
```

### 6. Dump the schema

`peng schema dump` writes the schema as SQLite stores it (from
`sqlite_schema`; peng's own `peng_*` tables are left out) to
`peng/schema.sql`. Pass `--output` to write it elsewhere.

```console
$ peng schema dump
  ✓  Wrote peng/schema.sql
     dialect: sqlite
     head:    20260801000300
     size:    366 bytes

$ cat peng/schema.sql
-- peng:snapshot
-- peng:dialect = sqlite
-- peng:head_version = 20260801000300
...
CREATE TABLE "authors" (
    id   INTEGER PRIMARY KEY,
    name TEXT    NOT NULL,
    slug TEXT    NOT NULL UNIQUE
);

CREATE TABLE books (
    id         INTEGER PRIMARY KEY,
    author_id  INTEGER NOT NULL REFERENCES authors (id) ON DELETE CASCADE,
    title      TEXT    NOT NULL,
    published  INTEGER
);

CREATE INDEX books_author_id_idx ON books (author_id);
```

`"authors"` is quoted because SQLite rewrites a table's stored `CREATE`
statement when the table is renamed, which is what the rebuild did.

### 7. Browse it in the TUI

```sh
peng          # or: peng tui
```

`peng` with no command opens the TUI: migrations, seeds, the schema
and the named queries. It uses `peng-tui` when it is installed and
falls back to an ASCII rendering otherwise. You can ask for that
rendering directly:

```console
$ peng tui --format=ascii
┌───────────────────┐
│ main.authors      │
├───────────────────┤
│ id    INTEGER PK  │
│ name  TEXT     •  │
│ slug  TEXT     •  │
└───────────────────┘
...
Foreign keys:
  main.books(author_id)  →  main.authors(id)   ON DELETE CASCADE

2 table(s), 1 foreign key(s)
```

SQLite has one schema, `main`.

## The Go seed

`.peng/seeds/20260801001100_books/seed.go` is the entry point. For
SQLite the signature is `Run(ctx, *sql.DB)`: sqlc's SQLite output
targets `database/sql`, and its generated `New` accepts a `*sql.DB`,
`*sql.Conn` or `*sql.Tx`. The seed opens its own transaction so a
failure part-way leaves no half-seeded shelf:

```go
func Run(ctx context.Context, db *sql.DB) error {
    tx, err := db.BeginTx(ctx, nil)
    if err != nil { return err }
    defer tx.Rollback()

    q := New(tx) // sqlc-generated Queries in the same package
    for _, entry := range shelf {
        author, err := q.GetAuthorBySlug(ctx, entry.slug)
        if err != nil { return err }
        for _, b := range entry.books {
            b.AuthorID = author.ID
            if _, err := q.CreateBook(ctx, b); err != nil { return err }
        }
    }
    return tx.Commit()
}
```

The seed-runner is a separate process. peng passes it the database in
`PENG_DSN`, already normalized to an absolute path with peng's
connection settings:

```
file:/abs/path/bookshelf.db?_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_txlock=immediate
```

So foreign keys are on in the seed too: inserting a book whose
`author_id` matches no author fails with `FOREIGN KEY constraint
failed`, peng reports the error, and the seed stays pending. peng
records a seed in `peng_seeds` only after `Run` returns nil.

## The table rebuild

`ALTER TABLE ... ADD COLUMN` cannot add a `NOT NULL` column without a
default, or a `UNIQUE` one, so `add_author_slug` rebuilds `authors`:
create `authors_new`, copy the rows, drop `authors`, rename. Its first
line is a directive:

```sql
-- peng:foreign_keys off
```

peng keeps foreign keys on for every connection, and with foreign keys
on, `DROP TABLE authors` first deletes every author, which cascades to
every book. With the directive, peng runs the migration with
`foreign_keys=OFF`, checks `PRAGMA foreign_key_check` before
committing (the migration fails if it added a violation), and turns
foreign keys back on afterwards. The `down` file is a rebuild too and
carries the same directive.

To see it work on real data, revert and reapply the rebuild after
seeding. The books are still there:

```console
$ peng down
  ✓  Reverted 20260801000300_add_author_slug

$ peng up --no-preview
  ✓  20260801000300_add_author_slug

Applied 1 migration(s).

$ peng query books_by_author --slug=ursula-k-le-guin
  title                      published
  ─────────────────────────  ─────────
  A Wizard of Earthsea       1968
  The Left Hand of Darkness  1969
  The Dispossessed           1974

(3 row(s))
```

Migrations without the directive run with foreign keys on, so
`ON DELETE CASCADE` and `SET NULL` keep working inside them.

## Starting over

```sh
rm bookshelf.db bookshelf.db.peng-lock
```

## Tests

`cli/sqlite_e2e_test.go` (`TestSQLiteE2E_Example05`) copies this
directory to a temporary one and runs the steps above with the real
peng binary, so a change that breaks this walkthrough fails the test
suite.
