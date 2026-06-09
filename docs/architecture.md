# Architecture

gindog is structured as a small dialect-agnostic kernel (`gindog`) plus one Go package per database dialect (`gindog/pg` today; `gindog/sqlite` and others will be siblings). The CLI and MCP server are thin wrappers over a `cli.Provider` interface — only that interface knows about polymorphism over dialects.

```
┌────────────────────────────────────────────────┐
│  cmd/gindog — prebuilt CLI (one binary)        │
│  └ cli.Run                                     │
└────────────────────┬───────────────────────────┘
                     │
        ┌────────────┴─────────────┐
        ▼                          ▼
 ┌──────────────┐            ┌──────────┐
 │  cli package │            │ mcp tool │   stdio
 │  Dispatch()  │            │ handlers │  ──────▶  LLM
 └──────┬───────┘            └────┬─────┘
        │                         │
        ▼                         ▼
 ┌─────────────────────────────────────────────┐
 │           cli.Provider (interface)          │
 │   Up / Down / Status / Drift / ApplySeed … │
 └────────────────────┬────────────────────────┘
                      │ dispatches on dialect
                      ▼
        ┌─────────────────────────────────────┐
        │            gindog/pg.Provider       │
        │ ┌──────────┐ ┌────────────┐         │
        │ │ pg.Store │ │ pg.Session │         │
        │ │ (sqlc)   │ │   Locker   │         │
        │ └────┬─────┘ └─────┬──────┘         │
        │      │  ┌──────────┴───────┐        │
        │      │  │ pg.SeedRunner    │        │
        │      │  │ (exec subproc)   │        │
        │      ▼  ▼                  │        │
        │   ┌───────────┐  ┌───────────────┐  │
        │   │ Postgres  │  │ .gindog/bin/  │  │
        │   │ (tables   │  │ seed-runner   │  │
        │   │ + locks)  │  │ subprocess    │  │
        │   └───────────┘  └───────────────┘  │
        └─────────────────────────────────────┘

 ┌────────────────────────────────────────┐
 │  gindog root (dialect-agnostic kernel) │
 │  Config, Migration, MigrationStatus,   │
 │  SeedStatus, SeedRunResult, DriftReport│
 │  ApplySeedOption, CollectMigrations,   │
 │  SeedRunnerModule, SeedRunnerBinName   │
 └────────────────────────────────────────┘

 ┌────────────────────────────┐
 │       generator package    │  (file-system only — no DB)
 │  WriteConfig + Run         │
 └─────────────┬──────────────┘
               │ invoked by `gindog generate`, `gindog seed create --go`
               ▼
          sqlc subprocess
```

## Why this shape

**Per-dialect packages.** The root `gindog` package holds only types and helpers that work for every dialect: `Config`, `Migration`, `MigrationStatus`, `SeedStatus`, `SeedRunResult`, `DriftReport`, `OutOfOrderPolicy`, `CollectMigrations`. Each dialect lives in its own subpackage with its own concrete `Provider`, `Store` interface, and locking strategy. Users of one dialect never see another's types; adding a new dialect is purely additive. The CLI bridges them through a `cli.Provider` interface — the only spot where polymorphism happens.

**Provider is instance-scoped.** Goose's legacy global API is omitted. `pg.NewProvider(cfg, pool, opts...)` takes a `*pgxpool.Pool` and functional options (`WithLogger`, `WithStore`, `WithLocker`, `WithoutLocker`, `WithIsolationLevel`, `WithRetry`, `WithOutOfOrder`, `WithSeedRunner`). Two Providers against two databases coexist.

**Seeds are path-based, not registered.** `pg.DiscoverSeeds(dir)` walks `.gindog/seeds/` at apply time and classifies each entry: `.sql` files become `SeedSQL`, directories become `SeedGo`. There is no in-process registry, no `init()` side-effects, no need for a per-project binary to blank-import anything. SQL seeds execute inline via the Provider's pgx connection; Go seeds are dispatched to a `SeedRunner` (the CLI wires up an exec-based implementation that calls `.gindog/bin/seed-runner`).

**Store is an interface.** `pg.Store` defines `EnsureTables` plus CRUD against `gindog_migrations` and `gindog_seeds`. The Postgres implementation under `internal/queries/postgres/` is backed entirely by sqlc-generated code (`db.go`, `models.go`, `queries.sql.go` from `schema.sql` + `queries.sql`). The adapter in `internal/queries/postgres/store.go` is a thin bridge — every method is one or two lines that delegates to the generated `*Queries` type.

