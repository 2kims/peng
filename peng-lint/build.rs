//! Refuses to build without the engine's SQLite compile options.
//!
//! Replay must accept and reject what peng accepts and rejects, so the bundled
//! SQLite is built with `LIBSQLITE3_FLAGS` from `.cargo/config.toml`. Cargo reads
//! that file only when it runs inside this directory: `cargo install --git`, or
//! `cargo build --manifest-path` from elsewhere, would build a stock SQLite (no
//! math functions, foreign keys on by default) and lint with it, silently.

use std::{env, fs, path::Path};

fn main() {
    let config = Path::new(&env::var("CARGO_MANIFEST_DIR").unwrap()).join(".cargo/config.toml");
    println!("cargo::rerun-if-changed={}", config.display());
    println!("cargo::rerun-if-env-changed=LIBSQLITE3_FLAGS");
    let text = fs::read_to_string(&config).expect("peng-lint/.cargo/config.toml");
    let want = text
        .lines()
        .find_map(|l| l.strip_prefix("LIBSQLITE3_FLAGS = \""))
        .and_then(|l| l.strip_suffix('"'))
        .expect("LIBSQLITE3_FLAGS in peng-lint/.cargo/config.toml");
    if env::var("LIBSQLITE3_FLAGS").as_deref() != Ok(want) {
        panic!(
            "peng-lint must be built from its own directory, so that cargo reads \
             peng-lint/.cargo/config.toml and builds SQLite with the engine's options: \
             `cd peng-lint && cargo build --release` (cargo install --git does not read it)."
        );
    }
}
