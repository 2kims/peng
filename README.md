# peng

A Postgres and SQLite migration + seed tool, with sqlc generating the type-safe glue and an MCP server so LLMs can drive the whole thing.

**Status:** v0.2.1 (Postgres). SQLite support is unreleased; see [docs/sqlite.md](docs/sqlite.md).

## Why

Migration tools usually treat seeds as an afterthought — a bash script, an ad-hoc `INSERT`, a hand-written Go func. peng makes them first-class:

- **SQL seeds** are top-level `.sql` files under `.peng/seeds/` — the peng CLI runs them inline.
- **Go seeds** are full Go packages with `query.sql` (sqlc input), `seed.go` (your logic, free to call bcrypt, faker, any third-party Go), and `query.sql.go` (sqlc-generated, committed). `peng build` compiles them all into a single seed-runner binary.
- Both kinds run once by default — the bookkeeping row records each successful application; a re-run is a no-op unless you pass `--force`.
- The same operations are exposed over MCP with destructive ops gated by `confirm: true`.

## Install

The GitHub release archives ship `peng`, `peng-tui`, `peng-lint` and
bundled Graphviz `dot` binaries together. Keep them in the same directory
so `peng tui` and `peng lint` can find their companion tools.

```sh
# Option 1 — install script (prebuilt release, checksum verified)
curl -fsSL https://raw.githubusercontent.com/2kims/peng/main/install.sh | sh

# Optional overrides:
VERSION=v0.1.0 BINDIR=$HOME/.local/bin sh install.sh

# Option 2 — Homebrew
brew install --cask 2kims/tap/peng

# Option 3 — prebuilt archive from GitHub Releases
#   https://github.com/2kims/peng/releases
#   Extract the archive for your platform; place peng, peng-tui, and dot on PATH.

# Option 4 — install from source into a user-writable bin directory
git clone https://github.com/2kims/peng.git
cd peng
make install BINDIR=$HOME/.local/bin

# Option 5 — Go CLI only; does not install peng-tui or bundled dot
go install github.com/2kims/peng/cmd/peng@latest
```

