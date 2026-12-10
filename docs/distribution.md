# Distribution model

There is **one** peng binary — the prebuilt CLI you install once via `go install` or from GitHub Releases. There is no per-project binary.

For Go seeds, `peng build` compiles a separate **seed-runner** binary into `.peng/bin/`. That binary is project-local but isn't itself "peng"; it's a tiny dispatcher that links in every Go seed package and exec()s the right one when asked.

This page explains why the design landed here, after rejecting three alternatives.

## Install channels

Normal users should install a prebuilt release. Those archives include:

- `peng`
- `peng-tui`
- bundled Graphviz `dot`

Install script:

```sh
curl -fsSL https://raw.githubusercontent.com/2kims/peng/main/install.sh | sh
```

The script detects OS/arch, downloads the matching GitHub release archive, verifies `checksums.txt`, and installs all three binaries. It defaults to `$HOME/.local/bin` and accepts overrides:

```sh
VERSION=v0.1.0 BINDIR=/usr/local/bin sh install.sh
```

Homebrew:

```sh
brew install --cask 2kims/tap/peng
```

The Homebrew cask installs `peng`, `peng-tui`, and the bundled `dot` on PATH.

Source installs remain available for contributors:

```sh
make install BINDIR=$HOME/.local/bin
```

Source installs require Go and Rust because they build locally. Prebuilt installs do not.

## What the user sees

After `peng init`:

```
your-project/
└─ .peng/
   ├─ peng.yaml
   ├─ go.mod                  module peng-cli
   ├─ .gitignore
   ├─ migrations/
   └─ seeds/
```

To apply a SQL seed: just `peng seed apply <name>`. No Go toolchain involved.

To apply a Go seed: `peng build` once (needs `go` on PATH), then `peng seed apply <name>` (does not). For development, `peng seed apply` auto-detects a stale seed-runner and rebuilds if `go` is on PATH.

The MCP client config points at the single peng binary:

```json
{
  "mcpServers": {
    "myapp": { "command": "peng", "args": ["mcp"] }
  }
}
```

## How seeds reach the runtime

### SQL seeds
The peng CLI opens its pgx connection, executes the file's contents inside a transaction, and commits the bookkeeping row in the same tx. Nothing to compile.

### Go seeds
The flow is split across two processes:

1. `peng build` (the peng CLI):
   - Scans `.peng/seeds/*/` for Go seed packages
   - Generates `.peng/cmd/seed-runner/main.go` — blank-imports every package, switches on `--seed=<name>`
   - Runs `go mod tidy` then `go build -o .peng/bin/seed-runner ./cmd/seed-runner` with `CGO_ENABLED=0`

2. `peng seed apply <name>` (the peng CLI):
   - Acquires the peng session lock; opens its own pgx tx for bookkeeping
   - exec()s `.peng/bin/seed-runner --seed=<name>` with `PENG_DSN=<dsn>`
   - The seed-runner subprocess opens its own pgx connection and calls `Run(ctx, *pgx.Conn)`
   - On exit 0, peng INSERTs the `peng_seeds` row and commits

peng can't share an open Postgres transaction across an OS process boundary, so the seed-runner owns its own tx. See [seeds.md](seeds.md) for the failure-mode contract.

## Alternatives we rejected

### A. Hot-load Go seed code into the peng CLI

Use Go's `plugin` package, or an interpreter like `yaegi`, to load seeds at runtime without a build step.

- **Pro:** truly one binary, zero project setup.
- **Con:** `plugin` is Linux/macOS-only, brittle across Go versions, and broken under static linking. `yaegi` has incomplete stdlib coverage, pgx breaks often, performance is poor, and debugging is awful. Neither is production-grade for this use case.

### B. Generic peng binary that shells out to `go run` for every seed

Don't build anything; just `go run ./seeds/<dir>` for each seed.

- **Pro:** no build step at all.
- **Con:** cold `go run` is 3–8 seconds; even with build cache, 1–2 seconds per invocation. An LLM (or a `peng seed apply --all` over a dozen seeds) eats 10+ seconds of compile time per pass. And the apply host still needs `go` for every call, defeating the "no Go on prod" goal.

### C. Per-project peng binary (v0 pattern)

Every project builds its own `peng` binary that blank-imports its seed registry. This was the prototype's model; the current design removes it.

- **Pro:** seeds are statically linked into "the peng binary," conceptually neat.
- **Con:** users had to maintain a `cmd/peng/main.go`, rebuild after every `seed create`, point MCP at a project-specific binary path, and could never use the prebuilt CLI for seed operations. The "build your own binary" instruction was the most-asked-about gotcha. And forcing the `cmd/peng` import to use `peng/seeds/...` ruled out hiding everything under `.peng/` — Go's package scanner refuses dot-prefixed directories.

The current design splits "the CLI tool" (prebuilt, generic) from "the seed-runner" (project-local, regenerated). The CLI is the same binary everywhere; the seed-runner is small, cheap to rebuild, and only matters on hosts that apply seeds.

## Apply-time toolchain requirements

| Seed kind | Apply-host needs… |
|---|---|
| SQL | peng CLI only |
| Go (binary already built) | peng CLI only |
| Go (binary missing or stale) | peng CLI + Go toolchain (auto-rebuild) |

For CI/CD that strictly separates build and deploy environments:

```yaml
- name: build
  image: golang:1.25
  steps:
    - run: peng build --target linux/amd64
    - run: tar czf seed-runner.tar.gz .peng/bin/seed-runner-linux-amd64

- name: deploy
  image: ubuntu:24.04                 # no go required
  steps:
    - run: tar xzf seed-runner.tar.gz -C .peng/bin/
    - run: peng seed apply --all
```

`peng seed apply` prefers a host-suffixed binary (`seed-runner-linux-amd64` on Linux x86_64), then falls back to the plain `seed-runner` — so a host build coexists with cross-built artifacts.

## How goose handles this

Goose has the same problem with its Go migrations (functions instead of SQL). Goose's answer: the user builds a custom binary that imports goose and calls `goose.AddMigration(...)` from `init()`. The peng prototype did the same. The current design diverges by separating the CLI from the seed-runner — keeping the CLI generic while still letting users write Go-with-pgx seeds.

## Cross-references

- [seeds.md](seeds.md) — the two seed shapes, the transactional contract, the apply-time rebuild behavior
- [mcp.md](mcp.md) — the MCP server is the same single peng binary
- [migrations.md](migrations.md) — migrations are always plain SQL; no build step ever
