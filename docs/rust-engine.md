# The Rust SQLite engine (`rs/`)

peng's SQLite migration engine is also available in Rust, for apps that
cannot ship a Go binary next to them, such as Electron apps. It runs the
same migration files against the same database files as the Go engine,
with the same bookkeeping table, lock file and error messages. A database
can be migrated by Go peng one day and by the Rust engine the next.

It covers migrations only: up, down, status and drift on SQLite. Seeds,
schema dumps, the server, the TUI and Postgres stay in Go.

## What is in `rs/`

| Crate | What it is |
|---|---|
| `peng-core` | Pure functions with no SQLite: migration discovery, checksums, the validator that rejects `BEGIN`/`COMMIT`/`VACUUM` and transaction-hostile PRAGMAs, the `-- peng:foreign_keys off` directive, DSN normalization |
| `peng-sqlite` | The engine: `Migrator::up/down/status/drift`, the `<db>.peng-lock` lock, foreign-keys-off runs, on a bundled SQLite 3.54.1 compiled with the same options as the Go driver |
| `peng-embed` | `embed_migrations!("migrations")`: compile a migrations directory into the binary |
| `peng-migrate` | A command-line tool that prints one JSON object per run (contract below) |
| `peng-node` | A Node-API add-on for Node and Electron (`index.d.ts`) |
| `peng-report` | The JSON shapes shared by the CLI and the add-on |
| `peng-conformance` | The test runner that grades the Rust engine against the Go engine (not shipped) |

## Using it

Rust:

```rust
use peng_sqlite::{DirSource, Migrator, Options};

let m = Migrator::new("sqlite:app.db", DirSource("migrations".into()), Options::default())?;
let out = m.up();
if let Some(err) = out.error {
    eprintln!("{err}"); // err.category says what kind of failure it was
}
```

Compiled-in migrations:

```rust
let m = Migrator::new("sqlite:app.db", peng_embed::embed_migrations!("migrations"), Options::default())?;
```

The macro expands to `peng_core` types, so the crate that calls it depends on `peng-core` as
well as `peng-embed` and `peng-sqlite`:

```toml
[dependencies]
peng-core = { path = "rs/peng-core" }
peng-embed = { path = "rs/peng-embed" }
peng-sqlite = { path = "rs/peng-sqlite" }
```

Without `peng-core`, the call fails to compile with ``use of undeclared crate `peng_core` ``.

### SQLite build flags

peng-sqlite needs SQLite built the way the Go engine's driver (modernc.org/sqlite) builds it, with
math functions, `LIKE` that does not match BLOBs, no default foreign keys, and so on. Within
`rs/` the flags come from `rs/.cargo/config.toml`. Cargo reads that file only for builds started
under `rs/`, so a crate of your own that depends on `peng-sqlite` or `peng-embed` must set the
same variable in its own `.cargo/config.toml`:

```toml
[env]
LIBSQLITE3_FLAGS = "-USQLITE_DEFAULT_FOREIGN_KEYS -USQLITE_ENABLE_API_ARMOR -USQLITE_ENABLE_FTS3 -USQLITE_ENABLE_FTS3_PARENTHESIS -USQLITE_ENABLE_LOAD_EXTENSION -DSQLITE_OMIT_LOAD_EXTENSION -USQLITE_USE_URI -DSQLITE_DEFAULT_MEMSTATUS=0 -DSQLITE_ENABLE_DBPAGE_VTAB -DSQLITE_ENABLE_GEOPOLY -DSQLITE_ENABLE_MATH_FUNCTIONS -DSQLITE_ENABLE_MEMORY_MANAGEMENT -DSQLITE_ENABLE_OFFSET_SQL_FUNC -DSQLITE_ENABLE_PREUPDATE_HOOK -DSQLITE_ENABLE_RBU -DSQLITE_ENABLE_SESSION -DSQLITE_ENABLE_SNAPSHOT -DSQLITE_ENABLE_UNLOCK_NOTIFY -DSQLITE_LIKE_DOESNT_MATCH_BLOBS"
```

Without the flags, every operation fails before it touches the database, with category
`bookkeeping` and the message `peng/sqlite: SQLite was built with different compile options than
peng requires (missing …, unexpected …); set LIBSQLITE3_FLAGS as described in
docs/rust-engine.md`. Setting or changing the variable rebuilds SQLite on the next build
(libsqlite3-sys reruns when `LIBSQLITE3_FLAGS` changes), so no `cargo clean` is needed.

Command line:

```
peng-migrate up --dsn sqlite:app.db --dir migrations
peng-migrate status --dsn sqlite:app.db --dir migrations
peng-migrate up --dsn sqlite:app.db --stdin < migrations.json
```