You also need [sqlc](https://docs.sqlc.dev/) on your PATH if you use Go seeds (peng shells out to it for sqlc code generation). For Go seeds you also need the Go toolchain on the host that runs `peng build` (apply hosts don't need it once the seed-runner is compiled).

## Library use (migrations only)

```sh
go get github.com/2kims/peng
```

```go
import (
    "github.com/jackc/pgx/v5/pgxpool"
    "github.com/2kims/peng"
    "github.com/2kims/peng/pg"
)

pool, _ := pgxpool.New(ctx, dsn)
p, _ := pg.NewProvider(peng.Config{Dialect: peng.DialectPostgres}, pool)
p.Up(ctx)
```

For SQLite, use `peng/sqlite` (pure Go, no cgo):

```go
import (
    "github.com/2kims/peng"
    "github.com/2kims/peng/sqlite"
)

dsn, _ := sqlite.NormalizeDSN("app.db", projectRoot)
p, _ := sqlite.NewProvider(peng.Config{Dialect: peng.DialectSQLite}, dsn)
defer p.Close()
p.Up(ctx)
```

peng's root package holds dialect-agnostic types (`Config`, `Migration`, `MigrationStatus`, `SeedStatus`, …); per-dialect packages (`peng/pg`, `peng/sqlite`) hold the concrete `Provider` and store implementations.

Seeds are intentionally a CLI-only concept. If you need data fixtures from inside your own Go program, write SQL directly against the pool — there's no library API for seeds.

See [`examples/01-library-usage/`](examples/01-library-usage/) and [`examples/02-embed-server/`](examples/02-embed-server/).

## Environment files

Before any command, peng loads `.env` files in priority order. Each tier is checked in **two locations**: the project root and `.peng/`. Project root wins over `.peng/` for the same key — `.peng/.env*` is the "peng-only" tier for keys you don't want leaking to the rest of your stack.

| Tier | File at project root | File inside `.peng/` |
|---|---|---|
| 1 (highest) | `.env.local` | `.peng/.env.local` |
| 2 | `.env.<env>` (when `--env=<env>` or `PENG_ENV=<env>`) | `.peng/.env.<env>` |
| 3 (lowest) | `.env` | `.peng/.env` |

Existing process environment variables are **never overwritten** by any of these — that's the CI override path. Inside a single tier, the cwd file beats the `.peng/` file. Gitignore the `.local` variants in both locations.

```sh
peng --env=staging up    # loads .env.staging + .env.local + .env
PENG_ENV=prod peng mcp
```

## Quick start

```sh
# In your project directory
peng init

# Edit .peng/peng.yaml to point at your Postgres
# (init scaffolds it with database_url: ${PENG_DATABASE_URL})
export PENG_DATABASE_URL=postgres://localhost:5432/myapp_dev?sslmode=disable

# Create a migration
peng create init_schema
$EDITOR .peng/migrations/*_init_schema.up.sql
$EDITOR .peng/migrations/*_init_schema.down.sql

# Apply it
peng up

# A SQL seed — single file, no build step
peng seed create cleanup_test_users
$EDITOR .peng/seeds/*_cleanup_test_users.sql
peng seed apply cleanup_test_users

# A Go seed — package with sqlc-generated queries + custom Go logic
peng seed create demo_users --go
$EDITOR .peng/seeds/*_demo_users/query.sql
$EDITOR .peng/seeds/*_demo_users/seed.go
peng generate           # regenerate query.sql.go via sqlc
peng build              # compile the seed-runner
peng seed apply demo_users
peng status
peng seed status
```

See `examples/03-saas/` for a fully working project with a bcrypt-seeded admin user.

For SQLite, start with `peng init --dialect=sqlite` and set `PENG_DATABASE_URL=sqlite:dev.db`; everything else is the same. See [docs/sqlite.md](docs/sqlite.md) and `examples/05-sqlite/`.

## Directory layout in your project

After `peng init`:

```
your-project/
└─ .peng/
   ├─ peng.yaml                    # config
   ├─ go.mod                         # module peng-cli — pins pgx for the seed-runner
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

`.peng/` is its own self-contained Go module (`module peng-cli`); it exists so `peng build` has somewhere to compile the seed-runner against pinned dependencies. Your application's `go.mod` doesn't depend on peng or on `.peng/`.

## Lint migrations

`peng-lint` checks migrations before they run, for Postgres and SQLite,
in CI or before a commit: statements that lock busy tables, break
deployed code, or fail on the database. Postgres findings are
[squawk](https://squawkhq.com)'s, from squawk's own linter; SQLite rules
are peng-lint's own, checked against a replay of the migrations. It works
on any project's SQL files, and in a peng project it also knows peng's
transactions, directives and file rules. See
[docs/lint.md](docs/lint.md).

```sh
peng lint                                          # a peng project's migrations
peng-lint --dialect postgres --since origin/main db/migrations
```

```yaml
# GitHub Actions: annotate the pull request
- uses: actions/checkout@v5
  with: { fetch-depth: 0 }
- uses: 2kims/peng/peng-lint@vX.Y.Z   # a peng release tag
```

## CLI

| Command | Purpose |
|---|---|
| `peng init` | Scaffold `.peng/` |
| `peng create <name>` | New `.up.sql`/`.down.sql` migration pair |
| `peng up` | Apply all pending migrations |
| `peng down` | Revert the most recent migration |
| `peng redo` | Down then up |
| `peng reset` | Revert every applied migration |
| `peng status` | Show migration state (text or `--json`) |
| `peng order init` | Start a [migration order file](docs/migrations.md#the-order-file) (work in progress) |
| `peng order verify` | Check this branch's new migrations on top of the latest main, locally or in CI |
| `peng order append` | In CI on main: add merged migrations to the order file (`--dry-run` to preview) |
| `peng drift` | Detect checksum / orphan / out-of-order / order-file drift |
| `peng schema dump` | Snapshot the current schema to `peng/schema.sql` |
| `peng schema apply` | Apply a snapshot to a fresh database, then `up` |
| `peng schema diff` | Diff the live database against cumulative migrations |
| `peng schema preview` | Show what pending migrations would change (live before/after) |
| `peng squash plan` | Preview a schema-dump migration squash |
| `peng squash create` | Create one squashed baseline and archive old migrations |
| `peng squash mark-applied` | Replace DB bookkeeping with the squashed baseline checksum |
| `peng query list` | List available named queries in `.peng/queries/` |
| `peng query <name>` | Run a named query (`--param=value` flags for `@params`) |
| `peng seed create <name>` | Scaffold a SQL seed (`--go` for a Go seed package) |
| `peng seed apply <name>` | Run a seed (`--force` to re-run, `--all` for everything) |
| `peng seed status` | Show seed state |
| `peng build` | Compile the seed-runner binary (`--target os/arch` for cross-compile) |
| `peng generate` | Regenerate sqlc.yaml and query.sql.go |
| `peng watch` | Regenerate on file change |
| `peng validate` | Run `sqlc compile` against `.peng/sqlc.yaml` |
| `peng lint` | Lint migrations with peng-lint ([docs/lint.md](docs/lint.md)) |
| `peng mcp` | Serve the MCP stdio protocol |
| `peng tui` | Visualize the schema (TUI if peng-tui installed) |
| `peng version` | Print version |

## MCP

`peng mcp` exposes 12 tools over stdio. Wire it into your MCP client:

```json
{
  "mcpServers": {
    "myapp-db": {
      "command": "peng",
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

`pg.Provider` is the instance-scoped entry point with functional options. A `Store` interface (Postgres impl backed by sqlc-generated CRUD) handles the `peng_migrations` and `peng_seeds` tables. A `SessionLocker` (Postgres `pg_advisory_lock`) serializes concurrent invocations against the same database. Each migration runs in its own transaction wrapping the user SQL + the bookkeeping insert — partial application is impossible. SQL seeds use the same pattern. Go seeds run in a subprocess (the seed-runner compiled by `peng build`) that opens its own pgx connection from `PENG_DSN`; peng records the bookkeeping row only after the subprocess exits cleanly. The CLI and the MCP server are thin wrappers on top of the Provider.

## Testing

```sh
make test               # unit tests
make test-integration   # spins up Postgres in Docker via testcontainers
```

Integration tests require Docker. On Colima, the Makefile sets `TESTCONTAINERS_RYUK_DISABLED=true` so testcontainers doesn't try to mount the Docker socket.

## Goose

peng's Provider/Store/Dialect seams come from `pressly/goose` — that's a great architecture for a migration tool. peng diverges by dropping the legacy global API, generating per-seed sqlc code, requiring separate up/down files instead of in-file directives, treating seeds as a first-class concept with both SQL and Go shapes, and shipping the MCP server.

## License

Apache 2.0 — see [LICENSE](LICENSE) and [NOTICE](NOTICE).
