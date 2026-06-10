# peng-tui

Terminal UI companion for [peng](https://github.com/2kims/peng) —
an interactive schema explorer (and planned live query editor) built
with [ratatui](https://ratatui.rs).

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

## Status

- Phase 0 (this version): scaffold, JSON deserialize, minimal "hello"
  screen showing schema counts.
- Phase 1 (next): explorer TUI — table/view/function tree + detail
  pane + search.
- Phase 2: diagram canvas (boxes + arrows via Graphviz layout).
- Phase 3: live query editor against the database.

See `docs/peng-tui.md` in the peng repo for the full design.
