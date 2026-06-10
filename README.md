# gindog

A Postgres migration + seed tool, with sqlc generating the type-safe glue and an MCP server so LLMs can drive the whole thing.

**Status:** v1.0.0, Postgres only.

## Why

Migration tools usually treat seeds as an afterthought — a bash script, an ad-hoc `INSERT`, a hand-written Go func. gindog makes them first-class:

- **SQL seeds** are top-level `.sql` files under `.gindog/seeds/` — the gindog CLI runs them inline.
- **Go seeds** are full Go packages with `query.sql` (sqlc input), `seed.go` (your logic, free to call bcrypt, faker, any third-party Go), and `query.sql.go` (sqlc-generated, committed). `gindog build` compiles them all into a single seed-runner binary.
- Both kinds run once by default — the bookkeeping row records each successful application; a re-run is a no-op unless you pass `--force`.
- The same operations are exposed over MCP with destructive ops gated by `confirm: true`.

## Install

gindog ships as a single CLI binary. There is no per-project binary to build.

```sh
# Option 1 — go install (needs Go on PATH)
go install github.com/2kims/gindog/cmd/gindog@latest

# Option 2 — prebuilt binary from GitHub Releases
#   https://github.com/2kims/gindog/releases
#   Extract the archive for your platform; place `gindog` on PATH.
```

