# gindog-viz

Terminal UI companion for [gindog](https://github.com/2kims/gindog) —
an interactive schema explorer (and planned live query editor) built
with [ratatui](https://ratatui.rs).

Distributed alongside `gindog` in release archives. Standalone use
is possible but the intended workflow is:

```sh
gindog schema viz
# gindog queries the schema, pipes the JSON to gindog-viz on stdin
```

## Build

```sh
cargo build --release
# target/release/gindog-viz
```

## Wire protocol

gindog-viz reads a `gindog.Schema` JSON document from stdin. The Go
side definition is in `gindog/schema.go`; the Rust mirror is in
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

See `docs/gindog-viz.md` in the gindog repo for the full design.
