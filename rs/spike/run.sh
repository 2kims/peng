#!/bin/sh
# R-S0 spike: reproduces the G0 table on this OS.
#   - SQLite version and compile options, Go (modernc) versus Rust (rusqlite
#     bundled, built with the flags in rs/.cargo/config.toml);
#   - stripped size of a minimal Rust SQLite binary with those flags;
#   - sidecar lock interop between Go (gofrs/flock) and Rust (std try_lock).
# Run from the repository root: sh rs/spike/run.sh
set -eu
root=$(pwd)
out=$(mktemp -d)
flags=$(sed -n 's/^LIBSQLITE3_FLAGS = "\(.*\)"$/\1/p' rs/.cargo/config.toml)

go run ./internal/tools/sqliteinfo > "$out/go.json"
(cd rs/spike/sqlite-info && LIBSQLITE3_FLAGS="$flags" cargo build --release -q)
(cd rs/spike/lock-probe && cargo build --release -q)
ext=""; case "$(uname -s)" in MINGW*|MSYS*|CYGWIN*) ext=".exe";; esac
info="rs/spike/sqlite-info/target/release/sqlite-info$ext"
probe="rs/spike/lock-probe/target/release/lock-probe$ext"
"$info" > "$out/rust.json"
go build -o "$out/lockprobe$ext" ./internal/tools/lockprobe

echo "== SQLite"
python3 - "$out/go.json" "$out/rust.json" rs/sqlite-options.allow <<'PY'
import json, sys
g = json.load(open(sys.argv[1])); r = json.load(open(sys.argv[2]))
ignore = set()
for line in open(sys.argv[3]):
    line = line.split("#")[0].strip()
    if line.startswith("ignore "):
        ignore.add(line.split()[1])
def strip(opts):
    return {o for o in opts if o.split("=")[0] not in ignore}
gs, rs = strip(g["compile_options"]), strip(r["compile_options"])
print("go   sqlite_version", g["sqlite_version"])
print("rust sqlite_version", r["sqlite_version"])
print("only go  :", sorted(gs - rs))
print("only rust:", sorted(rs - gs))
ok = g["sqlite_version"] == r["sqlite_version"] and gs == rs
print("parity   :", "OK" if ok else "DIFFERENT")
sys.exit(0 if ok else 1)
PY

echo "== Size (stripped, opt-level z, LTO)"
python3 -c "import os,sys; print(sys.argv[1], os.path.getsize(sys.argv[1]), 'bytes')" "$info"

echo "== Lock interop"
side="$out/db.peng-lock"
"$out/lockprobe$ext" "$side" hold-ms 1500 & sleep 0.5
r=$("$probe" "$side" try); wait
"$probe" "$side" hold-ms 1500 & sleep 0.5
g=$("$out/lockprobe$ext" "$side" try); wait
echo "go holds, rust tries : $r (want busy)"
echo "rust holds, go tries : $g (want busy)"
[ "$r" = busy ] && [ "$g" = busy ]
echo "spike: all checks passed"
