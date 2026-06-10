# SaaS example

End-to-end walkthrough of the v1 peng workflow: schema migrations,
a Go seed that calls sqlc-generated INSERTs with bcrypt-hashed
passwords, and the prebuilt peng CLI driving the whole loop.

There is **no per-project peng binary** — you install the peng
CLI once and use it everywhere. The only Go module in the example is
`.peng/go.mod`, which exists so `peng build` can compile the
seed-runner.

## Layout

```
saas/
└─ .peng/
   ├─ peng.yaml                                config (dialect, DSN)
   ├─ go.mod                                     module peng-cli — pgx + crypto
   ├─ .gitignore                                 hides bin/ and generated dispatcher
   ├─ sqlc.yaml                                  written by `peng seed create --go`
   ├─ migrations/
   │   ├─ 20260604000100_create_orgs.up.sql
   │   ├─ 20260604000100_create_orgs.down.sql
   │   ├─ 20260604000200_create_users.up.sql
   │   └─ 20260604000200_create_users.down.sql
   └─ seeds/
       └─ 20260604001000_demo_org/
           ├─ query.sql                          hand-edited (sqlc input)
           ├─ seed.go                            hand-edited; `Run(ctx, *pgx.Conn)`
           ├─ query.sql.go                       sqlc-generated (after `peng generate`)
           ├─ db.go                              sqlc-generated
           └─ models.go                          sqlc-generated
```

## Running it

```sh
# Namespaced so a global DATABASE_URL set by direnv/.zshrc for some
# other project doesn't quietly hijack peng.
export PENG_DATABASE_URL=postgres://localhost:5432/peng_example?sslmode=disable

# 1. Apply migrations
peng up

# 2. Generate the sqlc code for the demo_org seed
peng generate

# 3. Compile the seed-runner (one binary per OS/arch under .peng/bin/)
peng build

# 4. Apply the demo seed — the bookkeeping table records it
peng seed apply demo_org

# 5. Re-apply: run-once gate skips, exit 0
peng seed apply demo_org

# 6. Force a re-run when the data needs refreshing
peng seed apply demo_org --force
```

## The seed

`.peng/seeds/20260604001000_demo_org/seed.go` is the user-written
entry point. The seed-runner subprocess opens a pgx connection from
`PENG_DSN` and calls `Run(ctx, *pgx.Conn)`. We open our own tx so
the multi-INSERT work either lands atomically or rolls back:

```go
func Run(ctx context.Context, conn *pgx.Conn) error {
    tx, err := conn.Begin(ctx)
    if err != nil { return err }
    defer tx.Rollback(ctx)

    q := New(tx) // sqlc-generated Queries in the same package
    org, err := q.CreateDemoOrg(ctx, CreateDemoOrgParams{...})
    if err != nil { return err }

    pw, _ := bcrypt.GenerateFromPassword([]byte("demo-password"), bcrypt.DefaultCost)
    if _, err := q.CreateDemoUser(ctx, CreateDemoUserParams{
        OrgID: org.ID, PasswordHash: string(pw), ...,
    }); err != nil { return err }

    return tx.Commit(ctx)
}
```

peng records the bookkeeping row in `peng_seeds` only after
`Run` returns nil. If `Run` fails, the seed stays pending so a
re-run can retry after fixing the underlying issue.

## Adding a SQL-only seed

For seeds that don't need Go, skip the Go package entirely:

```sh
peng seed create cleanup_test_users
# Writes .peng/seeds/<version>_cleanup_test_users.sql — edit and apply.
peng seed apply cleanup_test_users
```

No `peng build` step is required for SQL-only seeds; peng's CLI
runs them inline via pgx.

## What peng build actually does

`peng build`:

1. Discovers Go seed directories under `.peng/seeds/`
2. (Re)generates `.peng/cmd/seed-runner/main.go` — a tiny dispatcher
   that blank-imports every Go seed and routes `--seed=<name>`
3. Runs `go mod tidy` inside `.peng/` to pick up any new imports
4. Runs `go build -o bin/seed-runner ./cmd/seed-runner` with
   `CGO_ENABLED=0` so the output is fully static and portable

For CI/CD that ships compiled artifacts to a Go-less runtime:

```sh
peng build --target linux/amd64
# -> .peng/bin/seed-runner-linux-amd64
```

`peng seed apply` prefers the host-suffixed binary; cross-built
artifacts coexist with the host build.

## MCP

The prebuilt peng CLI ships an MCP stdio server. Point your MCP
client at it:

```json
{
  "mcpServers": {
    "saas-db": { "command": "peng", "args": ["mcp"] }
  }
}
```

The LLM then sees 12 tools (`migrate_status`, `migrate_up`,
`seed_apply`, etc.) — destructive ones gated by `confirm: true`.
