# peng-node Electron smoke test

A main-process-only Electron app (no window) that loads the add-on, applies
the bundled migrations in `migrations/` to a temporary database with `up`,
checks `engineInfo().sqliteVersion === '3.54.1'`, runs `PRAGMA
integrity_check(1)` and `PRAGMA quick_check(1)` on the engine's connection
through a `status` call (DSN `_pragma` parameters), checks `drift` is clean
and that a second `up` applies nothing. Exit status 0 on success, 1 on
failure.

Electron is not a dependency of the repository: run it with `npx` in a
temporary copy. The add-on is a Node-API module, so the library `cargo`
builds loads in Electron as it is (no rebuild against Electron's headers).

```sh
cd rs && cargo build --profile release-node --locked -p peng-node
rs=$PWD
tmp=$(mktemp -d) && cp -R peng-node/electron-smoke "$tmp/smoke" && mkdir "$tmp/db"
(cd "$tmp/smoke" &&
  PENG_NODE_PACKAGE="$rs/peng-node" \
  PENG_NODE_NATIVE="$rs/target/release-node/libpeng_node.dylib" \
  SMOKE_DB="$tmp/db/app.db" \
  npx --yes electron@latest .)
```

(Use `libpeng_node.so` on Linux and `peng_node.dll`
on Windows.)

Then check the database with the Go engine:

```sh
cd "$rs/.." && go build -tags=pengoracle -o "$tmp/pengoracle" ./internal/tools/pengoracle
cp -R rs/peng-node/electron-smoke/migrations "$tmp/mig"
"$tmp/pengoracle" status --dsn "$tmp/db/app.db" --dir "$tmp/mig"
"$tmp/pengoracle" drift  --dsn "$tmp/db/app.db" --dir "$tmp/mig"
sqlite3 "$tmp/db/app.db" 'PRAGMA integrity_check; PRAGMA foreign_key_check'   # prints ok
```

The `status` call runs `integrity_check(1)` and `quick_check(1)` as DSN
`_pragma` parameters, so a PRAGMA that fails fails the call, but the rows
they return are ignored (as the Go driver ignores them). The `sqlite3` step
is what checks the result is `ok`.

Environment: `PENG_NODE_PACKAGE` (the `rs/peng-node` directory, default
`..`), `PENG_NODE_NATIVE` (the native library `index.js` loads; default
search: `peng_node.node` next to `index.js`, then `rs/target/{debug,
release-node,release}`), `SMOKE_DB` (default: a new temp directory).
