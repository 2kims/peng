# Distribution model

There is **one** gindog binary — the prebuilt CLI you install once via `go install` or from GitHub Releases. There is no per-project binary.

For Go seeds, `gindog build` compiles a separate **seed-runner** binary into `.gindog/bin/`. That binary is project-local but isn't itself "gindog"; it's a tiny dispatcher that links in every Go seed package and exec()s the right one when asked.

This page explains why the design landed here, after rejecting three alternatives.

## What the user sees

After `gindog init`:

```
your-project/
└─ .gindog/
   ├─ gindog.yaml
   ├─ go.mod                  module gindog-cli
   ├─ .gitignore
   ├─ migrations/
   └─ seeds/
```

To apply a SQL seed: just `gindog seed apply <name>`. No Go toolchain involved.

To apply a Go seed: `gindog build` once (needs `go` on PATH), then `gindog seed apply <name>` (does not). For development, `gindog seed apply` auto-detects a stale seed-runner and rebuilds if `go` is on PATH.

The MCP client config points at the single gindog binary:

```json
{
  "mcpServers": {
    "myapp": { "command": "gindog", "args": ["mcp"] }
  }
}
```

## How seeds reach the runtime

### SQL seeds
The gindog CLI opens its pgx connection, executes the file's contents inside a transaction, and commits the bookkeeping row in the same tx. Nothing to compile.

### Go seeds
The flow is split across two processes:

1. `gindog build` (the gindog CLI):
   - Scans `.gindog/seeds/*/` for Go seed packages
   - Generates `.gindog/cmd/seed-runner/main.go` — blank-imports every package, switches on `--seed=<name>`
   - Runs `go mod tidy` then `go build -o .gindog/bin/seed-runner ./cmd/seed-runner` with `CGO_ENABLED=0`

2. `gindog seed apply <name>` (the gindog CLI):
   - Acquires the gindog session lock; opens its own pgx tx for bookkeeping
   - exec()s `.gindog/bin/seed-runner --seed=<name>` with `GINDOG_DSN=<dsn>`
   - The seed-runner subprocess opens its own pgx connection and calls `Run(ctx, *pgx.Conn)`
   - On exit 0, gindog INSERTs the `gindog_seeds` row and commits

gindog can't share an open Postgres transaction across an OS process boundary, so the seed-runner owns its own tx. See [seeds.md](seeds.md) for the failure-mode contract.

## Alternatives we rejected

### A. Hot-load Go seed code into the gindog CLI

Use Go's `plugin` package, or an interpreter like `yaegi`, to load seeds at runtime without a build step.

- **Pro:** truly one binary, zero project setup.
- **Con:** `plugin` is Linux/macOS-only, brittle across Go versions, and broken under static linking. `yaegi` has incomplete stdlib coverage, pgx breaks often, performance is poor, and debugging is awful. Neither is production-grade for this use case.

### B. Generic gindog binary that shells out to `go run` for every seed

Don't build anything; just `go run ./seeds/<dir>` for each seed.

- **Pro:** no build step at all.
- **Con:** cold `go run` is 3–8 seconds; even with build cache, 1–2 seconds per invocation. An LLM (or a `gindog seed apply --all` over a dozen seeds) eats 10+ seconds of compile time per pass. And the apply host still needs `go` for every call, defeating the "no Go on prod" goal.

### C. Per-project gindog binary (v0 pattern)

Every project builds its own `gindog` binary that blank-imports its seed registry. This was v0's model; v1 removes it.

- **Pro:** seeds are statically linked into "the gindog binary," conceptually neat.
- **Con:** users had to maintain a `cmd/gindog/main.go`, rebuild after every `seed create`, point MCP at a project-specific binary path, and could never use the prebuilt CLI for seed operations. The "build your own binary" instruction was the most-asked-about gotcha. And forcing the `cmd/gindog` import to use `gindog/seeds/...` ruled out hiding everything under `.gindog/` — Go's package scanner refuses dot-prefixed directories.

The v1 design splits "the CLI tool" (prebuilt, generic) from "the seed-runner" (project-local, regenerated). The CLI is the same binary everywhere; the seed-runner is small, cheap to rebuild, and only matters on hosts that apply seeds.

## Apply-time toolchain requirements

| Seed kind | Apply-host needs… |
|---|---|
| SQL | gindog CLI only |
| Go (binary already built) | gindog CLI only |
| Go (binary missing or stale) | gindog CLI + Go toolchain (auto-rebuild) |

For CI/CD that strictly separates build and deploy environments:

```yaml
- name: build
  image: golang:1.25
  steps:
    - run: gindog build --target linux/amd64
    - run: tar czf seed-runner.tar.gz .gindog/bin/seed-runner-linux-amd64

- name: deploy
  image: ubuntu:24.04                 # no go required
  steps:
    - run: tar xzf seed-runner.tar.gz -C .gindog/bin/
    - run: gindog seed apply --all
```

`gindog seed apply` prefers a host-suffixed binary (`seed-runner-linux-amd64` on Linux x86_64), then falls back to the plain `seed-runner` — so a host build coexists with cross-built artifacts.

## How goose handles this

Goose has the same problem with its Go migrations (functions instead of SQL). Goose's answer: the user builds a custom binary that imports goose and calls `goose.AddMigration(...)` from `init()`. v0 gindog did the same. v1 diverges by separating the CLI from the seed-runner — keeping the CLI generic while still letting users write Go-with-pgx seeds.

## Cross-references

- [seeds.md](seeds.md) — the two seed shapes, the transactional contract, the apply-time rebuild behavior
- [mcp.md](mcp.md) — the MCP server is the same single gindog binary
- [migrations.md](migrations.md) — migrations are always plain SQL; no build step ever
