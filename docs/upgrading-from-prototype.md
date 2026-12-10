# Upgrading from the prototype

The first published release (v0.1.0) is a one-time breaking change from the untagged prototype. The wire is **CLI surface + directory layout + seed shape**; once you've migrated, future releases follow normal semver.

## What changed

1. **No more per-project `cmd/peng/main.go`.** The prebuilt peng CLI handles everything; you don't compile your own binary. `peng init` no longer scaffolds this file.
2. **`peng/` → `.peng/`.** All peng-managed files move under a dot-prefixed, self-contained Go module named `peng-cli`. Your application's `go.mod` is no longer involved.
3. **`pg.RegisterSeed` is gone.** Seeds are discovered from disk at apply time, not registered in-process. The whole `peng/seeds/registry.go` codegen path is removed.
4. **Two seed shapes.** SQL seeds are top-level `.peng/seeds/<v>_<name>.sql` files; Go seeds are `.peng/seeds/<v>_<name>/` directories. `peng seed create` defaults to SQL; pass `--go` for the Go shape.
5. **Go seed signature changes.** `Run(ctx context.Context, tx pgx.Tx)` → `Run(ctx context.Context, conn *pgx.Conn)`. The seed-runner subprocess opens its own connection; you manage your own transaction inside `Run` when you need one.
6. **New `peng build` command.** Compiles the seed-runner binary at `.peng/bin/seed-runner` from your Go seed packages.

## Upgrade walkthrough

This is what to do in an existing prototype project. Substitute `<modpath>` for whatever your `go.mod` declares.

### 1. Install the current CLI

```sh
go install github.com/2kims/peng/cmd/peng@latest
# or grab the prebuilt binary from GitHub Releases
```

### 2. Move the directory

```sh
git mv peng .peng
git mv peng.yaml .peng/peng.yaml
```

### 3. Delete the per-project binary scaffold

```sh
git rm -r cmd/peng
```

If `cmd/peng` was the only Go module under `cmd/`, also clean up the now-empty directory:

```sh
rmdir cmd 2>/dev/null
```

### 4. Delete the generated seed registry

```sh
git rm .peng/seeds/registry.go
```

### 5. Add `.peng/go.mod` and `.peng/.gitignore`

Easiest: re-run `peng init --force`. It writes the new `.peng/go.mod` (module name `peng-cli`, pgx pinned), the `.peng/.gitignore`, and leaves your existing migrations + seeds alone. The `--force` only rewrites the scaffolded config files; it does not touch SQL or Go you've authored.

Alternatively, create them by hand:

```sh
cat > .peng/go.mod <<'EOF'
module peng-cli

go 1.25

require github.com/jackc/pgx/v5 v5.10.0
EOF

cat > .peng/.gitignore <<'EOF'
bin/
cmd/seed-runner/
go.sum
EOF
```

### 6. Convert each Go seed

Each `.peng/seeds/<v>_<name>/runner.go` becomes `seed.go` with the new signature. The diff is minimal:

```diff
-package demo_org
-
-import (
-    "context"
-    "github.com/jackc/pgx/v5"
-)
-
-func Run(ctx context.Context, tx pgx.Tx) error {
-    q := New(tx)
-    // ... your seed body
-    return nil
-}
+package demo_org
+
+import (
+    "context"
+    "github.com/jackc/pgx/v5"
+)
+
+func Run(ctx context.Context, conn *pgx.Conn) error {
+    tx, err := conn.Begin(ctx)
+    if err != nil { return err }
+    defer tx.Rollback(ctx)
+
+    q := New(tx)
+    // ... your seed body
+    return tx.Commit(ctx)
+}
```

Rename the file:

```sh
git mv .peng/seeds/<v>_<name>/runner.go .peng/seeds/<v>_<name>/seed.go
```

If you have many seeds, the change is mechanical — same `New(tx)`, same query calls, same imports; only the signature and the `Begin/Commit` wrapping changes.

### 7. Update the MCP client config

If you'd pointed an MCP client at `./bin/peng`, switch it to the prebuilt `peng`:

```diff
 {
   "mcpServers": {
-    "myapp": { "command": "./bin/peng", "args": ["mcp"] }
+    "myapp": { "command": "peng", "args": ["mcp"] }
   }
 }
```

### 8. Rebuild and apply

```sh
peng generate      # regenerates .peng/sqlc.yaml + sqlc-generated *.go in each seed
peng build         # compiles .peng/bin/seed-runner
peng seed status   # verify nothing broke
```

The `peng_migrations` and `peng_seeds` bookkeeping tables are unchanged — your existing applied-state survives the upgrade.

## What didn't change

- Migration file format (`<version>_<name>.{up,down}.sql`) and execution semantics (one tx per migration including the bookkeeping insert)
- `peng up / down / redo / reset / status / drift` behavior
- The MCP tool surface (12 tools, destructive-op gating)
- The `.env*` loader and the env precedence rules
- `pg.Provider`'s public API for library users — except the seed registration helpers, which are gone

## If anything went wrong

- **`peng seed apply <name>` errors with "no seed named ... in seeds dir"** — verify `.peng/seeds/` contains either a `<v>_<name>.sql` file or a `<v>_<name>/` directory whose name matches.
- **Go seed compile errors after `peng build`** — check the seed's `seed.go` signature: it must be `func Run(ctx context.Context, conn *pgx.Conn) error`. The seed package and all its dependencies must be listed in `.peng/go.mod` (`peng build` runs `go mod tidy` automatically).
- **`peng seed apply` says "seed-runner binary missing or stale and `go` toolchain not on PATH"** — install Go on this host, or build the seed-runner on a Go-capable host and ship `.peng/bin/seed-runner` as part of the deployment artifact.
