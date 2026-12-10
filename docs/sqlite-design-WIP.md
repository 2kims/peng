# SQLite support — design and execution contract (WIP)

> **Status:** in progress on branch `feat/sqlite`. This file is the
> shared contract every agent working on SQLite reads. Only the
> coordinator edits it.

## Goal

`dialect: sqlite` works everywhere `dialect: postgres` does: migrations,
SQL and Go seeds, status/drift, schema dump/diff/preview, squash, named
queries, `peng serve`, the TUI and the MCP server. Postgres behavior must
not change.

## Decisions

| # | Decision | Why |
|---|---|---|
| D1 | Driver: `modernc.org/sqlite` **v1.64.0** (pure Go). | Release binaries and the seed-runner build with `CGO_ENABLED=0`. (Pinned at v1.59.0 while peng supported Go 1.25; unpinned when the minimum moved to Go 1.26.) |
| D2 | Cross-process lock: an OS file lock (`github.com/gofrs/flock` v0.13.2) on a sidecar file `<db path>.peng-lock`, held for the whole operation. Not `BEGIN EXCLUSIVE`. | Go seeds run in a subprocess while peng holds the lock; a SQLite write lock would block that subprocess. The lock must also span several transactions. `gofrs/flock` builds on Windows. |
| D3 | Foreign keys are **on** by default for every connection. A migration opts out with a first-line directive `-- peng:foreign_keys off`; peng then runs it on a pinned connection with `PRAGMA foreign_keys=OFF` set **outside** the transaction, runs `PRAGMA foreign_key_check` before commit, fails only on violations that were not present before the migration, and restores `foreign_keys=ON` in a `defer`. Applies to up **and** down. | Turning FKs off for every migration would silently stop `ON DELETE CASCADE`/`SET NULL` and fail migrations on pre-existing orphans. Table rebuilds (the SQLite 12-step ALTER) need FKs off, so they opt in. |
| D4 | A migration file is still executed as one statement batch inside one transaction with its bookkeeping row. peng **rejects** files containing top-level transaction control (`BEGIN`, `COMMIT`, `END`, `ROLLBACK`, `SAVEPOINT`, `RELEASE`), `VACUUM`, and PRAGMAs that are no-ops or errors inside a transaction (`foreign_keys`, `journal_mode`, `synchronous`, ...). Trigger bodies (`CREATE TRIGGER ... BEGIN ... END;`) are allowed. | A user `COMMIT` would end peng's transaction underneath it: the bookkeeping insert would autocommit and the migration would be applied but reported failed. |
| D5 | Go seeds for SQLite have the signature `func Run(ctx context.Context, db *sql.DB) error`. peng passes the **normalized** DSN (see below) in `PENG_DSN`; the generated dispatcher calls `sql.Open("sqlite", os.Getenv("PENG_DSN"))`. | sqlc's SQLite output targets `database/sql`; `*sql.DB`, `*sql.Conn` and `*sql.Tx` all satisfy its `DBTX`. The DSN carries the pragmas, so every pooled connection gets them. |
| D6 | DSNs are normalized once, when the config is loaded, to `file:/abs/path?_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_txlock=immediate`. `NormalizeDSN` is idempotent (`file:` paths are percent-decoded URIs), so a normalized DSN can be handed to another process. Relative paths resolve against the **project root** (the parent of `.peng/`). `:memory:` is rejected. The sqlite Provider does **not** open the database eagerly: read-only operations (`Status`, `Drift`, `SeedStatus`, `SchemaModel`, `RunSQL`, ...) open with `mode=rw` and treat a missing file as an empty database (everything pending) **without creating it**; operations that write (`Up`, `Down`, seeds, `MarkApplied`, `ReplaceAppliedMigrations`, `SchemaApply`) open with `mode=rwc`. | The TUI-spawned server may run from another directory; a relative path would silently create an empty database elsewhere. Interactive `peng up` calls `Status` first, so `Status` on a fresh project must work without creating a file. `busy_timeout` + immediate transactions replace retry-on-`SQLITE_BUSY`. |
| D7 | Schema dump = the `sql` column of `sqlite_schema` for user objects (excluding `sqlite_%` and `peng_%`), ordered tables → indexes → views → triggers, then by name; normalized whitespace. Scratch databases are temporary files; preview copies the live database with `VACUUM INTO` and applies pending migrations to the copy. | No external `pg_dump`-like tool needed; deterministic output. |
| D8 | Schema model: schema name `main`; tables, columns, primary keys, foreign keys, indexes, views from `pragma_table_info`, `pragma_foreign_key_list`, `pragma_index_list`; no functions or enums. | Matches the existing `peng.Schema` wire format (version 1). |
| D9 | Bookkeeping tables `peng_migrations` and `peng_seeds` have the same columns as Postgres, generated with sqlc (`engine: sqlite`) under `internal/queries/sqlite/`. `applied_at` round-trips as `time.Time` (UTC). | Same store shape as `internal/queries/postgres`. |
| D10 | `peng adopt --mode=baseline` (and `--mode=auto` falling back to baseline) is Postgres-only; the CLI checks the provider's `Dialect()` and fails with a clear message for SQLite. `--mode=import` works for both. | Scope. |
| D11 | `peng init --dialect=sqlite` scaffolds `dialect: sqlite` and pins `modernc.org/sqlite` in `.peng/go.mod`. Default stays `postgres` (byte-identical output). | Postgres scaffolds must not change. |

> **D3 implementation note:** violations are compared as a multiset keyed by (child table, parent table, FK id, FK column values), not by rowid, so a table rebuild that renumbers rowids does not flag pre-existing orphans, while a migration that swaps one orphan for another is still caught. (An earlier per-table-pair count comparison was rejected after the hidden acceptance tests caught that gap.)