`--stdin` replaces `--dir` for `up`, `down`, `adopt`, `status` and
`drift`: it reads JSON from standard input, an array of the same shape as peng-node's
`MigrationInput[]` (or an object that adds the migration order, see below), so an app that packs its migrations into an archive
(Electron's asar) can pipe them to the process instead of shipping the
folder loose:

```json
[
  {"version": "0001", "name": "init", "up": "CREATE TABLE t (x);\n", "down": "DROP TABLE t;\n"},
  {"version": "0002", "name": "seed", "up_b64": "SU5TRVJUIElOVE8gdCBWQUxVRVMgKDEpOwo=", "down": "DELETE FROM t;\n"}
]
```

String bodies are taken as UTF-8; `up_b64` / `down_b64` (standard
base64) carry bodies that are not UTF-8 or must keep exact bytes. Give
exactly one of `--dir` and `--stdin`. The ids follow the same rules as
in-memory migrations in peng-node, and the same bytes give the same
checksums as files in a directory, so a database migrated with `--stdin`
shows no drift against the same files read with `--dir`. Bad input fails
with category `migrations_dir` before the database is opened. Errors name
a migration's body as `<version>_<name>.up.sql` / `.down.sql`.

Exit status 0 means success, 1 a failed operation (the JSON carries the
error), 2 a usage error.

SIGINT, SIGTERM and SIGHUP (Ctrl-C and Ctrl-Break on Windows) stop a run
gracefully: the running migration rolls back, the JSON result (category
`cancelled`) is still printed and the exit status is 1. Use one of them,
not SIGKILL, to stop an install step. A signal ignored at start stays ignored
(SIGHUP under `nohup`, SIGINT for a script's background job).

`up --progress` reports progress as one JSON object per line on stderr,
for an installer to show; stdout does not change:

```
{"event":"lock_wait","timeout_ms":null}
{"event":"lock_acquired"}
{"event":"migration_started","name":"init","version":"0001"}
{"duration_ms":3,"event":"migration_applied","name":"init","version":"0001"}
```

`timeout_ms` is the `--lock-timeout-ms` value (`null` without one), and
`duration_ms` is the migration's wall time including its commit (with
`--atomic`, the body's own time: the single commit is in none of them). The
schema is in [contract section 1.1](rust-compat-contract.md#11-progress-events);
ignore events and fields you do not know.
### Guards for install and upgrade time

`up` takes opt-in guards, off by default (contract 5.3). An installer that
runs `up` before the app opens the database can use them to stop at states
it should not migrate through:

| CLI flag | Rust `Options` | Node option | Effect |
|---|---|---|---|
| `--require-dir` (also on `status`) | `require_migrations` | `requireMigrations` | fail `migrations_dir` when the directory is missing or holds no migrations (an empty `migrations` list in Node), before the database or the lock file is created |
| `--newer error\|warn` | `newer` | `newer` | an applied version above the highest migration (an older build on a newer database): `newer_database` with `head` and `migrations` |
| `--checksum-changed error\|warn` | `checksum_changed` | `checksumChanged` | an applied migration whose up file changed: `drift` with the issues |
| `--atomic` | `atomic` | `atomic` | all pending migrations and their bookkeeping rows in one transaction; on failure nothing is applied and `applied` is `[]`. A pending migration with `-- peng:foreign_keys off` or `off-strict` is refused (`atomic_unsupported`) before anything runs. With `--progress`, every `migration_applied` comes after the one commit |
| `--require-order` (also on `down`, `status` and `drift`) | `require_order` | `requireOrder` | fail `migration_order` when there is no [migration order file](migrations.md#the-order-file) |

`--dev` (`dev`) is the opposite of a guard: on a development database, `up`
also applies migrations that are not in the order file yet.

With `warn` the condition is reported in the result's `warnings` array (each
entry an error object) and `up` goes on; `warnings` is absent when nothing
was found. `drift --exit-code` fails with category `drift` (exit 1) when
drift finds issues.

Checksums cover the exact bytes of each up file. A checkout or packaging
step that rewrites line endings (git `core.autocrlf`, a zip tool) changes
every rewritten file's checksum, so `--checksum-changed error` refuses a
database whose migrations were applied from the LF files (corpus scenario
`up_checksum_changed_crlf_rewrite`). Ship the files byte for byte, for
example with `*.sql -text` in `.gitattributes`, or embed them
(`embed_migrations!`).

The Go engine has the same guards: `sqlite.WithRequireMigrations`,
`WithNewer`, `WithChecksumChanged`, `WithAtomic` and `WithWarnFunc`, and the
`peng up` flags of the same names (SQLite only).

Node and Electron (main process):

```js
const peng = require('peng-node')
const res = await peng.up({ dsn: 'sqlite:' + dbPath, migrations: bundledMigrations })
if (!res.ok) console.error(res.error.category, res.error.message)
```

A project with a [migration order file](migrations.md#the-order-file) must bundle it too, or the
app applies migrations in version order. Pass its content as `order`, and set `requireOrder` so a
bundle without it fails instead:

```js
await peng.up({ dsn, migrations: bundledMigrations, order: bundledOrder, requireOrder: true })
```

`dir` and `embed_migrations!` pick the file up themselves (`--require-order` and
`Options::require_order` are the same check), and `--stdin` takes
`{"migrations": [...], "order": "..."}`.

Cargo does not notice when the order file first appears in a directory that `embed_migrations!`
already embeds, and the old build keeps using version order. Add the build script from the
`peng-embed` crate docs, and set `Options::require_order`. A `MigrationSource` of your own must
return the file from `order()`, or be wrapped in `OrderedSource`.

Every function resolves with the same JSON the CLI prints; a failed
migration resolves with `ok: false` rather than rejecting. `up`, `down`
and `adopt` accept an `AbortSignal`.

### Taking over a database that predates peng

An app whose database was built by another runner, which kept its version
in `PRAGMA user_version`, runs `adopt` before `up`:

```
peng-migrate adopt --dsn sqlite:app.db --dir migrations --from-user-version
peng-migrate up    --dsn sqlite:app.db --dir migrations
```

Both take `--stdin` in place of `--dir`; pipe the same array to each.
An object with an `order` is not for a project that still adopts: see
below.

```js
await peng.adopt({ dsn, migrations: bundledMigrations, fromUserVersion: true })
await peng.up({ dsn, migrations: bundledMigrations })
```

`adopt` records migrations as applied without running them, with the
checksums `up` would record. `--through <version>` (`through: '<version>'`,
a string) names the last migration the database already has, by its exact
version and with any naming (`20260101120000`, `0084`): every migration that
sorts at or below it, in the byte order `up` uses, is adopted. A version no
migration has is refused with category `usage`. `--from-user-version` is the
shortcut for counter versions: it adopts through the migration whose counter
is `user_version` = N, and needs `0001_…`, `0002_…` with no gaps,
zero-padded so that byte order is numeric order; anything else is refused
with category `usage`. It does nothing when the file is missing or empty,
when peng already manages the database, or when N is 0, so the pair can run
on every start, and a crash between them is safe to retry. Contract section
5.11 has the details.

`adopt` does not support a migration order file yet and refuses one
whenever it has something to adopt. It does not get that far on a missing
or empty database, one peng already manages, or one with `user_version` 0
under `--from-user-version`: those succeed with the order, so a test on a
fresh install does not show the refusal. Do not
leave `order` out just to get past that: `adopt` then goes by version order,
and a later `up` with the order file may refuse the database. Until it is
supported, an app that still has databases to adopt should not start an
order file.

`up` takes an `onProgress` callback, called on the JavaScript thread with
the same objects `peng-migrate up --progress` writes, all before the
promise settles. An error it throws is ignored and does not stop the run:

```js
await peng.up({ dsn, migrations, onProgress: e => {
  if (e.event === 'migration_started') status.textContent = `Updating (${e.version})…`
} })
```

In Rust, `Migrator::up_with_progress` takes the observer
(`peng_sqlite::Progress`).

For an app that runs `peng-migrate` from an installer or at first launch, see [running peng as an install or upgrade step](install-time.md).

## Compatibility with the Go engine

The behavior is specified in
[rust-compat-contract.md](rust-compat-contract.md). In short:

- Identical: file discovery and ordering, checksums, the bookkeeping DDL
  and rows, the lock file, validator and directive messages, DSN
  normalization, the out-of-order rule, foreign-keys-off checks.
- Same category, different wording: SQL errors, lock timeouts and other
  errors whose text comes from the operating system or the driver.
- Rust only accepts the DSN parameters `_pragma` and `_txlock` (and
  ignores `_time_*`); other `_`-prefixed parameters are rejected instead
  of being passed to a driver.

Platforms: Linux x64 and arm64 (glibc), macOS arm64 and x64, Windows x64
and arm64. CI runs every suite on Linux x64 and arm64, macOS arm64 and
Windows x64 and arm64; macOS x64 is tested locally, as GitHub has no
Intel macOS runners left.

## How it is tested

Go is the reference. `pengoracle` (Go, test-only) speaks the same JSON
contract as `peng-migrate`, and every suite runs against both:

- a language-neutral corpus (`corpus/`) of vectors and scenarios, run by
  a Go runner and a Rust runner that must print identical per-case digests;
- a differential harness (`internal/difftest`) that runs both engines on
  the same inputs and compares JSON, bookkeeping rows, the schema,
  database header, data, connection state and files, plus interop runs
  where Go and Rust take turns on one database file;
- blind acceptance tests (`rs/acceptance/`) written from the contract
  alone;
- planted faults (`PENG_FAULT`, `--features faults`) that the suites must
  catch, fuzzing, and mutation testing.

CI: `.github/workflows/rust-engine.yml`.

Build and test locally:

```
cd rs
cargo nextest run --workspace
cargo build --release -p peng-migrate     # 1.45–1.67 MB by platform, budget 1.75 MiB
```
