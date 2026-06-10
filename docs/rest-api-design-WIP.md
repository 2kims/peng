# REST API Example — Design WIP

> **Status:** In design. Not implemented. Conversation paused mid-decision
> on 2026-06-05; resume from the "Pending decisions" section at the bottom.

## Original ask

> Add an example of building a REST API that exposes gindog's CLI surface —
> create migration, up, down, status, schema diff, etc. — by using gindog
> as a **Go package** (no shelling out to the CLI). Plain REST, not gRPC.
> Investigate feasibility and propose a plan.

## Investigation findings

The vast majority of the CLI surface is already implemented as public Go
methods on `*pg.Provider` (or as free functions in the `gindog` root and
the `generator` sub-package). The existing example at
`examples/01-library-usage/main.go` proves the shape: construct `pgxpool` →
`pg.NewProvider(...)` → call methods.

| CLI command | Library call |
|---|---|
| `up` | `p.Up(ctx)` |
| `down` | `p.Down(ctx)` |
| `redo` | `p.Down` + `p.Up` |
| `reset` | loop `p.Down` until `nil` |
| `status` | `p.Status(ctx)` |
| `drift` | `p.Drift(ctx)` |
| `schema dump` | `p.SchemaDump(ctx, dsn)` + `snap.WriteTo` |
| `schema apply` | `gindog.ReadSnapshot` + `p.SchemaApply` |
| `schema diff` | `p.SchemaDiff(ctx, liveDSN, scratchDSN)` |
| `schema preview` | `p.SchemaPreview(ctx, liveDSN, scratchDSN)` |
| `seed apply [--all] [--force]` | `p.ApplySeed` / `p.ApplyAllSeeds` (+ `gindog.WithForce()`) |
| `seed status` | `p.SeedStatus(ctx)` |
| `generate` | `generator.New(seeds, migs).Generate(ctx)` |
| `version` | `cli.Version` constant |

**Caveat:** three CLI ops (`create` migration, `seed create`, `init`) are
pure file-scaffolding logic that currently lives only inside the `cli`
package and are not exposed as public library functions. Options to handle:

- **(A)** Inline the ~15 LOC of scaffolding in the REST example.
- **(B)** Hoist them into public helpers — add
  `gindog.CreateMigration(dir, name) (gindog.Migration, error)` and
  `generator.CreateSeed(seedsDir, migrationsDir, name, runSqlc bool) (generator.SeedInfo, error)`.
  Recommended; matches the existing library-first "Provider-only API,
  no global state" design.

