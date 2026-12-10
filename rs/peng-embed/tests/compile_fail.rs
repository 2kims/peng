//! A collection error, a missing directory or a bad argument is a compile
//! error (task R-e).
//!
//! No trybuild (no new dependencies): each test writes a tiny crate that
//! uses the macro and runs `cargo check` on it. The crates and their shared
//! target directory live under the workspace's `target/tmp`, so the
//! dependencies compile once and later runs are incremental. A separate
//! target directory is needed because the outer `cargo test` may hold the
//! lock on the workspace's own build directory; cargo's lock on the shared
//! one serializes the tests.

use std::path::{Path, PathBuf};
use std::process::Command;

const USAGE: &str = "error: embed_migrations! takes one string literal: the migrations \
                     directory, relative to CARGO_MANIFEST_DIR";

fn embed_dir() -> &'static Path {
    Path::new(env!("CARGO_MANIFEST_DIR"))
}

fn root() -> PathBuf {
    PathBuf::from(env!("CARGO_TARGET_TMPDIR")).join("peng-embed-compile-fail")
}

/// Writes `path` with `contents`, creating its parent directory.
fn write(path: &Path, contents: &str) {
    std::fs::create_dir_all(path.parent().unwrap()).unwrap();
    // Rewriting identical bytes would still bump the mtime and force a
    // rebuild; skip it.
    if std::fs::read(path).ok().as_deref() != Some(contents.as_bytes()) {
        std::fs::write(path, contents).unwrap();
    }
}

/// `p` as a Rust (and TOML) string literal.
fn lit(p: &Path) -> String {
    format!("{:?}", p.to_str().unwrap())
}

/// Writes crate `name` (under [`root`]) with `src/lib.rs` = `lib`, plus
/// `files` relative to its manifest, and `cargo check`s it. Returns the
/// crate directory and cargo's stderr; panics if the crate compiled.
fn check_fails(name: &str, lib: &str, files: &[(&str, &str)]) -> (PathBuf, String) {
    let workspace = embed_dir().parent().unwrap();
    let krate = root().join(name);
    write(
        &krate.join("Cargo.toml"),
        &format!(
            "[package]\n\
             name = \"peng-embed-{name}\"\n\
             version = \"0.0.0\"\n\
             edition = \"2024\"\n\
             publish = false\n\
             \n\
             [workspace]\n\
             \n\
             [dependencies]\n\
             peng-core = {{ path = {} }}\n\
             peng-embed = {{ path = {} }}\n",
            lit(&workspace.join("peng-core")),
            lit(embed_dir()),
        ),
    );
    // The workspace's lock file, so dependencies resolve offline to the
    // versions already built for it.
    write(
        &krate.join("Cargo.lock"),
        &std::fs::read_to_string(workspace.join("Cargo.lock")).unwrap(),
    );
    write(
        &krate.join("src/lib.rs"),
        &format!("use peng_core::StaticSource;\nuse peng_embed::embed_migrations;\n{lib}"),
    );
    for (path, contents) in files {
        write(&krate.join(path), contents);
    }

    let cargo = std::env::var_os("CARGO").unwrap_or_else(|| "cargo".into());
    let out = Command::new(cargo)
        .args(["check", "--offline", "--quiet", "--color", "never"])
        .current_dir(&krate)
        .env("CARGO_TARGET_DIR", root().join("target"))
        .output()
        .unwrap();
    let stderr = String::from_utf8_lossy(&out.stderr).into_owned();
    assert!(!out.status.success(), "{name} compiled:\n{stderr}");
    (krate, stderr)
}

fn assert_contains(stderr: &str, wants: &[String]) {
    for want in wants {
        assert!(
            stderr.contains(want.as_str()),
            "missing {want:?} in:\n{stderr}"
        );
    }
}

#[test]
fn collect_error_is_compile_error() {
    let dup_version = embed_dir().join("tests/fixtures/dup_version");
    let ordered = embed_dir().join("tests/fixtures/ordered");
    let (krate, stderr) = check_fails(
        "collect",
        &format!(
            "pub static MISSING_DOWN: StaticSource = embed_migrations!(\"migrations\");\n\
             pub static DUP_VERSION: StaticSource = embed_migrations!({dup});\n\
             pub static NOT_A_DIR: StaticSource = embed_migrations!(\"Cargo.toml\");\n\
             pub static BYTES: StaticSource = embed_migrations!(b\"migrations\");\n\
             pub static SUFFIXED: StaticSource = embed_migrations!(\"migrations\"x);\n\
             pub static TWO: StaticSource = embed_migrations!(\"a\", \"b\");\n\
             pub static NONE: StaticSource = embed_migrations!();\n\
             pub static IDENT: StaticSource = embed_migrations!(migrations);\n\
             pub const FINE: StaticSource = embed_migrations!({ordered});\n\
             const _: () = assert!(FINE.0.len() == 4);\n",
            dup = lit(&dup_version),
            ordered = lit(&ordered),
        ),
        // Relative to the generated crate's CARGO_MANIFEST_DIR.
        &[("migrations/1_a.up.sql", "SELECT 1;\n")],
    );

    assert_contains(
        &stderr,
        &[
            // peng_core::collect's messages, exactly.
            "error: migration 1_a is missing its .down.sql file (every migration must have both \
             files)\n"
                .to_owned(),
            "error: migrations 1_alpha and 1_beta share version 1 (every migration needs its own \
             version)\n"
                .to_owned(),
            format!(
                "error: read migrations dir {}: ",
                krate.join("Cargo.toml").display()
            ),
            format!(
                "{USAGE}: expected a string literal, found a byte string literal `b\"migrations\"`\n"
            ),
            format!("{USAGE}: string literal suffix `x` is not allowed here\n"),
        ],
    );
    // The bare usage error: TWO, NONE and IDENT; nothing else fails (FINE
    // compiles and holds the four migrations).
    assert_eq!(stderr.matches(&format!("{USAGE}\n")).count(), 3, "{stderr}");
    assert!(stderr.contains("due to 8 previous errors"), "{stderr}");
}

#[test]
fn missing_directory_is_compile_error() {
    // An existing, truly empty directory is an empty source.
    std::fs::create_dir_all(root().join("missing-dir/empty")).unwrap();
    let (krate, stderr) = check_fails(
        "missing-dir",
        "pub static MISSING: StaticSource = embed_migrations!(\"no_such_dir\");\n\
         pub static NESTED: StaticSource = embed_migrations!(\"no_such_dir/../also_missing\");\n\
         pub const EMPTY: StaticSource = embed_migrations!(\"empty\");\n\
         const _: () = assert!(EMPTY.0.is_empty());\n",
        &[],
    );
    assert_contains(
        &stderr,
        &[
            format!(
                "error: embed_migrations!: directory no_such_dir (resolved: {}) does not exist\n",
                krate.join("no_such_dir").display()
            ),
            format!(
                "error: embed_migrations!: directory no_such_dir/../also_missing (resolved: {}) \
                 does not exist\n",
                krate.join("no_such_dir/../also_missing").display()
            ),
        ],
    );
    assert!(stderr.contains("due to 2 previous errors"), "{stderr}");
}
