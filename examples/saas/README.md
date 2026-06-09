# SaaS example

End-to-end walkthrough of the v1 gindog workflow: schema migrations,
a Go seed that calls sqlc-generated INSERTs with bcrypt-hashed
passwords, and the prebuilt gindog CLI driving the whole loop.

There is **no per-project gindog binary** — you install the gindog
CLI once and use it everywhere. The only Go module in the example is
`.gindog/go.mod`, which exists so `gindog build` can compile the
seed-runner.

## Layout

```
saas/
└─ .gindog/
   ├─ gindog.yaml                                config (dialect, DSN)
   ├─ go.mod                                     module gindog-cli — pgx + crypto
   ├─ .gitignore                                 hides bin/ and generated dispatcher
   ├─ sqlc.yaml                                  written by `gindog seed create --go`
   ├─ migrations/
   │   ├─ 20260604000100_create_orgs.up.sql
   │   ├─ 20260604000100_create_orgs.down.sql
   │   ├─ 20260604000200_create_users.up.sql
   │   └─ 20260604000200_create_users.down.sql
   └─ seeds/
       └─ 20260604001000_demo_org/
           ├─ query.sql                          hand-edited (sqlc input)
           ├─ seed.go                            hand-edited; `Run(ctx, *pgx.Conn)`
           ├─ query.sql.go                       sqlc-generated (after `gindog generate`)
           ├─ db.go                              sqlc-generated
           └─ models.go                          sqlc-generated
```

## Running it

```sh
# Namespaced so a global DATABASE_URL set by direnv/.zshrc for some
# other project doesn't quietly hijack gindog.
export GINDOG_DATABASE_URL=postgres://localhost:5432/gindog_example?sslmode=disable

# 1. Apply migrations
gindog up

# 2. Generate the sqlc code for the demo_org seed
gindog generate

# 3. Compile the seed-runner (one binary per OS/arch under .gindog/bin/)
gindog build

# 4. Apply the demo seed — the bookkeeping table records it
gindog seed apply demo_org

# 5. Re-apply: run-once gate skips, exit 0
gindog seed apply demo_org

# 6. Force a re-run when the data needs refreshing
gindog seed apply demo_org --force
```

## The seed

`.gindog/seeds/20260604001000_demo_org/seed.go` is the user-written
entry point. The seed-runner subprocess opens a pgx connection from
`GINDOG_DSN` and calls `Run(ctx, *pgx.Conn)`. We open our own tx so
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

gindog records the bookkeeping row in `gindog_seeds` only after
`Run` returns nil. If `Run` fails, the seed stays pending so a
re-run can retry after fixing the underlying issue.

## Adding a SQL-only seed

For seeds that don't need Go, skip the Go package entirely:

```sh
gindog seed create cleanup_test_users
# Writes .gindog/seeds/<version>_cleanup_test_users.sql — edit and apply.
gindog seed apply cleanup_test_users
```

No `gindog build` step is required for SQL-only seeds; gindog's CLI
runs them inline via pgx.

## What gindog build actually does

`gindog build`:

1. Discovers Go seed directories under `.gindog/seeds/`
2. (Re)generates `.gindog/cmd/seed-runner/main.go` — a tiny dispatcher
   that blank-imports every Go seed and routes `--seed=<name>`
3. Runs `go mod tidy` inside `.gindog/` to pick up any new imports
4. Runs `go build -o bin/seed-runner ./cmd/seed-runner` with
   `CGO_ENABLED=0` so the output is fully static and portable

For CI/CD that ships compiled artifacts to a Go-less runtime:

```sh
gindog build --target linux/amd64
# -> .gindog/bin/seed-runner-linux-amd64
```

`gindog seed apply` prefers the host-suffixed binary; cross-built
artifacts coexist with the host build.

## MCP

The prebuilt gindog CLI ships an MCP stdio server. Point your MCP
client at it:

```json
{
  "mcpServers": {
    "saas-db": { "command": "gindog", "args": ["mcp"] }
  }
}
```

The LLM then sees 12 tools (`migrate_status`, `migrate_up`,
`seed_apply`, etc.) — destructive ones gated by `confirm: true`.