**Explicitly excluded from the REST example** (don't fit HTTP req/res):
`watch` (long-running fsnotify loop), `tui` (TUI), `mcp` (separate
transport).

## How `up` and `down` decide what to run

Neither takes a target. They derive what to do from two sources:

- **Disk:** `gindog.CollectMigrations(p.cfg.MigrationsDir)` (`collect.go:27`)
  walks the migrations dir, pairs every `<version>_<name>.up.sql` with its
  `.down.sql`, errors if either half is missing, returns sorted by version.
- **DB:** `p.store.ListMigrations(ctx, conn)` reads every row from
  `gindog_migrations`.

Then:

- `p.Up(ctx)` — applies every migration on disk but not in the bookkeeping
  table, in version order. Out-of-order pendings (version older than head)
  error by default unless `pg.WithOutOfOrder(gindog.OutOfOrderWarn)`.
- `p.Down(ctx)` — reverts exactly one migration: the largest version in
  `gindog_migrations`. Looks up `DownSQL` from disk, execs, deletes the row,
  all in one tx.

Targeting a specific version is not part of v1 — deliberate goose-style choice.

## What `create migration` would return (under option B)

```go
// In package gindog:
func CreateMigration(dir, name string) (Migration, error)

type Migration struct {
    Version  string  // "20260605143022" (UTC timestamp, 14 digits)
    Name     string  // the name you passed
    UpSQL    string  // template body that was written
    DownSQL  string  // template body that was written
    UpPath   string  // <dir>/<version>_<name>.up.sql
    DownPath string  // <dir>/<version>_<name>.down.sql
}
```

---

## Design v1 (rejected) — Thin CLI wrapper over `*pg.Provider`

### Layout
```
examples/rest-api/
  go.mod
  README.md
  main.go            // wiring: config from env, build Provider, start http.Server
  server/
    server.go        // type Server { p *pg.Provider; ... }; constructor; routes()
    migrations.go    // create, up, down, redo, reset, status, drift handlers
    schema.go        // dump, apply, diff, preview handlers
    seeds.go         // apply (single + all), status handlers
    generate.go      // generate handler
    middleware.go    // JSON helpers, request logging, error→problem+json
  migrations/        // .gitkeep + sample 00000000000001_demo.{up,down}.sql
```

### Endpoint shapes (initial sketch)

| Method | Path | Maps to |
|---|---|---|
| `POST` | `/migrations` `{name}` | `gindog.CreateMigration` |
| `GET`  | `/migrations` | `p.Status` |
| `POST` | `/migrations/up` | `p.Up` |
| `POST` | `/migrations/down` | `p.Down` |
| `POST` | `/migrations/redo` | down + up |
| `POST` | `/migrations/reset` | loop down |
| `GET`  | `/migrations/drift` | `p.Drift` |
| `POST` | `/schema/dump` | `p.SchemaDump` |
| `POST` | `/schema/apply` `{snapshot}` | `gindog.ReadSnapshot` + `p.SchemaApply` |
| `POST` | `/schema/diff` `{scratch_dsn}` | `p.SchemaDiff` |
| `POST` | `/schema/preview` `{scratch_dsn}` | `p.SchemaPreview` |
| `POST` | `/seeds` `{name}` | `generator.CreateSeed` |
| `GET`  | `/seeds` | `p.SeedStatus` |
| `POST` | `/seeds/{name}/apply?force=…` | `p.ApplySeed` |
| `POST` | `/seeds/apply-all?force=…` | `p.ApplyAllSeeds` |
| `POST` | `/generate` | `generator.New(...).Generate(ctx)` |
| `GET`  | `/version` | `cli.Version` |

All responses JSON. Errors → `application/problem+json` (RFC 7807). Use only
`net/http` + stdlib `encoding/json` — no router dependency.

#### Sample request/response bodies (for reference)

```jsonc
// POST /migrations  → 201
// req: { "name": "add_users_table" }
// res:
{
  "version":   "20260605143022",
  "name":      "add_users_table",
  "up_path":   "gindog/migrations/20260605143022_add_users_table.up.sql",
  "down_path": "gindog/migrations/20260605143022_add_users_table.down.sql"
}

// GET /migrations  → 200
{
  "migrations": [
    {
      "version":          "20260601120000",
      "name":             "init",
      "applied":          true,
      "applied_at":       "2026-06-01T12:05:11Z",
      "duration_ms":      42,
      "current_checksum": "a1b2c3d4...",
      "applied_checksum": "a1b2c3d4...",
      "checksum_changed": false,
      "out_of_order":     false
    }
  ]
}

// POST /migrations/up  → 200
{ "applied": [ { "version": "20260603090000", "name": "add_users_table" } ] }

// POST /migrations/down  → 200
{ "reverted": { "version": "20260604080000", "name": "add_index" } }
// or: { "reverted": null } when nothing was applied

// POST /migrations/redo  → 200
{
  "reverted":  { "version": "20260604080000", "name": "add_index" },
  "reapplied": [ { "version": "20260604080000", "name": "add_index" } ]
}

// POST /migrations/reset  → 200
{ "reverted": [ /* every applied migration, newest first */ ] }

// GET /migrations/drift  → 200
{
  "issues": [
    {
      "kind":    "checksum_changed",   // or "orphaned" | "out_of_order"
      "version": "20260601120000",
      "name":    "init",
      "detail":  "applied checksum a1b2c3d4, current file ee9988aa"
    }
  ]
}

// POST /schema/dump  → 200
// req: {} or { "dsn": "postgres://..." }
{
  "dialect":      "postgres",
  "head_version": "20260604080000",
  "dumped_at":    "2026-06-05T14:30:22Z",
  "db_version":   "PostgreSQL 17.2 on aarch64-apple-darwin...",
  "sql":          "CREATE TABLE users (...);\n"
}

// POST /schema/apply  → 204 No Content
// req: { "dialect": "postgres", "head_version": "...", "sql": "..." }
// or:  { "path": "gindog/schema.sql" }

// POST /schema/diff  → 200
// req: { "scratch_dsn": "postgres://localhost/scratch?sslmode=disable" }
{ "diff": "--- live\n+++ migrations\n@@ ...\n" }   // "" when schemas match

// POST /schema/preview  → 200 (same shape as diff)

// POST /seeds  → 201
{
  "version":      "20260605143022",
  "name":         "hello",
  "package_name": "hello",
  "dir":          "gindog/seeds/20260605143022_hello",
  "files": [
    "gindog/seeds/20260605143022_hello/query.sql",
    "gindog/seeds/20260605143022_hello/runner.go",
    "gindog/seeds/20260605143022_hello/query.sql.go"
  ],
  "rebuild_required": true
}

// GET /seeds  → 200
{ "seeds": [ { "version": "...", "name": "hello", "applied": true, ... } ] }

// POST /seeds/{name}/apply?force=true  → 200
{ "result": { "version": "...", "name": "hello", "applied": true, "duration_ms": 18 } }

// POST /seeds/apply-all?force=true  → 200
{ "results": [ /* one per registered seed */ ] }

// POST /generate  → 200
{
  "sqlc_config_written":  "gindog/sqlc.yaml",
  "registry_written":     "gindog/seeds/registry.go",
  "seeds_discovered":     2,
  "sqlc_generate_ran":    true
}

// GET /version  → 200
{ "version": "0.4.1" }
```

Error envelope (RFC 7807 problem+json):
```jsonc
{
  "type":   "about:blank",
  "title":  "invalid migration name",
  "status": 400,
  "detail": "\"Add Users\" is not a valid migration name (must match ^[a-z][a-z0-9_]*$)"
}
```

### Mid-design correction — "where do migration SQL files come from?"

The original `POST /migrations` shape only scaffolds empty template files
— exactly what the CLI does (you'd edit the files in your editor). For a
REST API client with no editor on the server, that's a dead end.

Proposed fixes (v1.5):

1. Extend `POST /migrations` to accept optional `up_sql`/`down_sql`:
   ```jsonc
   { "name": "add_users_table",
     "up_sql":   "CREATE TABLE users (...);",
     "down_sql": "DROP TABLE users;" }
   ```
2. Add `GET /migrations/{version}` — return SQL bodies (already in
   `gindog.CollectMigrations` output).
3. Add `PUT /migrations/{version}` — overwrite SQL bodies; `409 Conflict`
   when applied + checksum mismatch (drift guard).

**Implication:** the server's filesystem becomes the source of truth.
Fits local dev tooling / internal admin UI; **not** a deployed service.

---

## Design v2 (current direction) — Session + Job model

> User's response to v1: "I don't really like this. Let's rethink. In the
> REST API, we don't have a filesystem of the machine. If it is serving
> many people, we need a session-based, two-phase apply model."

### Workflow (verbatim from user, numbering normalized)

```
1.  session init        — return current migrations status + schema.
                          Operative even with no DB connection.
                          Use case: download/save all migrations.

  ┌─ per-migration add ────────────────────────────────────────────┐
  │ 2. add init    — create a file in the session living in a tmp │
  │                  path / redis stream / etc. Returns file       │
  │                  metadata + empty file.                        │
  │ 3. add commit  — update the actual migration file (only       │
  │                  touches the file within this add session).   │
  └────────────────────────────────────────────────────────────────┘

  ┌─ per-migration edit (not-yet-run migrations only) ─────────────┐
  │ 4. edit init   — open a session to edit an already-committed,  │
  │                  not-yet-applied migration file.               │
  │ 5. edit commit — save the file.                                │
  └────────────────────────────────────────────────────────────────┘

6.  session commit      — save everything we did so far. Not applied yet.
7.  session job         — create a job, return the schema diff + an
                          explanation of the operation.
8.  session confirm job — confirm the job after seeing the diff.
9.  session apply       — start the apply, return job_id. Requires the
                          verify (token) from step 8.

10. job <id>            — get job status.
11. job list            — list jobs.
```

### Why this is better than v1

- **Sessions = per-user workspaces.** Concurrent authors don't collide
  because each has their own staging area.
- **Two-phase apply.** Diff is computed and shown; nothing runs until
  the operator acks with a token. Hard to "accidentally drop a table
  over HTTP."
- **No required filesystem from client POV.** Migrations are first-class
  API objects, not opaque pointers to a server path the client can't see.
- **`session init` works without DB.** Author offline → push later.
- **Add init / commit split.** Slot reservation prevents two sessions
  from picking the same timestamp.

### What this implies for gindog the library

This is **not** a "wrap the CLI" example anymore. It's a real library
extension. Estimated 600–1000 LOC of new library code + ~400 LOC for
the REST example. New surface needed:

- **`MigrationSource` interface** — current `gindog.CollectMigrations(dir)`
  becomes `FSSource` (one implementation); a new `DBSource` reads staged
  migrations from a table. `pg.Provider` takes a `Source` instead of a
  hard-coded directory.
- **Session store** — likely a new sub-package `gindog/session` with
  CRUD over `gindog_sessions` / `gindog_session_migrations` tables
  (new migrations for gindog's own bookkeeping).
- **Job runner** — `gindog/job` sub-package: state machine + worker;
  jobs persisted to `gindog_jobs` table.
- **Preview-against-staged-SQL** — `p.SchemaPreview` currently mirrors
  live and applies whatever's in the migrations dir; needs an overload
  that takes an in-memory `[]gindog.Migration` (the session's staged set).
- **Verify-token machinery** — small but cross-cutting.

### Open questions I raised (need user answers)

1. **Where do sessions live?** In-memory (lost on restart) vs Redis
   (new dep) vs `gindog_sessions` table (no new dep, couples to target
   DB) vs pluggable. Lean: `gindog_sessions` table.

2. **What does `session commit` durably write to?**
   - The live `gindog/migrations/` directory on the server (FS is back).
   - A new `gindog_session_migrations` table that `p.Up` learns to read
     from (no FS at all).
   - A pluggable `MigrationSource` interface — FS or DB, caller picks.
   
   Option 2 or 3 makes this design coherent. Option 1 reintroduces the
   v1 problem.

3. **Two sessions commit overlapping versions?** Probably first-commit
   wins, second gets `409 Conflict`. Need to confirm.

4. **Edit scope.** "Not yet run" is a property of the live DB at the
   moment of `edit init`. If session A is editing v100 and session B
   applies v100 in between, A's `edit commit` has to fail (checksum-
   style guard).

5. **Job model states.** `awaiting_confirm` → `confirmed` → `running` →
   `succeeded` | `failed` | `rolled_back`? Does "apply" mean only `up`
   or do `down`/`redo`/`reset` all go through jobs? Argument for all:
   reset is the scariest op of all.

6. **`session init` payload.** Just metadata (versions, names, applied
   flags), or the full SQL body of every existing migration so the
   client can show "here's the cumulative schema"? User's phrase
   "download/save them" suggests bodies are included.

7. **Verify token shape.** Suggest: `session confirm job` returns a
   `verify_token` that's a hash of `(job_id, diff_content)` — if diff
   changes between view and apply, token invalidated. Prevents TOCTOU.

8. **Is `apply` idempotent on job_id?** Retry safety.

9. **Seeds — same model?** Only migrations were described. Seeds should
   probably reuse the session/job machinery; otherwise two parallel surfaces.

10. **`schema diff` / `schema dump` as standalone reads** outside the
    session model, or as jobs too? Lean: keep as plain reads (no state
    mutation).

---

## Pending decisions (resume tomorrow from here)

User was about to answer these `AskUserQuestion` items but interrupted
the conversation to save context:

### Q1 — Where should sessions and jobs be persisted?
- **(Recommended)** Postgres tables (`gindog_sessions`, `gindog_jobs`) —
  no new infra dep, sits next to `gindog_migrations`, couples to target DB.
- Redis — faster, TTL on sessions, new dep, can't survive DB-only deploys.
- In-memory only — simplest, fine for the example, lost on restart, no
  horizontal scale.
- Pluggable store interface — Postgres + memory impls. Most flexible, most code.

### Q2 — How should migration SQL be stored between session commit and apply?
- **(Recommended)** New `gindog_session_migrations` table; introduce
  `MigrationSource` interface. Truly no-filesystem. Cleanest separation.
  Biggest library change, pays off.
- Write to `gindog/migrations/` on session commit; existing flow takes
  over. Minimal library change, reuses current collector. But brings
  filesystem back as the source of truth — the thing we wanted to avoid.
- Both — let the caller choose at Provider construction. Pluggable source
  interface. More code, more flexibility.

### Q3 — Should down / redo / reset also go through the job + verify flow?
- **(Recommended)** Yes, all destructive ops are jobs. Reset is the
  scariest op of all — same two-phase verify makes sense. Consistent surface.
- Only `up` is a job; `down`/`redo`/`reset` stay synchronous. Smaller
  surface, but the most dangerous op (reset) has the weakest guardrails.

### Q4 — Real library feature, or kept as an example that ships its own session/job code?
- **(Recommended)** Real library feature in gindog + example consumes it.
  Sessions/jobs/sources land in gindog itself. Every consumer benefits
  (future MCP tools, UIs). Bigger upfront cost.
- All session/job logic lives in the example. gindog stays small; example
  is self-contained but heavier (~1000+ LOC). Hard to reuse from other servers.

---

## Next steps once Q1–Q4 are answered

1. Lock the storage and source decisions (Q1, Q2).
2. Decide library vs example scope (Q4) — this drives PR size + sequencing.
3. Sketch endpoint shapes for v2 design (sessions, jobs, verify tokens).
4. Define table schemas for whichever bookkeeping tables Q1 calls for.
5. Define `MigrationSource` interface (if Q2 chooses option 2 or 3).
6. Resolve the remaining open questions (3, 4, 5, 7, 8, 9, 10 above).
7. Implementation order: library primitives first (Source, session store,
   job runner) → REST example on top → docs + curl examples.

## Reference: files read during the investigation

- `examples/01-library-usage/main.go`, `examples/01-library-usage/README.md`
- `doc.go`, `migration.go`, `status.go`, `config.go`, `snapshot.go`, `collect.go`
- `pg/provider.go`, `pg/migrate.go`, `pg/schema.go`, `pg/seed.go`
- `cli/cli.go`, `cli/create.go`, `cli/migrate.go`, `cli/seed.go`,
  `cli/generate.go`, `cli/provider.go`
- `generator/generator.go`
