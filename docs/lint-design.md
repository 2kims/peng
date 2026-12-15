# peng-lint: design

How `peng-lint` (`peng-lint/`) is built, and why. The user guide is
[lint.md](lint.md).

## Decisions

Made with the maintainer, December 2026.

- **A product for anyone's migrations**, not a check for peng's own
  repository. It lints any project's SQL files. In a peng project it also
  knows peng's rules ("peng mode").
- **A standalone binary, `peng-lint`, in Rust**, plus `peng lint`, a thin
  Go wrapper that runs the sibling binary (`cli/lint.go`), as `peng tui`
  runs `peng-tui`.
- **Not part of the Electron engine.** `peng-lint/` is its own Cargo
  project, with its own `rust-toolchain.toml` and `Cargo.lock`, like
  `peng-tui/`, and not a member of the `rs/` workspace. squawk raises its
  minimum Rust version often (2.68 needs 1.94, 2.75 needs 1.100), while
  `rs/` is pinned behind the engine's verifier and size budgets. Keeping
  the projects apart means a squawk upgrade never moves the engine's
  toolchain, and nothing of the linter can reach peng-node or
  peng-migrate.
- **Postgres behaves exactly like squawk.** No engine change: Postgres
  migrations still run in one transaction each, and there is no
  `-- peng:transaction off` directive. Outside peng mode the output is
  squawk's. In peng mode the index rules keep their names and triggers,
  but their advice no longer suggests `CONCURRENTLY`.
- **Configuration** lives in `.peng-lint.toml`, which takes squawk's keys
  plus `dialect` and `sqlite_version`. A `.squawk.toml` is read as a
  fallback and means Postgres.
- **The dialect is never guessed.** Without `--dialect`, a peng project, a
  `dialect` key or a `.squawk.toml`, peng-lint exits 2.
- **Versioning:** peng-lint ships with peng's tag (`PENG_LINT_VERSION` in
  the release build).
- **squawk upgrades** arrive through Renovate (`renovate.json`, squawk's
  crates only) and are gated by the differential test below.

## Postgres: squawk's linter

squawk publishes its parser and linter as crates (`squawk-syntax`,
`squawk-linter`; Apache-2.0 OR MIT). `postgres.rs` calls
`Linter::with_rules(include, exclude)` with squawk's settings
(`pg_version`, `assume_in_transaction`), and converts its violations.
Everything else squawk does, including ignore comments, happens inside
squawk.

Additions, none of which changes squawk's findings:

- `peng-lint-ignore`, `-ignore-file` and `-disable-assume-in-transaction`
  are rewritten to squawk's keywords before parsing. Each alias is three
  bytes longer than its keyword, and the padding goes before the keyword,
  so every offset is unchanged and squawk parses the comment as it would
  its own.
- An ignore comment may name peng-lint's own rules. squawk reports those
  as `unused-ignore`, and peng-lint drops exactly those reports.
- Peng mode: `peng-concurrently-in-transaction`, and the index advice.

`tests/squawk_differential.rs` runs the squawk CLI of the pinned version
and peng-lint on every fixture, with and without
`--assume-in-transaction` and with `--pg-version 10`, and requires the
same rule, position, message and help for every finding. CI installs that
CLI from npm at the version in `Cargo.toml`, so a Renovate bump brings
the matching CLI with it.

## SQLite: peng-lint's own engine

squawk has no SQLite support. `sqlite/` has:

- **`lex.rs`**, a tokenizer and statement splitter that is the engine
  validator's, ported exactly (`splitStatements` in `sqlite/validate.go`).
  That includes trigger bodies, `CASE … END` inside them, and columns
  named `begin` or `end`.
- **`replay.rs`**, an in-memory database on the engine's pinned rusqlite
  (`=0.43.0`, SQLite 3.54.1), with the engine's compile options
  (`peng-lint/.cargo/config.toml`; a test keeps them identical to
  `rs/.cargo/config.toml`). An authorizer refuses ATTACH and DETACH,
  which also stops VACUUM INTO. A progress handler stops a statement
  after a fixed budget. `load_extension` is compiled out.