**Locking is per-dialect.** `pg.SessionLocker` is an interface with a `pg_advisory_lock` implementation. The Provider's `withConnAndLock` acquires a dedicated `*pgxpool.Conn`, takes the lock, runs the closure, releases. SQLite (when added) will have its own locking strategy — likely `BEGIN EXCLUSIVE` or file locking, since SQLite has no advisory-lock primitive.

**Generator does no DB work.** It walks the seeds directory, writes `.gindog/sqlc.yaml` for Go seed packages with `query.sql` files, and shells out to `sqlc generate`. Pure filesystem — code generation should be deterministic and shouldn't depend on database state.

**The seed-runner is a CLI concern.** `gindog build` lives in `cli/build.go`; the `execSeedRunner` that exec()s the compiled binary lives in `cli/seedrunner.go`. The `pg` package only knows about the abstract `SeedRunner` interface, so library users who don't need Go seeds never pull in the build/exec machinery.

## Data flow for `gindog up`

1. `cli.Dispatch("up", ...)` parses flags
2. `withProvider` loads `.gindog/gindog.yaml`, calls `openProvider` which dispatches on dialect → returns a `cli.Provider` (concretely `*pg.Provider`, with its own pgxpool inside). `defer p.Close()` runs on return.
3. `Provider.Up(ctx)` takes its mutex
4. `withConnAndLock` checks out a `*pgxpool.Conn`, calls `pg.SessionLocker.Lock` on it
5. `Store.EnsureTables(conn)` runs `CREATE TABLE IF NOT EXISTS` + `ADD COLUMN IF NOT EXISTS checksum` (idempotent)
6. `gindog.CollectMigrations(dir)` pairs `.up.sql`/`.down.sql` files, returns sorted by version
7. `Store.ListMigrations(conn)` reads already-applied versions
8. Pre-pass: detect out-of-order pendings; under default `OutOfOrderError` policy, return an error before applying anything
9. For each pending migration: `conn.Begin(ctx)` → `tx.Exec(m.UpSQL)` → compute SHA-256 → `Store.InsertMigration(tx, …, checksum)` → `tx.Commit(ctx)`
10. Lock released, conn returned to pool

The transaction-per-migration that includes the bookkeeping insert is what makes partial application structurally impossible.

## Data flow for `gindog seed apply <name>`

1. `cli.Dispatch("seed", "apply", name, ...)` parses flags
2. `ensureSeedRunnerFresh` — if Go seeds exist and the binary is missing or stale, auto-rebuild (skips silently when only SQL seeds exist)
3. `withProvider` builds `*pg.Provider`; `openProvider` wires `WithSeedRunner(execSeedRunner)` if the seed-runner binary is on disk
4. `Provider.ApplySeed(ctx, name)` takes its mutex, calls `pg.DiscoverSeeds(SeedsDir)`, finds `name`
5. `withConnAndLock` + `EnsureTables` + `GetSeed` (run-once gate, unless `--force`)
6. If `Kind == SeedSQL`: `applySQLSeed` opens a tx on the same connection, executes the file body, INSERTs the bookkeeping row, commits
7. If `Kind == SeedGo`: `applyGoSeed` invokes `seedRunner.Run` (subprocess); on clean exit, opens a separate tx, INSERTs the bookkeeping row, commits

## What's not here

- **Connection pooling / retries** — the underlying `pgxpool` handles pooling; `pg.WithRetry` adds transaction-level retry for transient Postgres errors (serialization 40001 / deadlock 40P01).
- **Schema validation** — `gindog validate` exists but it shells out to the user's `sqlc compile`; gindog itself doesn't parse the user's queries.
- **Statement splitting** — each `.up.sql`, `.down.sql`, or top-level seed `.sql` is sent to the driver as one `tx.Exec(ctx, body)` call. Postgres handles multi-statement strings.
- **Schema-level drift detection** — gindog detects checksum / orphan / out-of-order drift but not "did someone manually `ALTER TABLE` outside gindog." That's Atlas territory.

## Cross-references

- [configuration.md](configuration.md) — gindog.yaml + .env file loading + worked precedence examples
- [migrations.md](migrations.md) — the up/down file format, transaction-with-bookkeeping invariant, drift detection, locking
- [seeds.md](seeds.md) — the two seed shapes, the run-once gate, the build/exec pipeline
- [distribution.md](distribution.md) — why the gindog CLI is one binary, why the seed-runner is separate
- [mcp.md](mcp.md) — how every Provider method becomes an MCP tool, with destructive ops gated
