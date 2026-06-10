# Library usage example

gindog is a normal Go library. This example shows how to drive its
**migration surface** from your own program — no `gindog` CLI involved.

```sh
mkdir -p migrations
cat > migrations/00000000000001_demo.up.sql <<'SQL'
CREATE TABLE IF NOT EXISTS demo (id BIGSERIAL PRIMARY KEY);
SQL
cat > migrations/00000000000001_demo.down.sql <<'SQL'
DROP TABLE demo;
SQL

export DATABASE_URL=postgres://localhost/library_usage_demo?sslmode=disable
go run .
```

The same Provider API the CLI uses is available to you:

```go
p, _ := pg.NewProvider(gindog.Config{
    Dialect:       gindog.DialectPostgres,
    MigrationsDir: "./migrations",
}, pool)

p.Up(ctx)        // apply pending
p.Down(ctx)      // revert most recent
p.Status(ctx)    // tabular state
```

## Why no seed API

Seeds are a CLI-only concept in v1. The seed-runner subprocess that
`gindog build` compiles lives in `.gindog/bin/seed-runner` and runs
out-of-process from your binary; there's no library equivalent.

If you need data fixtures inside your own Go program, write the SQL
directly against the pool — you already have `pgx` in your hand.

## When to use this

- Embedding migrations in your application's startup
- Building a custom administrative tool that wraps gindog's primitives
- Driving gindog from tests (alongside or instead of testcontainers)

If you want the standard CLI surface plus seed support, see
`examples/03-saas/` and use the prebuilt `gindog` binary.