- **`mod.rs`**, the rules. Each statement is checked from its tokens,
  then replayed. Replay errors map to specific rules by SQLite's message.
  Rules about existing rows are token rules, because the scratch tables
  are empty: SQLite 3.54 adds a `NOT NULL` column without a default to an
  empty table, and fails only when the table has rows.

**Tokens, checked against SQLite's grammar.** The rules read statements
from tokens, which carry the source positions findings need. A parser was
evaluated as a replacement (December 2026):

| | A production app's migrations and queries | Modern SQLite syntax (27 statements) | Positions | Binary |
|---|---|---|---|---|
| `sqlite3-parser` 0.17 (SQLite's Lemon grammar) | all parsed | all parsed | errors only | +134 KiB |
| `sqlparser` 0.64 (DataFusion, SQLite dialect) | 18% rejected | 4 rejected | yes | +1.3 MiB |

`sqlparser` rejects ordinary SQLite (`NOT GLOB`, FTS5 options, `TEMP
TRIGGER … WHEN NOT EXISTS`, `PRAGMA x = OFF`, `MATERIALIZED`).
`sqlite3-parser` accepts everything, but its tree has no positions. So the
tokens stay, and `sqlite3-parser` is a dev-dependency used as an oracle:
`sqlite/oracle_tests.rs` checks, statement by statement, that the token
code reads the same shape as SQLite's grammar (what an `ALTER TABLE` does
and to which table, which table a `CREATE` or `DROP` names, whether an
`UPDATE` or `DELETE` has a `WHERE` of its own, which table an `INSERT`
writes to), on
`tests/fixtures/sqlite/shapes.sql` and on any directories in
`PENG_LINT_ORACLE_SQL`. On the real-world corpus (below) they agree on
every statement SQLite accepts, and a planted bug (a subquery's `WHERE`
taken for the statement's) fails the test. A second oracle checks what
`sqlite-query-unindexed-lookup` reads from each query: the names the plan
may show for its tables (aliases, table-valued functions, `UPDATE OR …`)
and the columns looked up by a parameter in a `WHERE` or `ON`, not the
comparisons in result columns, `SET` values or `ORDER BY`.

Files replay in the tools' order: peng migrations by version string, then name (peng's `collect`); other files by the number their name starts with, then name. `X.down.sql` comes right after `X.up.sql`.
dbmate and goose files are split at their down markers. Down parts run in
a savepoint that is rolled back. With `--since`, unchanged files replay
as context and get no findings. If a context file fails, replay stops for
the rest of the run, with a note on stderr, rather than reporting
knock-on failures in files the change did not touch.

## New tables

The breaking-change rules (renames, drops, `ADD COLUMN` that needs
existing rows to be empty) skip tables that have never shipped: created
earlier in the same file, or, with `--since`, in a file added in the
change. `--since` asks git for each changed file's status (`--name-status`):
added, copied and untracked files are new; modified, renamed and retyped
files existed before. Replay carries the set of new tables from file to
file in replay order, and a rebuild (a rename onto a name dropped earlier
in the file) does not make the table new.

Columns are tracked the same way, as `table`/`column` pairs in the same
set: `ADD COLUMN` and the target of `RENAME COLUMN` are new, and a rename
whose old name is added again later in the file is a swap. A down
migration starts from what its up made new.

## Checks SQLite only does later

Some mistakes pass `CREATE` and fail on a later write, so replay alone
cannot see them. Two checks ask SQLite directly:

- **Foreign keys**, against the final schema: `PRAGMA foreign_key_check`
  reports a key it cannot enforce ("foreign key mismatch"), and each key of
  that table is then checked alone, on a throwaway child table inside a
  savepoint, to name the broken one. A parent table that does not exist is
  checked with the schema. The same pass reports unindexed child keys.
- **Double-quoted strings**: each replayed statement, and each sqlc query,
  is prepared again with `SQLITE_DBCONFIG_DQS_DML` and `_DDL` off. SQLite's
  error points at the word. It is rewritten as a string, and the statement
  is prepared again until it passes. Nothing runs.

