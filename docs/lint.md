# Linting migrations: peng-lint

`peng-lint` checks SQL migrations before they run, for Postgres and SQLite.
It flags statements that lock busy tables, break code that is already
deployed, or fail when they reach the database. Run it in CI on every pull
request, or before you commit a migration.

- **Postgres:** the rules are [squawk](https://squawkhq.com/docs/rules)'s.
  peng-lint runs squawk's own linter library, so findings, messages,
  `.squawk.toml` files and `-- squawk-ignore` comments are the same as
  squawk's.
- **SQLite:** the rules are peng-lint's own. peng-lint replays the
  migrations, in order, on a scratch in-memory database built like peng's
  engine (SQLite 3.54.1), so it knows the schema each statement runs
  against and catches statements SQLite rejects.
- **peng projects:** with a `.peng/peng.yaml`, peng-lint also knows how
  peng runs the files in its migrations directory (one transaction per file, the `-- peng:` directive,
  up/down pairs) and uses the engine's own validator, so the lint refuses
  what `peng up` refuses.

It works on any project's SQL files: peng, golang-migrate, dbmate, goose,
Flyway, Rails `structure.sql`, or plain files.

## At a glance

What the SQLite rules catch (Postgres: see squawk's rules):

| Kind | Examples |
|---|---|
| Statements that fail | syntax errors; `ADD COLUMN … NOT NULL` with no default, or with a non-constant default, on a table that has rows; statements that fail inside a transaction |
| Data loss and breaking changes | dropping or renaming a table or column that has shipped; a table rebuild that cascade-deletes rows while foreign keys are on |
| Schema mistakes | foreign keys with no index on their child columns; foreign keys SQLite cannot enforce; primary keys that accept NULL; double-quoted strings |
| Risks that depend on production data | a unique index on a table that has rows, which fails if two rows share a value |
| Queries (with `sqlc`) | queries that fail against the schema; opt-in: lookups that scan a whole table, `UPDATE` or `DELETE` with no `WHERE` |

The full list, with one page per rule, is under [Rules](#rules).

How the SQLite checks work:

- **Replay.** The migrations run, in order, on a scratch in-memory
  database. Each statement is checked against the schema it really runs
  on, and SQLite itself says what it rejects.
- **What has never shipped is exempt.** Tables and columns created earlier
  in the same file, or (with `--since`) in a migration new in the change,
  have no rows and no readers yet. Dropping, renaming or indexing them is
  not reported ([details](#tables-and-columns-that-have-never-shipped)).
- **The final schema.** After the last migration, foreign keys are checked
  against the schema the migrations leave behind.
- **Probes for what an empty database cannot show.** Replay's tables are
  empty, so a unique index always builds there. For a unique index on a
  table the migration changed, peng-lint inserts rows built to collide,
  runs the migration's own writes to that table, then the index, all in a
  transaction it rolls back. If the index still builds, the old rows
  cannot make it fail, and nothing is reported. A `DELETE` that removes
  duplicates first therefore passes, and `UPDATE t SET n = 7` before a
  unique index on `n` is reported.
- **`--fix`** applies the safe fixes, such as `NOT NULL` on a primary key
  or the missing index on a foreign key, to files that have not shipped
  ([Fixes](#fixes)).

## Install

`peng-lint` ships next to `peng` in the release archives, the install
script and the Homebrew cask (see the [README](../README.md#install)).
`peng lint …` runs it with the same arguments. To build it from source:

```sh
cd peng-lint && cargo build --release   # target/release/peng-lint
```

Build it from inside `peng-lint/`: cargo reads `peng-lint/.cargo/config.toml`,
which builds SQLite with the engine's options, only from there. The build
stops with an explanation otherwise, so `cargo install --git` does not
work.

## Usage

```sh
peng lint                                   # in a peng project: its migrations
peng-lint --dialect postgres db/migrations  # any project: a directory, files or globs
peng-lint --dialect sqlite --since origin/main migrations
cat m.sql | peng-lint --dialect postgres -
```

| Exit code | Meaning |
|---|---|
| 0 | no findings |
| 1 | findings |
| 2 | usage, configuration or I/O error (nothing was linted) |

A path that matches no file is an error, and so is a run whose exclusions
remove every file, so a typo cannot turn into a passing CI job. Use
`--no-error-on-unmatched-pattern` when an empty match is expected.

### Lint only what a pull request changes

`--since <git ref>` lints only the files added or changed since the merge
base with that ref: committed, staged, unstaged and untracked (not
ignored). Migrations that are already applied in production then never
fail a build. For SQLite, the unchanged files are still replayed as
context, so a new migration is checked against the schema the old ones
built.

In CI, check out enough history to find the merge base
(`actions/checkout` with `fetch-depth: 0`).

### Tables and columns that have never shipped

Renaming or dropping a column, dropping a table, or adding a `NOT NULL`
column only breaks something on a table that exists in production, with
rows in it and running code that uses it. For SQLite, peng-lint does not
report these changes on a table that has never shipped:

- a table created earlier in the same file (as squawk does for
  Postgres);
- with `--since`, a table created in a migration added in the change. A
  modified migration (it existed at the merge base) may have shipped, so
  its tables are not new;
- in a down migration, a table its up migration created (in the paired
  `.up.sql`, or in the same file's up section).

Columns are handled the same way. Dropping or renaming a column is not
reported when that column was added, or renamed into, earlier in the same
file, in a new migration, or in the down migration's up. A column swap
keeps the column's name, so it is not reported either: rename `c` to
`c_old`, add `c` back with a new type, copy, then drop `c_old`.

The rules this covers are `renaming-table`, `renaming-column`,
`ban-drop-column`, `ban-drop-table`,
`sqlite-add-column-not-null-without-default`,
`sqlite-add-column-non-constant-default`,
`sqlite-unique-index-on-existing-table`, and the opt-in
`sqlite-index-on-existing-table` and `sqlite-backfill-in-migration`. A table rebuilt under its old
name (create `x_new`, copy, drop `x`, rename `x_new` to `x`, or rename `x`
to `x_old`, create `x`, copy, drop `x_old`) holds the old rows, so it is
not new. Rules about statements SQLite rejects, and
`sqlite-foreign-key-without-index`, still apply to new tables.

### The dialect

peng-lint uses the first of:

1. `--dialect postgres|sqlite`
2. the peng project's `dialect` (peng.yaml)
3. `dialect` in `.peng-lint.toml`
4. `postgres`, when the config file is a `.squawk.toml`

Otherwise it stops with exit code 2. It never guesses, because linting
SQLite with Postgres rules gives misleading results.

### Reporters

`--reporter` selects the output: `tty` (the default, with source
snippets), `gcc` (one line per finding), `json`, `github` (workflow
commands, which show as annotations on the pull request), `gitlab` (a
Code Quality report) or `sarif` (SARIF 2.1.0, for GitHub code scanning).
Lines and columns are 1-based; columns count characters. In GitHub
Actions, the `github` and `sarif` reporters give paths from the
repository root (`$GITHUB_WORKSPACE`), which is how GitHub matches them to
files, wherever peng-lint runs from. Like squawk, the
tty reporter also prints GitHub annotations when it runs in GitHub
Actions (turn that off with `PENG_LINT_DISABLE_GITHUB_ANNOTATIONS=1`).

The JSON document is versioned:

```json
{
  "version": 1,
  "tool": { "name": "peng-lint", "version": "X.Y.Z", "squawk_linter": "2.75.0" },
  "summary": { "files_checked": 3, "files_with_violations": 1, "violations": 2 },
  "violations": [
    {
      "file": "db/m/002.sql", "rule": "ban-drop-table", "level": "warning",
      "message": "…", "help": "…", "docs_url": "…",
      "line": 4, "column": 1, "line_end": 4, "column_end": 21,
      "offset": 57, "offset_end": 77, "fix": null
    }
  ]
}
```

`offset` values are bytes into the file as it is on disk (a UTF-8 BOM
counts); `fix`, when squawk offers one, lists edits at the same offsets.
Adding a field is not a breaking change; `version` goes up if a field
changes meaning or is removed. `level` is `error` for a file that does
not parse (no rules ran on it) and `warning` for everything else.

## Configuration

peng-lint reads the nearest `.peng-lint.toml` at or above the current
directory, or `--config FILE`. At each directory a `.peng-lint.toml` wins
over a `.squawk.toml`, which is read with squawk's keys, so a squawk
project switches with no setup.

```toml
dialect = "sqlite"                  # postgres | sqlite
excluded_rules = ["prefer-robust-stmts"]
included_rules = ["prefer-strict-tables"]   # opt-in rules
excluded_paths = ["db/migrations/legacy/*"]
pg_version = "14"                   # Postgres: the oldest version to support
sqlite_version = "3.37"             # SQLite: flag newer syntax
assume_in_transaction = true        # the tool runs each file in a transaction
foreign_keys_off_directive = "-- migrate: foreign keys off"  # SQLite, see below
foreign_keys = "off"                # SQLite: the tool runs every migration with foreign keys off
sqlc = "sqlc.yaml"                  # lint what sqlc.yaml lists when no PATH is given
```

Unknown keys and unknown rule names are errors in `.peng-lint.toml`.
Command-line flags replace the file's lists (`--exclude`, `--include`,
`--exclude-path`), as in squawk. Rule names from both dialects are
accepted everywhere, so one config can serve a repository with both.

`--list-rules` lists every rule with its dialect; `--explain RULE` says
what it checks and links its documentation.

## Fixes

Some findings carry a fix: the edit that resolves them. The terminal
reporter shows it as a patch, and the JSON reporter lists its edits, with
`"safe": true` or `false`.

`peng-lint --fix` applies the safe fixes to the files, then lints them
again and reports what is left. A safe fix is mechanical and keeps the
migration's intent:

| Rule | Fix |
|---|---|
| `sqlite-foreign-key-without-index` | adds `CREATE INDEX IF NOT EXISTS …` after the statement |
| `sqlite-double-quoted-string` | `"active"` → `'active'` (in migrations and in sqlc query files) |
| `sqlite-primary-key-allows-null` | adds `NOT NULL` to the column, except in a table rebuild, where copied rows may hold NULL keys |
| `sqlite-table-rebuild-with-foreign-keys-on` | puts the foreign-keys-off directive on the first line: `-- peng:foreign_keys off` in a peng project, else your `foreign_keys_off_directive` (with neither, there is no fix) |
| `sqlite-not-allowed-in-transaction` | removes `BEGIN`, `COMMIT` and `END` (the line, when the statement is alone on it); not `ROLLBACK`, `SAVEPOINT` or `RELEASE`, which change what the migration does |
| `peng-directive-typo` | `-- peng:foreign_keys off strict` → `off-strict` |

Other fixes are shown but never applied, because they change behavior or
are a judgement call: `peng-down-not-a-marker` (it turns the file into
`--` comments, so `peng down` refuses the migration instead of running it)
and squawk's own fix suggestions for Postgres.

**Only migrations that have not shipped are edited.** A migration that
has already run is never run again, so an edit to it reaches no database
that ran it (and peng would also report its changed checksum as drift).
`--fix` therefore edits only files added in the change (`--since <ref>`)
or named on the command line, never files it reached through a
directory, a glob or `sqlc.yaml`, and it says which files with fixes it
left alone:

```sh
peng-lint --fix --since origin/main          # the migrations this branch adds
peng-lint --fix db/migrations/0084_new.sql   # one file, by name
```

## Ignoring a finding

squawk's comments work in both dialects, and so do `peng-lint-` spellings:

```sql
-- squawk-ignore ban-drop-column -- the column was never read
ALTER TABLE users DROP COLUMN legacy;

-- peng-lint-ignore-file sqlite-type-affinity-surprise
```

- `-- squawk-ignore rule, rule` (or `peng-lint-ignore`) covers findings
  that start on the comment's line or the next one. It must name rules.
- `-- squawk-ignore-file [rule, …]` (or `peng-lint-ignore-file`) covers
  the whole file; with no names, every rule.
- `-- squawk-disable-assume-in-transaction` (or
  `peng-lint-disable-assume-in-transaction`) turns assume_in_transaction
  off for one file. In a peng project, peng still runs the file in a
  transaction, so `peng-concurrently-in-transaction` still applies.

An unknown rule name in one of these comments is reported as
`unused-ignore`.

## Transactions and indexes (Postgres)

Most tools run each migration file in a transaction. Set
`assume_in_transaction = true` (or `--assume-in-transaction`) when yours
does, and squawk's rules account for it; peng projects do this
automatically.

squawk asks for `CREATE INDEX CONCURRENTLY`, which cannot run inside a
transaction. In a peng project, where every migration runs in one:

- `require-concurrent-index-creation` and `-deletion` still flag a plain
  `CREATE INDEX` or `DROP INDEX` on an existing table, but their advice is
  a short `lock_timeout`, or building the index outside peng first (with
  `CONCURRENTLY IF NOT EXISTS`) so the migration is a no-op;
- `peng-concurrently-in-transaction` flags every `CONCURRENTLY`, including
  in a file with a single statement, which squawk assumes runs outside a
  transaction.

## SQLite: replay

Each statement is run on the scratch database after the earlier ones, in
the order the tools apply them: in a peng project by version, then name
(as peng does); elsewhere by the number a file name starts with (as
golang-migrate, goose and dbmate do, so `10_b.sql` follows `2_a.sql`),
then name. A `X.down.sql` runs right after its `X.up.sql` and is rolled
back, and dbmate (`-- migrate:down`) and goose (`-- +goose Down`) down
sections are rolled back the same way, so down migrations are checked
against the schema their up migration built. Diesel's layout, a directory
per migration with `up.sql` and `down.sql` in it, is read the same way.

With `assume_in_transaction`, a file that tells its tool to run it outside
a transaction is treated as running outside one: sqlx's `-- no-transaction`
on the first line, goose's `-- +goose NO TRANSACTION`, or dbmate's
`transaction:false` on its `-- migrate:up` line.

- Only the first failing statement in a file is reported
  (`sqlite-statement-fails`, or a more specific rule); later failures are
  usually knock-on effects.
- If a file that is only context (unchanged since `--since`) fails, replay
  is turned off for later files, with a note on stderr, and their findings
  come from the token rules alone.
- Replay never touches files: ATTACH, DETACH, VACUUM and PRAGMA statements
  are not executed, ATTACH is refused, `load_extension` is compiled out,
  and a statement that runs too long is stopped.
- The scratch tables are empty, so failures that depend on existing rows
  (adding a `NOT NULL` column without a default, a non-constant default)
  have their own token rules.
- Extensions that peng's SQLite does not include (spatialite, for example)
  fail in replay; exclude `sqlite-statement-fails` or use `--no-replay`.

## sqlc projects: migrations and queries

`--sqlc sqlc.yaml` (or `sqlc = "sqlc.yaml"` in `.peng-lint.toml`) lints
what an sqlc config lists. Each entry is linted in its engine's dialect
(`sqlite` or `postgresql`; others are skipped), with its schema files as
the migrations. For SQLite entries, every query in the entry's query
files is then prepared, without running, against the schema the
migrations build, so a query that a migration broke is reported as
[`sqlite-query-fails`](lint/rules/sqlite-query-fails.md) before the app
runs it.

```sh
peng-lint --sqlc sqlc.yaml
peng-lint --sqlc sqlc.yaml --since origin/main   # changed migrations; every query
```

- Paths in sqlc.yaml are relative to it. A schema file shared by several
  entries is linted once; a query file is checked once.
- `--since` narrows the migrations that are linted. Queries are always all
  checked, because a changed migration can break a query that did not
  change.
- A schema may declare SQLite's own tables for sqlc to type queries that
  read them (`CREATE TABLE sqlite_master (…)`, `CREATE TABLE
  pragma_table_info (…)` for a real pragma). Replay skips those
  declarations, since the tables already exist, and checks the queries
  against the real ones.
- An entry whose schema files are all in `excluded_paths` is skipped with
  its queries.
- `--dialect` keeps only the entries of that dialect.

## Your migration tool's foreign-key directive (SQLite)

Some migration tools, like peng with `-- peng:foreign_keys off`, run a
file with foreign keys off when its first line says so, which is what a
table rebuild needs. Tell peng-lint your tool's line, and
`sqlite-table-rebuild-with-foreign-keys-on` treats files that start with
it as running with foreign keys off:

```toml
foreign_keys_off_directive = "-- migrate: foreign keys off"
```

## CI

### GitHub Actions

```yaml
name: lint migrations
on: pull_request
jobs:
  peng-lint:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v5
        with:
          fetch-depth: 0          # --since needs the merge base
      - uses: 2kims/peng/peng-lint@vX.Y.Z   # a peng release tag
        with:
          paths: db/migrations    # omit in a peng project
          args: --dialect postgres
```

On a pull request the action lints the files changed since the base
commit and reports findings as annotations. Inputs: `version`, `paths`,
`since` (`none` lints everything), `reporter` (default `github`), `args`,
`working-directory`, and `binary` (a peng-lint already on the runner).

### GitLab CI

```yaml
peng-lint:
  script:
    - peng-lint --reporter gitlab --since "origin/$CI_MERGE_REQUEST_TARGET_BRANCH_NAME" db/migrations > gl-code-quality.json
  artifacts:
    reports:
      codequality: gl-code-quality.json
    when: always
```

### pre-commit

```yaml
- repo: local
  hooks:
    - id: peng-lint
      name: peng-lint
      entry: peng-lint --dialect postgres
      language: system
      files: ^db/migrations/.*\.sql$
```

## Rules

squawk's Postgres rules are documented at
[squawkhq.com/docs/rules](https://squawkhq.com/docs/rules). peng-lint
also implements `ban-drop-table`, `ban-drop-column`, `renaming-table` and
`renaming-column` for SQLite, under squawk's names, so one exclusion
covers both dialects. In SQLite, the drop and rename of a table rebuild
(create the new table, copy, drop the old one, rename the new one) are not
reported.

### SQLite

| Rule | Flags |
|---|---|
| [sqlite-statement-fails](lint/rules/sqlite-statement-fails.md) | a statement that fails on replay |
| [sqlite-add-column-not-null-without-default](lint/rules/sqlite-add-column-not-null-without-default.md) | `ADD COLUMN … NOT NULL` without a default |
| [sqlite-add-column-unsupported-constraint](lint/rules/sqlite-add-column-unsupported-constraint.md) | `ADD COLUMN` with `PRIMARY KEY` or `UNIQUE` |
| [sqlite-add-column-non-constant-default](lint/rules/sqlite-add-column-non-constant-default.md) | `ADD COLUMN` with a `CURRENT_*` or parenthesized default |
| [sqlite-drop-column-unsupported](lint/rules/sqlite-drop-column-unsupported.md) | `DROP COLUMN` that SQLite refuses |
| [sqlite-table-rebuild-with-foreign-keys-on](lint/rules/sqlite-table-rebuild-with-foreign-keys-on.md) | dropping a referenced table with foreign keys on |
| [sqlite-not-allowed-in-transaction](lint/rules/sqlite-not-allowed-in-transaction.md) | transaction control, VACUUM, ATTACH, PRAGMAs that fail in a transaction |
| [sqlite-vacuum-in-migration](lint/rules/sqlite-vacuum-in-migration.md) | VACUUM |
| [sqlite-type-affinity-surprise](lint/rules/sqlite-type-affinity-surprise.md) | `STRING`, `POINT` and other misleading type names |
| [sqlite-bound-parameter](lint/rules/sqlite-bound-parameter.md) | `?`, `:name`, `@name`, `$name` |
| [sqlite-foreign-key-without-index](lint/rules/sqlite-foreign-key-without-index.md) | a foreign key whose child columns have no index |
| [sqlite-foreign-key-mismatch](lint/rules/sqlite-foreign-key-mismatch.md) | a foreign key to a parent key that is not unique, or to a missing table |
| [sqlite-double-quoted-string](lint/rules/sqlite-double-quoted-string.md) | `"text"` that SQLite reads as a string only because no column has that name |
| [sqlite-primary-key-allows-null](lint/rules/sqlite-primary-key-allows-null.md) | a primary key that accepts NULL |
| [sqlite-unique-index-on-existing-table](lint/rules/sqlite-unique-index-on-existing-table.md) | `CREATE UNIQUE INDEX` on a table that has rows, which fails on duplicates |
| [sqlite-index-on-existing-table](lint/rules/sqlite-index-on-existing-table.md) (opt-in) | an index build on a shipped table, which blocks writers |
| [sqlite-backfill-in-migration](lint/rules/sqlite-backfill-in-migration.md) (opt-in) | `UPDATE`/`DELETE` of a shipped table in a migration |
| [sqlite-query-fails](lint/rules/sqlite-query-fails.md) | a query (`--sqlc`) that does not prepare against the schema |
| [sqlite-query-unindexed-lookup](lint/rules/sqlite-query-unindexed-lookup.md) (opt-in) | a query that scans a table to find rows by a parameter |
| [sqlite-query-unbounded-write](lint/rules/sqlite-query-unbounded-write.md) (opt-in) | an `UPDATE`/`DELETE` query with no `WHERE` |
| [sqlite-requires-version](lint/rules/sqlite-requires-version.md) | syntax newer than `sqlite_version` |
| [prefer-strict-tables](lint/rules/prefer-strict-tables.md) (opt-in) | `CREATE TABLE` without `STRICT` |
| [prefer-without-autoincrement](lint/rules/prefer-without-autoincrement.md) (opt-in) | `AUTOINCREMENT` |

### peng projects

| Rule | Dialect | Flags |
|---|---|---|
| [peng-concurrently-in-transaction](lint/rules/peng-concurrently-in-transaction.md) | Postgres | `CONCURRENTLY` |
| [peng-down-not-a-marker](lint/rules/peng-down-not-a-marker.md) | both | a forward-only down file that `peng down` would run |
| [peng-empty-migration](lint/rules/peng-empty-migration.md) | both | an up file with no SQL |
| [peng-migration-files](lint/rules/peng-migration-files.md) | both | file names peng ignores, missing halves, duplicate versions |
| [peng-directive-invalid](lint/rules/peng-directive-invalid.md) | SQLite | a `-- peng:foreign_keys` directive peng refuses |
| [peng-directive-typo](lint/rules/peng-directive-typo.md) | SQLite | a comment that looks like a directive but is not one |
| [peng-directive-wrong-dialect](lint/rules/peng-directive-wrong-dialect.md) | Postgres | a `-- peng:` directive, which only SQLite reads |
| [peng-migration-rejected](lint/rules/peng-migration-rejected.md) | SQLite | anything else peng's validator refuses |

## Versions

peng-lint ships with peng's version. `peng-lint --version` names the
squawk-linter version it embeds; squawk upgrades arrive through Renovate
and are tested against the squawk CLI of the same version, finding by
finding, before they merge.