## Frozen interfaces (P1-0)

These are committed on `feat/sqlite` and only the coordinator changes them.

- **Root package `peng`:**
  - `DialectSQLite`; `Config.Validate` accepts it.
  - `DialectFromDSN(dsn) (string, error)`.
  - Seed types moved from `pg`: `Seed`, `SeedKind`, `SeedSQL`, `SeedGo`, `DiscoverSeeds`, `SeedRunner`. `pg` keeps aliases.
  - Capability interfaces in `capabilities.go`: `Describer` (`Dialect()`, `LockKind()`), `SQLRunner` (`RunSQL(ctx, sql, rowLimit) (*SQLResult, error)`, database errors as `*SQLError`), `Scratcher` (`WithScratch(ctx, liveDSN, fn)`), `BaselineWrapper` (`WrapBaseline(dump)`).
- **`pg`:** `*pg.Provider` implements all four (`pg/sqlrunner.go`). `RunSQL` reproduces `POST /query` exactly; the baseline snapshot `server_query.golden` is the reference.
- **`peng.SQLRunner.RunSQL`** never returns a nil result with a nil error.
- **`sqlite/dsn.go`:** `NormalizeDSN(dsn, baseDir)`, `Path(normalized)`, `Open(ctx, normalized, create)`, `ErrDatabaseNotFound`, `DriverName`, `BusyTimeout`.
- **`internal/conformance/harness.go`:** the `Provider` interface the suite calls, the `Dialect` struct a database plugs in with, and `Run(t, d)`. `*sqlite.Provider` must satisfy `conformance.Provider`.
- **`internal/conformance/exclusions.txt`:** lines `"<dialect>/<case>  # reason"`; the only way to leave a case out. Coordinator-owned.

## Work units

| Task | Wave | Owns | Depends on |
|---|---|---|---|
| V-0 verification harness | 0 | `internal/tools/verifytask`, `internal/baseline`, `.agents/**`, `internal/integtest` | — |
| P1-0 interface freeze | 1 | root `capabilities.go`, `seed.go`, `config.go`; `pg/sqlrunner.go`, `pg/seed.go`; `sqlite/dsn.go`; `internal/conformance/harness.go` | V-0 |
| P1-a server | 2 | `server/handlers/**` | P1-0 |
| P1-b CLI wiring | 2 | most of `cli/` (see contract) | P1-0 |
| P1-c seed toolchain | 2 | `cli/{build,init,seed,seedrunner,generate}.go`, `generator/**` | P1-0 |
| P1-d conformance suite + mutants | 2 | `internal/conformance/**` (not the frozen files) | P1-0 |
| P1-e TUI | 2 | `peng-tui/src/**`, `peng-tui/tests/**` | — |
| R1 review of wave 2 | 2→3 | read-only | P1-a…e |
| A SQLite core | 3 | `sqlite/{provider,lock,migrate,seed,store,...}.go`, `internal/queries/sqlite/**`, `cli/provider_sqlite.go`, `go.mod`/`go.sum` | wave 2 merged |
| B1 schema model + dump | 3 | `sqlite/schema_model*.go`, `sqlite/dump*.go` | P1-0 (`sqlite.Open`) |
| C Go seeds on SQLite | 3 | `examples/05-sqlite/**`, SQLite e2e tests | wave 2 merged |
| T hidden SQLite tests | 3 | written outside the repo; added at the gate | decisions only |
| B2 diff/preview/squash/serve on SQLite | 4 | `sqlite/{scratch,diff,squash}*.go` | A, B1 merged |
| R2 review | 4 | read-only | A, B1, B2, C, T |
| Ship | 5 | docs, CHANGELOG, CI | R2 |

Files no task may edit (coordinator only): `go.mod`/`go.sum` (except task A), `.github/**`, `.agents/**`, `internal/tools/**`, `internal/baseline/**`, the frozen files above, `CHANGELOG.md`, this document.

## Verification (see `.agents/verify.yaml`)

A task is done only when `go run ./internal/tools/verifytask --task <id> --base feat/sqlite --head <sha>`, run by the coordinator, passes. The contract is read from the base commit. Every check runs in a fresh worktree with `-count=1`. The checks are:

- **File ownership.**
- **No weakened tests:** no new skips, `//nolint`, build tags or immediate returns; no removed assertions or test functions.
- **Build, vet, lint, formatting:** gofmt on changed files; `CGO_ENABLED=0` and `GOOS=windows` builds; no `mattn/go-sqlite3`.
- **Tests ran:** unit and integration tests with `PENG_REQUIRE_DB=1` and zero skips; the required tests must have run.
- **API compatibility:** `apidiff` on `peng`, `pg`, `generator` and `sqlite`.

The baseline snapshots in `internal/baseline` freeze today's Postgres behavior, and no task may edit them. After the verifier passes, a reviewer agent of a different model reviews the diff against the contract.

## Coordination protocol (Orca)

- One Orca Run, with one Task per work unit. Workers run in their own worktrees branched from `feat/sqlite`.
- A worker records progress with `orca orchestration task-update --note "<where it stands>"`, which wakes nobody.
- A worker asks the coordinator with `orca orchestration ask`, then ends its turn. A worker never changes a frozen interface; it asks.
- A worker finishes with `worker_done`, including:
  - its commit SHA;
  - its branch;
  - the output of its own `verifytask` run (for information only);
  - anything it could not finish.
- The coordinator verifies, gets the review, merges into `feat/sqlite` in dependency order, and tells every live worker about any contract change.