- **Unique indexes on tables the migration changes**: inside a savepoint,
  replay empties the table and inserts pairs of rows built to collide
  (equal except where a unique key forces them apart, with NULL variants
  per nullable column). It runs the file's writes to the table (UPDATE,
  DELETE, INSERT, REPLACE), then the index without its WHERE. If the
  writes leave no rows, the probe is inconclusive. If the index builds, old rows cannot make it fail. A CHECK
  that a made-up value breaks is retried with the literals of the check
  SQLite names. Without replay, the probe uses a shadow schema: every
  statement runs on a second scratch database, failures skipped, no
  findings. A statement that runs too long there stops the shadow.
- **Non-constant defaults**: a parenthesized `ADD COLUMN … DEFAULT (…)` is
  run by SQLite on a one-row scratch table; only its "non-constant
  default" error reports it (`(0)` and `('x')` are constants).

Rules that depend on the data in production (`sqlite-unique-index-on-existing-table`,
`sqlite-add-column-not-null-without-default`) are token rules, because replay's tables
are empty.

## sqlc projects

`--sqlc` reads sqlc's config (`sqlc.rs`; version 1 or 2, YAML or JSON)
and lints one group of files per entry. For SQLite entries,
`sqlite/queries.rs` prepares every query (never runs it) on the replay
database once the schema is replayed, after rewriting sqlc's macros
(`sqlc.arg`, `sqlc.narg` and `sqlc.slice` to `?`, `sqlc.embed(t)` to
`t.*`). A query is reported at its `-- name:` line. A schema file shared
by entries is linted once and replayed as context after that. Queries
are always all checked, even with `--since`: a changed migration breaks
unchanged queries. A project whose migration tool has its own "foreign
keys off" first line (as peng has `-- peng:foreign_keys off`) names it in
`foreign_keys_off_directive`.

## Peng mode

Peng mode applies per file: to the files in the project's migrations directory, not to other SQL linted from inside the project. `peng.rs` finds `.peng/peng.yaml` above the current directory. It reads
the top-level `dialect` and `migrations_dir` as peng does: an empty
dialect means Postgres, and the migrations directory is relative to the
project root. The peng-* rules use the engine's own code from
`rs/peng-core` (a path dependency) wherever the engine has a rule:

- `parse_filename` for file names and pairs;
- `is_effectively_empty` for empty up files and forward-only down files;
- `foreign_keys_directive_mode` for the directive;
- `validate_migration_sql`, run per statement, for
  `peng-migration-rejected`.

A test runs every case in the engine's validator corpus
(`corpus/vectors/validator`). In peng mode the lint must flag each
statement the engine refuses, at the same place, and nothing in files the
engine accepts. One case is listed as a known difference: the engine does
not count newlines inside a blob literal, so it reports a different line
number for the same statement.

## Testing and CI

`.github/workflows/peng-lint.yml` runs:

- fmt, clippy, and the tests with the squawk differential required;
- builds and tests on Linux, macOS and Windows, x64 and arm64, reporting
  binary sizes;
- the GitHub Action from the checkout, against a clean and a failing
  fixture;
- the real-world corpus: public projects with SQLite migrations or sqlc
  queries, pinned in `peng-lint/tests/corpus/projects.toml`, linted as their
  tools run them. Every finding was reviewed by hand
  (`tests/corpus/REVIEW.md`); any change in what is reported fails until it
  is reviewed and the expected files are blessed. Each false positive found
  there became a fix with a regression test. The grammar oracle then reads
  the same files.

`peng-lint/build.rs` fails the build when `LIBSQLITE3_FLAGS` is not the
value in `peng-lint/.cargo/config.toml`, which cargo reads only when it runs
in `peng-lint/`. Without it, a build from elsewhere (or `cargo install
--git`) would link a stock SQLite and lint against it with no warning.

The release workflow builds `peng-lint` on the same four targets as
`peng-tui`, and goreleaser puts it in the archive and the Homebrew cask
next to `peng`.
