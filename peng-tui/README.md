# peng-tui

Terminal UI companion for [peng](https://github.com/2kims/peng) —
an interactive schema explorer, diagram view, SQL editor, and
migration/query runner built with [ratatui](https://ratatui.rs).

Distributed alongside `peng` in release archives. Standalone use
is possible but the intended workflow is:

```sh
peng tui
# peng queries the schema, pipes the JSON to peng-tui on stdin
```

## Build

```sh
cargo build --release
# target/release/peng-tui
```

## Wire protocol

peng-tui reads a `peng.Schema` JSON document from stdin. The Go
side definition is in `peng/schema.go`; the Rust mirror is in
`src/wire.rs`. Both pin to `SchemaWireVersion = 1` / `SUPPORTED_VERSION = 1`
today. Additive changes within a version stay back-compatible; breaking
shape changes bump the version on both sides.

## Features

- **Explorer** — table/view/function tree with a detail pane (columns,
  primary key, inbound/outbound foreign keys, indexes) and search.
- **Diagram view** (`d`) — boxes-and-arrows schema canvas laid out by
  Graphviz `dot` (the bundled sibling binary is preferred over `PATH`),
  with zoom (`+`/`-`/`0`) and spatial selection.
- **SQL editor + results** (`E` / `R`) — run SQL against the live
  database with `Ctrl+Enter`, `F5` or `Ctrl+R`.
- **Migrations panel** (`m`) — migration file tree, content preview,
  `Ctrl+N` to create a migration, and a schema preview of what pending
  migrations would change.
- **Named queries panel** (`Shift+Q`) — run `.peng/queries/*.sql` with
  an editable `@param` form and live SQL preview.
- **Workspace tabs** — `Ctrl+T` / `Ctrl+W` to open/close, `{` / `}`
  (or `F2` / `F3`) to switch.

Press `?` inside the TUI for the full key map.

## Live operations

Beyond the initial schema document on stdin, peng-tui spawns its own
`peng serve --ipc` child (sibling binary first, then `PATH`) and drives
live operations — migration status, schema preview/diff, drift, query
execution, file-watch events — over LSP-style framed JSON. It forwards
`PENG_DATABASE_URL`, `PENG_MIGRATIONS_DIR` and `PENG_QUERIES_DIR` to
the child as `--live-dsn`, `--migrations-dir` and `--queries-dir`.
