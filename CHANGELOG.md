# Changelog

All notable changes to peng are documented here. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/); versions use
[Semantic Versioning](https://semver.org/).

Each release names the SQLite version that peng bundles, and an entry
says when it changes, so apps reading the same database file with another
SQLite can line up.

## [Unreleased]

## [0.4.0] — 2026-12-31

Bundled SQLite: 3.54.1, unchanged (Go engine: modernc.org/sqlite v1.64.0; Rust engine: rusqlite 0.43 bundled).

### Added

- `peng-migrate adopt --stdin` reads the migrations from standard input, as
  `up`, `down`, `status` and `drift` already do, so an app that packs its
  migrations into an archive can run `adopt` then `up` without shipping the
  folder loose. The Node shim accepts it too
  ([#26](https://github.com/2kims/peng/issues/26)).
- **Migration order file** (both engines; see
  [docs/migrations.md](docs/migrations.md#the-order-file)).
  `peng order init` writes `.peng/migrations/order`, and `up`, `down`,
  `status`, `drift` and schema snapshots then follow its order instead of
  the versions. `up` refuses migrations that are not in the file, and
  databases that did not follow it; `up --dev` and `redo --dev` apply them
  on a development database. `peng order verify` checks a branch's new
  migrations on top of the latest main, and `peng order append` adds
  merged migrations to the file in CI; the `peng-order` GitHub Action
  runs both. Apps that embed the Rust engine
  pass the file along with bundled migrations (`order` in peng-node and
  `--stdin`; `embed_migrations!` and directories include it). Not
  supported yet: `squash`, `adopt`, `peng-lint`'s replay and sqlc's
  schema order.

  Breaking for Rust code that builds a `StaticSource` by hand: it has a
  second field, the order file's content or `None`. `Options`,
  `MigrationStatus`, `Category` and `DriftKind` also gained members, which
  affects struct literals without `..Default::default()` and exhaustive
  matches (and exhaustive switches over the TypeScript unions). A custom
  `MigrationSource` that wraps a directory must implement `order()`.

### Changed

- `peng create` (also over MCP and the REST API) adds four random digits
  to the timestamp in a new migration's version, such as
  `202612281200004821`, so migrations created in the same second on
  different branches are unlikely to share a version. Existing versions
  are unaffected and sort before new ones.

## [0.3.0] — 2026-12-15

Bundled SQLite: 3.54.1 (Go engine: modernc.org/sqlite v1.64.0; Rust engine: rusqlite 0.43 bundled).

### Added

- **peng-lint**, a migration linter for Postgres and SQLite
  ([docs/lint.md](docs/lint.md)), shipped next to `peng` and run as
  `peng-lint` or `peng lint`. Run it in CI or before a commit.
  - Postgres: squawk's rules, from squawk's own linter (squawk-linter
    2.75.0, Apache-2.0 OR MIT), so findings, `.squawk.toml` and
    `-- squawk-ignore` comments match squawk's.
  - SQLite: peng-lint's own rules, checked against a replay of the
    migrations on a scratch database built like peng's (SQLite 3.54.1):
    statements that fail, `ADD COLUMN` that fails on tables with rows,
    table rebuilds that cascade-delete with foreign keys on, statements
    that fail inside a transaction, misleading type affinities, bound
    parameters, and syntax newer than a configured SQLite version. Checked
    against the final schema: foreign keys with no index on their child
    columns, and foreign keys SQLite cannot enforce (a parent key that is
    not unique, or a missing parent table). Also primary keys that accept
    NULL, double-quoted strings, and unique indexes on tables that already
    have rows. Opt-in: index builds and backfills on shipped tables.
    Breaking-change rules skip tables and columns that never shipped. Safe
    fixes are applied with `--fix`, only to migrations new in the change.
  - peng projects: the dialect and migrations directory come from
    peng.yaml, every file is linted as running in a transaction, and
    peng-* rules check file names and pairs, empty up files, forward-only
    down files that `peng down` would run, `-- peng:` directives, and
    everything peng's validator refuses (with the engine's own code).
    The index rules' advice no longer suggests `CONCURRENTLY`, which
    cannot run in peng's transaction, and `CONCURRENTLY` itself is flagged.
  - sqlc projects: `--sqlc sqlc.yaml` lints each entry's schema in its
    dialect and prepares every SQLite query against the schema the
    migrations build (`sqlite-query-fails`), so a migration that breaks a
    query is caught before the app runs it. `foreign_keys_off_directive`
    names a migration tool's own "foreign keys off" first line.
  - `--since <ref>` lints only changed files; reporters for terminals,
    gcc, JSON, GitHub annotations, GitLab Code Quality and SARIF; a GitHub
    Action (`uses: 2kims/peng/peng-lint@<tag>`).
- Docs: [running peng as an install or upgrade step](docs/install-time.md) (#14). Every release note now names the bundled SQLite version (#16).
- **SQLite support** ([docs/sqlite.md](docs/sqlite.md)). Set
  `dialect: sqlite` (or run `peng init --dialect=sqlite`) and point
  `database_url` at a file. The driver is pure Go (`modernc.org/sqlite`),
  so peng and the seed runner still build without cgo. Migrations, SQL
  and Go seeds, drift, squash, schema dump/diff/preview, `peng serve`,
  the TUI and MCP all work on SQLite; `adopt --mode=baseline` stays
  Postgres-only.
  - Each migration runs in one transaction with its bookkeeping row.
    Files containing their own `BEGIN`/`COMMIT`, `VACUUM` or
    transaction-incompatible PRAGMAs are rejected.
  - Foreign keys are on. A migration opts out for a table rebuild with
    `-- peng:foreign_keys off` on its first line; peng still fails it
    if it introduces new violations.
  - Concurrent runs are serialized by a `<database>.peng-lock` file
    lock.
  - Relative database paths resolve against the project root, and
    read-only commands never create the database file.
  - Go seeds for SQLite take `*sql.DB`.
- **Rust SQLite engine** ([docs/rust-engine.md](docs/rust-engine.md)): the
  SQLite migration engine ported to Rust (`rs/`), for apps such as
  Electron that can't ship a Go binary. A library (`peng-sqlite`),
  compiled-in migrations (`embed_migrations!`), a JSON command line
  (`peng-migrate`) and a Node-API add-on (`peng-node`). It runs the same
  migrations on the same database files as Go peng, and the two can take
  turns on one database. The specification is
  [docs/rust-compat-contract.md](docs/rust-compat-contract.md); a shared
  corpus, a Go-versus-Rust differential harness and blind acceptance
  tests check it against the Go engine.
- Rust engine: `peng-migrate --stdin` reads migrations from standard
  input as one JSON array (`[{"version", "name", "up", "down"}]`, the
  shape of peng-node's `MigrationInput[]`; `up_b64` / `down_b64` for byte
  bodies) instead of `--dir`, for apps that pack their migrations into an
  archive (#17). Checksums equal those of the same files in a directory.
  The Node shim accepts it too.
- Rust engine progress events: `peng-migrate up --progress` writes one
  JSON object per line on stderr (`lock_wait`, `lock_acquired`,
  `migration_started`, `migration_applied`) and leaves stdout unchanged;
  peng-node's `up` takes an `onProgress` callback with the same objects,
  and the library has `Migrator::up_with_progress`
  ([contract 1.1](docs/rust-compat-contract.md#11-progress-events)).
- `peng-migrate` and the Go reference CLI (pengoracle) stop gracefully on
  SIGTERM and SIGHUP as on SIGINT: the operation is cancelled, the JSON
  result is written and the exit status is 1. Before, SIGTERM killed
  `peng-migrate` with no output.
- SQLite, Go and Rust engines: `-- peng:foreign_keys off-strict`
  ([#12](https://github.com/2kims/peng/issues/12)). It runs like `off`
  but fails the migration, rolling it back, if `PRAGMA
  foreign_key_check` reports any row before commit, including orphans
  that were already there. Its `fk_violation` entries carry a new
  `existing_rows` field next to `new_rows` (which can then be 0); plain
  `off` output is unchanged. Older engines reject `off-strict` as an
  unknown directive value.
- **Opt-in `up` guards** (SQLite, Go and Rust; [docs/rust-engine.md](docs/rust-engine.md#guards-for-install-and-upgrade-time)). Defaults are unchanged.
  - `--require-dir` (`up`, `status`; `sqlite.WithRequireMigrations`,
    Rust `require_migrations`, Node `requireMigrations`) fails with
    `migrations_dir` when the migrations directory is missing or holds no
    migrations, before the database file is created.
  - `--newer error|warn` (`sqlite.WithNewer`) refuses or warns when an
    applied version is above the highest migration file: new category
    `newer_database`.
  - `--checksum-changed error|warn` (`sqlite.WithChecksumChanged`) refuses
    or warns when an applied migration's file changed (category `drift`
    with the issues). Checksums cover exact bytes, so a CRLF rewrite
    counts as a change.
  - With `warn`, `up`'s JSON carries a `warnings` array
    (`sqlite.WithWarnFunc` in Go).
  - `--atomic` (`sqlite.WithAtomic`) applies every pending migration in
    one transaction, so a failure applies nothing. It refuses a pending
    `-- peng:foreign_keys off` or `off-strict` migration with the new
    category `atomic_unsupported`. With `--progress`, every
    `migration_applied` event comes after the one commit.
  - `drift --exit-code` fails with category `drift` (exit 1) when drift
    finds issues; `peng drift --json --exit-code` exits 1.
- `peng.DialectFromDSN` infers the dialect from a connection string;
  `peng serve --live-dsn` uses it.
- Library: new `peng/sqlite` package; `peng.SQLRunner`,
  `peng.Describer`, `peng.Scratcher` and `peng.BaselineWrapper`
  capability interfaces. `peng.Seed`, `SeedKind` and `DiscoverSeeds`
  moved to the root package; the `pg` names remain as aliases.
- `squash create`, `squash plan` and `peng adopt` take `--version <v>`
  to set the version of the generated migration (the squashed or adopted
  baseline). It must be ASCII digits, unused, and sort above every
  existing version in byte order: the files, and for `adopt` the rows the
  database records, orphaned ones included. Without it peng generates a
  UTC timestamp, as before. A project that keeps zero-padded counters
  (`0001` … `0084`) passes `--version 0085` (#18;
  [docs/migrations.md](docs/migrations.md#versions-of-generated-migrations)).
- **Adopt a SQLite database that predates peng** (#8):
  `peng-migrate adopt --dsn … --dir … (--from-user-version | --through <version>)`,
  `adopt(options)` in `peng-node` and `sqlite.Provider.Adopt` in Go. For a
  database another runner built, it records migrations as applied with
  the checksums `up` records, without running them, so `up` applies only
  the rest and drift works. `--through <version>` (a string in every API:
  `through: '20260101120000'`, `AdoptOptions.Through`, `Adopt::Through`)
  works with any version naming, timestamps included: it adopts every
  migration that sorts at or below that version in byte order (the order
  `up` uses), and the version must be exactly one of the migrations'.
  `--from-user-version` is the counter shortcut: it adopts through the
  migration whose counter is `PRAGMA user_version` = N, and needs counter
  versions (a gapless 1..N sequence, byte order equal to numeric order:
  zero-pad unpadded `1`..`12` to one width, N not beyond the highest).
  It does nothing when the file is missing or empty (and does not create
  it), when peng already has bookkeeping rows, or when N is 0, so an
  installer can run `adopt && up` on every start. Refusals are category
  `usage` (exit 2). The output lists `adopted` in the shape of `up`'s
  `applied`.

### Changed

- **Go 1.26 is now the minimum** (`go.mod`, and the `.peng/go.mod` that
  `peng init --dialect=sqlite` writes). Go 1.25 is past end of life and
  several standard-library vulnerabilities are fixed only in 1.26. CI and
  release binaries use Go 1.26.12.
- `modernc.org/sqlite` v1.59.0 → v1.64.0 and `gofrs/flock` v0.13.0 →
  v0.13.2; both had been held back for Go 1.25.

### Fixed

- Docs: `docs/migrations.md` recommended `SELECT 'irreversible…'` for a down file that can't be reversed. That down succeeds and deletes the bookkeeping row while leaving the schema unchanged, and so does a `/* … */`-only down. The docs now recommend a down of only `--` line comments, which `down` refuses as `empty_migration` (#15).
- SQLite foreign-keys-off checks beside a `TEMP` table: when a migration
  created a `TEMP` table with the same name as a main table, the check
  read that `TEMP` table's foreign keys or primary key instead of the main
  table's, and failed the migration or checked the wrong columns. The
  check now reads them from `main`, the schema `foreign_key_check`
  reports.
- SQLite foreign-keys-off checks on a child table that declares its own
  column named `rowid`: peng looked the violating row up by that column
  instead of the real rowid, found nothing, and failed the migration
  with `sql: no rows in result set`. It now reads the row by whichever
  of `rowid`, `_rowid_` or `oid` the table leaves free; a table that
  declares all three fails with an error that says so.
- SQLite foreign-keys-off checks on `WITHOUT ROWID` tables: a parent
  named in a different case (`REFERENCES P` for table `p`) made every
  row look orphaned, and a foreign key to the implicit primary key of a
  missing parent table failed the migration with an error instead of
  reporting the rows as violations.
- SQLite: when a `-- peng:foreign_keys off` migration leaves an orphan in a
  column declared `DATE`, `DATETIME` or `TIMESTAMP`, the error now shows the
  stored value (`("2026-03-03")`) instead of the driver's time conversion
  (`("2026-03-03 00:00:00 +0000 UTC")`).
- SQLite: the migration validator no longer lets a `COMMIT` (or other
  transaction control) after a trigger slip through when the trigger body
  holds a word such as `caſe` or `begın` (with U+017F or U+0131). Unicode
  case mapping read the word as `CASE` or `BEGIN`, so the validator lost
  track of where the trigger ended and skipped every later statement;
  on `up` such a `COMMIT` ended peng's transaction and the failed
  migration stayed recorded as applied. `CREATE TRIGGER`, `CASE`, `BEGIN`
  and `END` are now recognised in ASCII only, as SQLite does. A first
  word such as `commıt` is still rejected as `COMMIT`.
- `peng up --json` and `peng down --json` now exit 1 when a migration
  fails. The JSON on stdout is unchanged and still carries the error;
  before, the command exited 0.
- Two migrations with the same version (for example `..._users` and
  `..._accounts`) are now rejected with an error naming both, instead
  of running in a random order. When several migration files are
  broken, the error now always names the lowest one.
- SQLite: a `-- peng:foreign_keys off` rebuild that changes a column's
  type no longer fails because an existing orphan's value changed from
  `42` to `'42'`. Text that prints exactly like a number is now the same
  foreign key value as that number, and error messages show it
  unquoted.
- `peng serve` no longer discards an error from a transport that fails
  while the server is shutting down. Cancellation is still treated as a
  normal exit.
- `peng create` run twice within one second no longer gives both
  migrations the same version, which made `peng up` fail on the second.
  A new migration's version is now always later than the newest
  existing one.
- `peng schema preview` no longer leaks the temporary scratch database
  when the request is cancelled, and reports a failure to drop it.
- `peng schema preview --live-dsn` now builds its scratch copy from the
  `--live-dsn` database instead of the configured one.

- The Homebrew cask metadata now declares the Apache-2.0 license (it
  still said MIT after the relicense).

## [0.2.1] — 2026-06-17

### Fixed

- The release workflow no longer fails when the
  `HOMEBREW_TAP_GITHUB_TOKEN` secret is missing: it publishes the
  GitHub release assets and skips the Homebrew tap update with a
  warning.

## [0.2.0] — 2026-06-17

### Added

- **`peng squash`** — compress a long migration history into one
  schema-dump baseline. `squash plan` previews the squash and its
  safety checks; `squash create` dumps the live schema into a
  `<version>_squashed.up.sql`, writes a placeholder `.down.sql`, and
  archives the old files under `.peng/migrations/archive/<version>/`;
  `squash mark-applied` replaces `peng_migrations` with the single
  baseline row without running its SQL. `create` and `mark-applied`
  prompt unless `--confirm` is passed. See
  [docs/migrations.md](docs/migrations.md#squashing-old-migrations).
- **Install script** — `install.sh` detects OS/arch, downloads the
  matching release archive, verifies `checksums.txt`, and installs
  `peng`, `peng-tui` and `dot` (default `$HOME/.local/bin`; `VERSION`
  and `BINDIR` overrides).
- **Homebrew cask** — `brew install --cask 2kims/tap/peng`.

### Fixed

- `peng init` works in a directory that isn't inside a Go module
  instead of asking you to run `go mod init` first.

## [0.1.0] — 2026-06-16

The first published release. It collects everything built before the
first tag; earlier drafts of this changelog numbered that work
1.0.0–1.2.1, but none of those versions were ever tagged or released.

A complete Postgres migration + seed toolkit: library, CLI, MCP
server, an interactive terminal UI (`peng tui`), a `peng serve`
IPC/HTTP server, and `peng adopt` — shipped as a single binary bundle.

### Added — `peng adopt`

- **`peng adopt`** — onboard a project that already uses
  [golang-migrate](https://github.com/golang-migrate/migrate) or
  [goose](https://github.com/pressly/goose) onto peng without touching
  the existing database. Two modes:
  - **import** — reads the source migration folder, detects the tool's
    layout, converts each migration to a peng `.up.sql` / `.down.sql`
    pair, writes them to `.peng/migrations/`, and records them in
    `peng_migrations` as already-applied (no SQL is run against the DB).
  - **baseline** — when the source can't be cleanly translated (e.g.
    goose Go migrations), dumps the live schema via `pg_dump` into a
    single `<timestamp>_baseline.up.sql`, writes it, and records it.
  - `--mode=auto` (default) picks import when possible, else falls back
    to baseline. `--mode=import` or `--mode=baseline` forces a choice.
  - `--yes` skips the confirmation prompt; `--force` proceeds on a
    non-empty migrations directory or a DB that already has rows.
- **`pg.Provider.MarkApplied`** — new method used by `peng adopt` to
  backfill `peng_migrations` with real checksums so adopted migrations
  are immediately drift-clean.

### Fixed

- `peng-tui` passes `cargo clippy --all-targets -- -D warnings`.
- `peng` (no args) in a directory without a `peng.yaml` now prints a
  helpful hint ("Run `peng init` to set up peng in this directory")
  instead of returning a raw "file not found" error.

### Changed

- License changed from MIT to Apache 2.0.

### Changed (breaking — rename from `gindog`)

**The project is renamed from `gindog` to `peng`.** Same tool, new name.
The GitHub repository moved to <https://github.com/2kims/peng> (old
`gindog` URLs redirect automatically).

- **Binaries** `gindog` → `peng` and `gindog-tui` → `peng-tui`.
- **Go module** `github.com/2kims/gindog` → `github.com/2kims/peng`.
  Library users update their import paths; `go install
  github.com/2kims/peng/cmd/peng@latest`.
- **Config** directory `.gindog/` → `.peng/` and `gindog.yaml` →
  `peng.yaml`. The scaffolded inner module is now `peng-cli`.
- **Environment variables** `GINDOG_*` → `PENG_*` (e.g.
  `GINDOG_DATABASE_URL` → `PENG_DATABASE_URL`, `GINDOG_ENV` →
  `PENG_ENV`, `GINDOG_DSN` → `PENG_DSN`).
- **Bookkeeping tables** `gindog_migrations`/`gindog_seeds` →
  `peng_migrations`/`peng_seeds`, and the advisory-lock key changes
  with them. A database previously initialized by `gindog` is not
  recognized by `peng` — rename the tables manually
  (`ALTER TABLE gindog_migrations RENAME TO peng_migrations;` and the
  same for `gindog_seeds`) to keep existing state, or re-initialize.

No behavioral changes beyond the rename.

### Added — terminal UI (`peng tui`)

- **`peng tui`** (formerly `peng schema viz`) — a ratatui-based
  explorer for your schema, migrations, and named queries. `peng`
  with no subcommand launches it. The TUI spawns its own
  `peng serve --ipc` child process and drives every live operation
  (migration status, schema preview/diff, drift, query execution,
  file-watch events) over a framed-JSON IPC channel.
- **Workspace tabs** — `Ctrl+T` opens a tab, `Ctrl+W` closes one, and
  `{` / `}` (or `F2` / `F3`, or a click on the tab bar) switch between
  them. Each tab keeps its own pane focus and selection.
- **Migration panel** — file tree on the right, migration content on
  the left.
- **Query panel** (`Shift+Q`) — a named-query runner: query list on the
  right, an editable `@param` form on the left, with a live SQL preview
  above the form. Text params are auto-quoted on substitution.

### Added — `peng serve` and named queries

- **`peng serve`** — a long-lived server exposing migration, schema,
  drift, and query operations over two independent, combinable
  transports: `--ipc` (LSP-style framed JSON on stdin/stdout) and
  `--http=<addr>` (REST). Three provider modes: `--no-db`,
  `--live-dsn`, or `peng.yaml`-based. Watches the migrations dir and
  publishes add/modify/delete events.
- **`peng query`** — run named SQL queries from `.peng/queries/`.
  `peng query list` enumerates them; `peng query <name>` runs one,
  with `--param=value` flags binding `@params`.

### Added — env loading and configuration

- **Env files are now loaded from `.peng/` as well as the project
  root.** The cwd lookup happens first (so a project-root `.env` shared
  with the rest of your stack continues to win), then `.peng/` as a
  fallback. The full priority is documented in `docs/configuration.md`.
  Process env still wins over both — the CI override contract is
  unchanged.
- **`peng init` scaffolds `.peng/peng.yaml` with `${PENG_DATABASE_URL}`** rather than `${DATABASE_URL}`. A namespaced env var dodges a
  common dev-machine foot-gun where a direnv / `.envrc` / `.zshrc` for
  another project leaves `DATABASE_URL` set and quietly hijacks peng.
  Switch back to `${DATABASE_URL}` by editing `.peng/peng.yaml` if
  you'd rather share the var with the rest of your stack.
- **`peng init` adds `.env.local` to the scaffolded `.peng/.gitignore`** so credentials don't get committed by accident.
- **`examples/collab/`** — an 18-table collaboration platform schema
  (orgs, users, teams, projects, issues with threaded comments, chat
  with threaded messages + reactions, audit log) plus a Go seed using
  [gofakeit](https://github.com/brianvoe/gofakeit) that populates
  ~8000 rows. Designed to give `peng tui` rich material —
  multiple M:N joins, two self-referencing FKs. Includes a
  one-shot-Makefile so `make demo` brings up everything end-to-end.

### Migrated

- `examples/collab/` and `examples/saas/` updated to use
  `PENG_DATABASE_URL` in `peng.yaml`, Makefile, READMEs, and
  `.env.example` files.

### Breaking changes (vs. the prototype)

This release reshaped the distribution model and the seed surface
relative to the untagged prototype. See
[docs/upgrading-from-prototype.md](docs/upgrading-from-prototype.md) for the
step-by-step migration path.

- **No per-project peng binary.** `peng init` no longer scaffolds
  `cmd/peng/main.go`. The prebuilt CLI handles every operation,
  including seed application. The MCP client config now points at the
  single `peng` binary on PATH instead of a project-local build.
- **`peng/` → `.peng/`.** All peng-managed files move under a
  dot-prefixed, self-contained Go module (`module peng-cli`). The
  parent project's `go.mod` is no longer involved.
- **`pg.RegisterSeed` and `pg.SeedFunc` removed.** Seeds are
  path-based and discovered from disk at apply time. `generator.WriteRegistry`
  and the `seeds/registry.go` codegen path are deleted with them.
- **Two seed shapes.** `peng seed create <name>` now scaffolds a
  single `.peng/seeds/<v>_<name>.sql` (SQL seed, runs inline via
  pgx). Pass `--go` for the Go-package shape under
  `.peng/seeds/<v>_<name>/`. The runner filename changes from
  `runner.go` to `seed.go`.
- **Go seed signature changes.** From
  `Run(ctx context.Context, tx pgx.Tx) error` to
  `Run(ctx context.Context, conn *pgx.Conn) error`. The seed-runner
  subprocess opens its own connection from `PENG_DSN`; seed authors
  manage their own transactions inside `Run` when atomicity matters.

### Added

- **`peng build`** — compiles the seed-runner binary at
  `.peng/bin/seed-runner` by generating a dispatcher main, running
  `go mod tidy`, then `go build` with `CGO_ENABLED=0`. Supports
  `--target os/arch` for cross-compilation so CI can build artifacts
  for Go-less runtime hosts.
- **`pg.SeedRunner` interface + `pg.WithSeedRunner` option** — lets
  the Provider dispatch Go-seed execution. The CLI wires up an
  exec-based implementation that calls the built seed-runner.
- **`pg.DiscoverSeeds(dir)`** + `pg.Seed`/`pg.SeedKind` — the
  path-based discovery API that replaces the in-process registry.
- **`pg.ErrNoSeedRunner`** — returned when a Go seed is applied
  without a configured SeedRunner.
- **`peng.SeedRunnerModule` + `peng.SeedRunnerBinName`** — exported
  constants for the `.peng/go.mod` module name and binary filename.
- **`peng seed apply` auto-rebuilds the seed-runner** when it
  detects a stale binary and `go` is on PATH (a dev-loop convenience;
  CI/prod hosts without Go get a clear error directing them to run
  `peng build` first).
- **[docs/upgrading-from-prototype.md](docs/upgrading-from-prototype.md)** —
  step-by-step upgrade guide.

### Removed

- `pg.RegisterSeed`, `pg.SeedFunc`, `pg.GlobalSeeds`,
  `pg.findSeedByName`, `pg.augmentMissingSeedError`
- `generator.WriteRegistry`, `generator/registry.go`,
  `generator/registry_test.go`
- The `peng/seeds/registry.go` scaffold step from `peng init`
- The `peng/cmd/main.go` scaffold step from `peng init`
- The `runner.go` filename convention for Go seeds


### Added — schema preview

- **`pg.Provider.SchemaPreview(ctx, liveDSN, scratchDSN)`** —
  simulates `peng up` without touching live. Mirrors the live
  database's schema AND its `peng_migrations` bookkeeping rows
  onto `scratchDSN`, captures the pre-state, applies pending
  migrations on scratch, captures the post-state, returns a unified
  diff of before vs after.
- **`peng schema preview --scratch-dsn=<dsn> [--live-dsn=<dsn>]`**
  CLI wrapper. Use for code review / PR checks: "what will running
  these migrations do?"
- **`schema_preview` MCP tool** — returns `{will_change: bool,
  diff: string}`.
- Internal: `pgDumpToString` now strips psql metacommands at the
  source so all callers (dump, diff, preview, mirror) get
  pgx-executable SQL.

### Added — schema diff

- **`pg.Provider.SchemaDiff(ctx, liveDSN, scratchDSN)`** — applies
  every migration against `scratchDSN` (must be a separate, empty
  database — peng does not create or drop it), pg_dumps both `live`
  and `scratch`, normalizes pg_dump noise (psql metacommands, SET
  statements, comments, blank lines) out, returns a unified diff.
  Empty string when the schemas match. Detects out-of-band manual
  edits to the live database.
- **`peng schema diff --scratch-dsn=<dsn> [--live-dsn=<dsn>]`** —
  CLI wrapper. Exits 0 with a "no drift" message when schemas match;
  prints the diff and exits 1 when they don't (CI-gating).
- **`schema_diff` MCP tool** — same as the CLI command; returns
  `{drift: bool, diff: string}`.
- Scoping decision: peng does NOT auto-create or drop the scratch
  database. The user provides one — common patterns: `createdb
  peng_diff_scratch && peng schema diff ...`, or point at a fresh
  testcontainers Postgres. Auto-magic for db creation/cleanup is left
  to a future enhancement.

### Added — schema snapshots (#6 from the audit)

- **`peng.Snapshot`** — a point-in-time schema dump with metadata
  (dialect, head_version, dumped_at, db_version) and SQL body.
  Snapshots are NOT migrations — they're a separate concept that
  preserves migration immutability (which #5's drift detection needs).
- **`pg.Provider.SchemaDump(ctx, dsn)`** — shells out to `pg_dump
  --schema-only` (with bookkeeping tables excluded), strips psql
  metacommands that newer pg_dump versions emit, returns a Snapshot.
- **`pg.Provider.SchemaApply(ctx, snap)`** — runs the snapshot SQL
  against a fresh database, then backfills peng_migrations rows for
  every migration with version <= snap.HeadVersion (empty checksum
  sentinel — drift detection ignores empty checksums). Refuses
  non-fresh databases.
- **`peng schema dump [--output peng/schema.sql]`** + **`peng
  schema apply [--file peng/schema.sql]`** CLI commands. The
  intended workflow:
  ```
  peng schema dump                # periodically, commit peng/schema.sql
  
  # in new envs:
  createdb myapp
  peng schema apply               # fast-forward to the snapshot
  peng up                         # apply anything since
  ```
- **MCP tools** `schema_dump` (read-only) and `schema_apply` (gated by
  `confirm:true`).
- Why not "true squash"? Squashing in place would violate the
  immutability invariant migration checksums depend on. Snapshots
  achieve the speed benefit without breaking checksums.

### Fixed

- `pg.Provider.withConnAndLock` now explicitly sets `search_path =
  public` on every checked-out connection. Newer postgres images
  (17+) and pg_dump (14+) can leave connections with empty
  search_path, which broke unqualified `INSERT INTO peng_migrations`
  in sqlc-generated code. Belt-and-suspenders: ensureTablesSQL also
  uses `public.peng_migrations` qualification.

### Added — drift detection (#5 from the audit)

- **`peng_migrations.checksum`** — SHA-256 of `up.sql` stored at apply
  time. Migration of existing tables is automatic via
  `ADD COLUMN IF NOT EXISTS`.
- **`pg.Provider.Drift(ctx)`** — returns a `peng.DriftReport` with
  every issue found:
  - `DriftChecksumChanged` — applied migration whose file was edited
  - `DriftOrphaned` — applied row whose `.up.sql` is missing
  - `DriftOutOfOrder` — pending migration older than the current head
- **`peng drift` CLI command** — same report as text or `--json`;
  exits non-zero when any issue exists (CI-friendly).
- **`peng status` now flags** `⚠ checksum_changed` and `⊘ out_of_order`
  per row, with a summary line pointing to `peng drift`.
- **`drift_check` MCP tool** — same report exposed to LLMs.
- **`pg.WithOutOfOrder(peng.OutOfOrderPolicy)`** — controls Up's
  behavior on out-of-order pendings:
  - `peng.OutOfOrderError` (**default**) — Up errors before
    applying any out-of-order migration. User must rebase.
  - `peng.OutOfOrderWarn` — Up logs a warning and applies anyway.
- New types in peng root: `MigrationRecord.Checksum`,
  `MigrationStatus.{AppliedChecksum,CurrentChecksum,ChecksumChanged,OutOfOrder}`,
  `DriftKind`, `DriftIssue`, `DriftReport`, `OutOfOrderPolicy`.

### Changed (breaking — second wave)

- **Per-dialect packages.** All dialect-specific code (Provider, seed
  registration, store, lock) moved from the root `peng` package to
  `peng/pg`. The root package now holds only dialect-agnostic
  types: `Config`, `Migration`, `MigrationStatus`, `SeedStatus`,
  `SeedRunResult`, `ApplySeedOption`, `WithForce`, `MigrationRecord`,
  `SeedRecord`. Future dialects (sqlite, mysql) will land as sibling
  packages without disturbing pg users.
- `peng.NewProvider` → `pg.NewProvider`
- `peng.WithLogger` / `WithStore` / `WithLocker` / `WithoutLocker` /
  `WithIsolationLevel` / `WithRetry` → `pg.With*`
- `peng.RetryPolicy` → `pg.RetryPolicy`
- `peng.SeedFunc` (was `func(ctx, pgx.Tx) error`) → `pg.SeedFunc`
- `peng.RegisterSeed` / `GlobalSeeds` → `pg.RegisterSeed` / `pg.GlobalSeeds`
- `peng/store` package → merged into `peng/pg`
- `peng/lock` package → merged into `peng/pg`
- The auto-generated `peng/seeds/registry.go` now imports
  `github.com/2kims/peng/pg` and calls `pg.RegisterSeed`. Run
  `peng generate` after upgrading to regenerate.

### Migration guide

```go
// before:
import "github.com/2kims/peng"
p, _ := peng.NewProvider(cfg, pool)
peng.RegisterSeed("v1", "demo", fn)

// after:
import (
    "github.com/2kims/peng"
    "github.com/2kims/peng/pg"
)
p, _ := pg.NewProvider(cfg, pool)
pg.RegisterSeed("v1", "demo", fn)
```

### Changed (breaking — first wave, pgxpool migration)

- **`peng.NewProvider` now takes `*pgxpool.Pool` instead of `*sql.DB`.**
  pgxpool is pgx-native, type-safe, and supports proper connection
  pooling. The MCP server can now share a single pool across all tool
  calls (#11 from the audit).
- **`SeedFunc` signature changed from `func(ctx, *sql.Tx) error` to
  `func(ctx, pgx.Tx) error`.** Existing seed runners must update their
  function signature and use pgx methods (`tx.Exec(ctx, ...)` instead
  of `tx.ExecContext(ctx, ...)`).
- **`store.DBTX` interface uses pgx method shapes** (`Exec`, `Query`,
  `QueryRow` with ctx as the first arg) instead of `database/sql`
  `*Context` variants. Custom Store implementations need rewriting.
- **`lock.SessionLocker` now takes `*pgxpool.Conn`** instead of
  `*sql.Conn`.
- **`peng seed create` runner template uses `pgx.Tx`.** Old
  templates from earlier versions need updating manually.
- **Internal sqlc generation uses `sql_package: pgx/v5`.** User seeds
  generated by peng also emit pgx-mode code.

### Migration guide (prototype → pgxpool)

```go
// before:
db, _ := sql.Open("pgx", dsn)
p, _ := peng.NewProvider(cfg, db)

// after:
pool, _ := pgxpool.New(ctx, dsn)
p, _ := peng.NewProvider(cfg, pool)
```

```go
// before:
func Run(ctx context.Context, tx *sql.Tx) error {
    _, err := tx.ExecContext(ctx, "INSERT ...")
    return err
}

// after:
func Run(ctx context.Context, tx pgx.Tx) error {
    _, err := tx.Exec(ctx, "INSERT ...")
    return err
}
```


## Prototype (untagged)

The original prototype, never tagged or released. Postgres-only; library + CLI + MCP stdio
server in one binary; sqlc-generated bookkeeping; per-seed Go
packages with auto-generated registry; .env file precedence; design
docs under `docs/`.

### Added

- **Core library** (`github.com/2kims/peng`) — `Provider` with
  `Up`/`Down`/`Status`, `ApplySeed`/`ApplyAllSeeds`/`SeedStatus`,
  functional options (`WithLogger`, `WithStore`, `WithLocker`,
  `WithoutLocker`).
- **Postgres `Store`** backed by sqlc-generated CRUD against
  `peng_migrations` and `peng_seeds`. Every migration and seed
  runs its user SQL plus its bookkeeping row in the same transaction
  — partial application is structurally impossible.
- **`SessionLocker`** with a Postgres advisory-lock implementation
  that serializes concurrent peng invocations against the same
  database. Default key derived from FNV hash of "peng".
- **CLI** at `cmd/peng`. Commands: `init`, `create`, `up`, `down`,
  `redo`, `reset`, `status`, `seed create/apply/status`, `generate`,
  `watch`, `validate`, `mcp`, `version`. `--json` mode where useful.
  pflag-based flag parsing so `--flag` works in any position.
- **`.env` file precedence**: `.env.local` > `.env.<env>` > `.env`;
  process environment always wins. Selected via `--env=<name>` or
  `PENG_ENV`.
- **Per-seed Go packages**. Each seed lives at
  `peng/seeds/<version>_<name>/` containing user-edited `query.sql`
  + `runner.go` and sqlc-generated `query.sql.go`. An auto-generated
  `registry.go` imports every seed package; user's
  `cmd/peng/main.go` blank-imports the registry.
- **Generation pipeline** (`generator`). `WriteConfig` emits the
  peng-managed `peng/sqlc.yaml`, `WriteRegistry` rewrites the
  seed registry, `Run` invokes `sqlc generate`.
- **MCP stdio server** (`peng mcp`) exposing 12 tools — destructive
  ones (`migrate_down`, `migrate_redo`, `migrate_reset`) gated by
  `confirm:true` at both schema and runtime level.
- **Distribution**: `go install`, prebuilt binaries via goreleaser on
  `v*` tag push, library import.
- **Examples** — `examples/saas/` (full migration + bcrypt-seeded
  admin), `examples/library-usage/` (programmatic Provider usage).
- **Integration suite** — testcontainers-go against real Postgres,
  covering up/down, status, seed run-once, force re-run, concurrent
  lock serialization.
- **Design docs** — `architecture.md`, `migrations.md`, `seeds.md`,
  `mcp.md`, `distribution.md`, `configuration.md`.

### Known limitations

- Postgres-only. Adding MySQL/SQLite is a matter of dropping a new
  sqlc package + a switch case, but the abstraction hasn't been
  proved against a second dialect.
- The MCP server opens a fresh DB connection per tool call (no
  pooling).
- `peng watch` polls (default 500ms). fsnotify-based watching is
  on the roadmap.
- No drift detection (no comparison between declared schema and
  live DB).

[Unreleased]: https://github.com/2kims/peng/compare/v0.4.0...HEAD
[0.4.0]: https://github.com/2kims/peng/releases/tag/v0.4.0
[0.3.0]: https://github.com/2kims/peng/releases/tag/v0.3.0
[0.2.1]: https://github.com/2kims/peng/releases/tag/v0.2.1
[0.2.0]: https://github.com/2kims/peng/releases/tag/v0.2.0
[0.1.0]: https://github.com/2kims/peng/releases/tag/v0.1.0