You also need [sqlc](https://docs.sqlc.dev/) on your PATH if you use Go seeds (gindog shells out to it for sqlc code generation). For Go seeds you also need the Go toolchain on the host that runs `gindog build` (apply hosts don't need it once the seed-runner is compiled).

## Library use (migrations only)

```sh
go get github.com/2kims/gindog
```

```go
import (
    "github.com/jackc/pgx/v5/pgxpool"
    "github.com/2kims/gindog"
    "github.com/2kims/gindog/pg"
)

pool, _ := pgxpool.New(ctx, dsn)
p, _ := pg.NewProvider(gindog.Config{Dialect: gindog.DialectPostgres}, pool)
p.Up(ctx)
```

gindog's root package holds dialect-agnostic types (`Config`, `Migration`, `MigrationStatus`, `SeedStatus`, …); per-dialect packages (`gindog/pg`, future `gindog/sqlite`) hold the concrete `Provider` and store implementations.

Seeds are intentionally a CLI-only concept. If you need data fixtures from inside your own Go program, write SQL directly against the pool — there's no library API for seeds.

See [`examples/01-library-usage/`](examples/01-library-usage/) and [`examples/02-embed-server/`](examples/02-embed-server/).

## Environment files

Before any command, gindog loads `.env` files in priority order. Each tier is checked in **two locations**: the project root and `.gindog/`. Project root wins over `.gindog/` for the same key — `.gindog/.env*` is the "gindog-only" tier for keys you don't want leaking to the rest of your stack.

| Tier | File at project root | File inside `.gindog/` |
|---|---|---|
| 1 (highest) | `.env.local` | `.gindog/.env.local` |
| 2 | `.env.<env>` (when `--env=<env>` or `GINDOG_ENV=<env>`) | `.gindog/.env.<env>` |
| 3 (lowest) | `.env` | `.gindog/.env` |

Existing process environment variables are **never overwritten** by any of these — that's the CI override path. Inside a single tier, the cwd file beats the `.gindog/` file. Gitignore the `.local` variants in both locations.

```sh
gindog --env=staging up    # loads .env.staging + .env.local + .env
GINDOG_ENV=prod gindog mcp
```

## Quick start

```sh
# In any directory with a go.mod
gindog init

# Edit .gindog/gindog.yaml to point at your Postgres
# (init scaffolds it with database_url: ${GINDOG_DATABASE_URL})
export GINDOG_DATABASE_URL=postgres://localhost:5432/myapp_dev?sslmode=disable

# Create a migration
gindog create init_schema
$EDITOR .gindog/migrations/*_init_schema.up.sql
$EDITOR .gindog/migrations/*_init_schema.down.sql

# Apply it
gindog up

# A SQL seed — single file, no build step
gindog seed create cleanup_test_users
$EDITOR .gindog/seeds/*_cleanup_test_users.sql
gindog seed apply cleanup_test_users

# A Go seed — package with sqlc-generated queries + custom Go logic
gindog seed create demo_users --go
$EDITOR .gindog/seeds/*_demo_users/query.sql
$EDITOR .gindog/seeds/*_demo_users/seed.go
gindog generate           # regenerate query.sql.go via sqlc
gindog build              # compile the seed-runner
gindog seed apply demo_users
gindog status
gindog seed status
```

See `examples/03-saas/` for a fully working project with a bcrypt-seeded admin user.

## Directory layout in your project

After `gindog init`:

```
your-project/
└─ .gindog/
   ├─ gindog.yaml                    # config
   ├─ go.mod                         # module gindog-cli — pins pgx for the seed-runner
   ├─ .gitignore                     # hides bin/ and the generated dispatcher
   ├─ sqlc.yaml                      # generated; only present once a Go seed exists
   ├─ migrations/
   │   ├─ <ver>_<name>.up.sql
   │   └─ <ver>_<name>.down.sql
   └─ seeds/
       ├─ <ver>_<name>.sql           # SQL seed: a single top-level file
       └─ <ver>_<name>/              # Go seed: a Go package
           ├─ query.sql              # you edit (sqlc input)
           ├─ seed.go                # you edit; Run(ctx, *pgx.Conn)
           ├─ query.sql.go           # sqlc-generated, committed
           ├─ db.go                  # sqlc-generated, committed
           └─ models.go              # sqlc-generated, committed
```

`.gindog/` is its own self-contained Go module (`module gindog-cli`); it exists so `gindog build` has somewhere to compile the seed-runner against pinned dependencies. Your application's `go.mod` doesn't depend on gindog or on `.gindog/`.

## CLI

| Command | Purpose |
|---|---|
| `gindog init` | Scaffold `.gindog/` |
| `gindog create <name>` | New `.up.sql`/`.down.sql` migration pair |
| `gindog up` | Apply all pending migrations |
| `gindog down` | Revert the most recent migration |
| `gindog redo` | Down then up |
| `gindog reset` | Revert every applied migration |
| `gindog status` | Show migration state (text or `--json`) |
| `gindog drift` | Detect checksum / orphan / out-of-order drift |
| `gindog schema dump` | Snapshot the current schema to `gindog/schema.sql` |
| `gindog schema apply` | Apply a snapshot to a fresh database, then `up` |
| `gindog schema diff` | Diff the live database against cumulative migrations |
| `gindog schema preview` | Show what pending migrations would change (live before/after) |
| `gindog query list` | List available named queries in `.gindog/queries/` |
| `gindog query <name>` | Run a named query (`--param=value` flags for `@params`) |
| `gindog seed create <name>` | Scaffold a SQL seed (`--go` for a Go seed package) |
| `gindog seed apply <name>` | Run a seed (`--force` to re-run, `--all` for everything) |
| `gindog seed status` | Show seed state |
| `gindog build` | Compile the seed-runner binary (`--target os/arch` for cross-compile) |
| `gindog generate` | Regenerate sqlc.yaml and query.sql.go |
| `gindog watch` | Regenerate on file change |
| `gindog validate` | Run `sqlc compile` against `.gindog/sqlc.yaml` |
| `gindog mcp` | Serve the MCP stdio protocol |
| `gindog tui` | Visualize the schema (TUI if gindog-tui installed) |
| `gindog version` | Print version |

## MCP

`gindog mcp` exposes 12 tools over stdio. Wire it into your MCP client:

```json
{
  "mcpServers": {
    "myapp-db": {
      "command": "gindog",
      "args": ["mcp"]
    }
  }
}
```

The tools:

| Tool | Notes |
|---|---|
| `migrate_status`, `migrate_version`, `seed_status` | Read-only |
| `migrate_up`, `migrate_create`, `seed_apply`, `seed_create`, `generate`, `migrate_validate` | Mutating but not destructive |
| `migrate_down`, `migrate_redo`, `migrate_reset` | **Destructive** — require `confirm: true` |

All results are JSON-encoded; the destructive gate is enforced server-side.

## Architecture (one paragraph)

`pg.Provider` is the instance-scoped entry point with functional options. A `Store` interface (Postgres impl backed by sqlc-generated CRUD) handles the `gindog_migrations` and `gindog_seeds` tables. A `SessionLocker` (Postgres `pg_advisory_lock`) serializes concurrent invocations against the same database. Each migration runs in its own transaction wrapping the user SQL + the bookkeeping insert — partial application is impossible. SQL seeds use the same pattern. Go seeds run in a subprocess (the seed-runner compiled by `gindog build`) that opens its own pgx connection from `GINDOG_DSN`; gindog records the bookkeeping row only after the subprocess exits cleanly. The CLI and the MCP server are thin wrappers on top of the Provider.

## Testing

```sh
make test               # unit tests
make test-integration   # spins up Postgres in Docker via testcontainers
```

Integration tests require Docker. On Colima, the Makefile sets `TESTCONTAINERS_RYUK_DISABLED=true` so testcontainers doesn't try to mount the Docker socket.

## Goose

gindog's Provider/Store/Dialect seams come from `pressly/goose` — that's a great architecture for a migration tool. gindog diverges by dropping the legacy global API, generating per-seed sqlc code, requiring separate up/down files instead of in-file directives, treating seeds as a first-class concept with both SQL and Go shapes, and shipping the MCP server.

## License

MIT
