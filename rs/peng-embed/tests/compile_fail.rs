//! A collection error, or a bad argument, is a compile error (task R-e).
//!
//! No trybuild (no new dependencies): the test writes a tiny crate that uses
//! the macro and runs `cargo check` on it. The crate and its target
//! directory live under the workspace's `target/tmp`, so the dependencies
//! compile once and later runs are incremental. A separate target
//! directory is needed because the outer `cargo test` may hold the lock on
//! the workspace's own build directory.

use std::path::{Path, PathBuf};
use std::process::Command;

/// Writes `path` with `contents`, creating its parent directory.
fn write(path: &Path, contents: &str) {
    std::fs::create_dir_all(path.parent().unwrap()).unwrap();
    // Rewriting identical bytes would still bump the mtime and force a
    // rebuild; skip it.
    if std::fs::read(path).ok().as_deref() != Some(contents.as_bytes()) {
        std::fs::write(path, contents).unwrap();
    }
}

/// `p` as a Rust string literal.
fn lit(p: &Path) -> String {
    format!("{:?}", p.to_str().unwrap())
}

#[test]
fn collect_error_is_compile_error() {
    let embed_dir = Path::new(env!("CARGO_MANIFEST_DIR"));
    let workspace = embed_dir.parent().unwrap();
    let root = PathBuf::from(env!("CARGO_TARGET_TMPDIR")).join("peng-embed-compile-fail");
    let krate = root.join("crate");
    let target = root.join("target");
    let dup_version = embed_dir.join("tests/fixtures/dup_version");
    let ordered = embed_dir.join("tests/fixtures/ordered");

    write(
        &krate.join("Cargo.toml"),
        &format!(
            "[package]\n\
             name = \"peng-embed-compile-fail\"\n\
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
            lit(embed_dir),
        ),
    );
    // The workspace's lock file, so dependencies resolve offline to the
    // versions already built for it.
    write(
        &krate.join("Cargo.lock"),
        &std::fs::read_to_string(workspace.join("Cargo.lock")).unwrap(),
    );
    // Relative to the generated crate's CARGO_MANIFEST_DIR.
    write(&krate.join("migrations/1_a.up.sql"), "SELECT 1;\n");
    write(
        &krate.join("src/lib.rs"),
        &format!(
            "use peng_core::StaticSource;\n\
             use peng_embed::embed_migrations;\n\
             pub static MISSING_DOWN: StaticSource = embed_migrations!(\"migrations\");\n\
             pub static DUP_VERSION: StaticSource = embed_migrations!({dup});\n\
             pub static NOT_A_DIR: StaticSource = embed_migrations!(\"Cargo.toml\");\n\
             pub static BYTES: StaticSource = embed_migrations!(b\"migrations\");\n\
             pub static SUFFIXED: StaticSource = embed_migrations!(\"migrations\"x);\n\
             pub static TWO: StaticSource = embed_migrations!(\"a\", \"b\");\n\
             pub static NONE: StaticSource = embed_migrations!();\n\
             pub static IDENT: StaticSource = embed_migrations!(migrations);\n\
             pub static FINE: StaticSource = embed_migrations!({ordered});\n",
            dup = lit(&dup_version),
            ordered = lit(&ordered),
        ),
    );

    let cargo = std::env::var_os("CARGO").unwrap_or_else(|| "cargo".into());
    let out = Command::new(cargo)
        .args(["check", "--offline", "--quiet", "--color", "never"])
        .current_dir(&krate)
        .env("CARGO_TARGET_DIR", &target)
        .output()
        .unwrap();
    let stderr = String::from_utf8_lossy(&out.stderr);
    assert!(!out.status.success(), "the bad crate compiled:\n{stderr}");

    let usage = "error: embed_migrations! takes one string literal: the migrations directory, \
                 relative to CARGO_MANIFEST_DIR";
    let expected = [
        // peng_core::collect's messages, exactly.
        "error: migration 1_a is missing its .down.sql file (every migration must have both files)\n"
            .to_owned(),
        "error: migrations 1_alpha and 1_beta share version 1 (every migration needs its own \
         version)\n"
            .to_owned(),
        format!(
            "error: read migrations dir {}: ",
            krate.join("Cargo.toml").display()
        ),
        format!("{usage}: expected a string literal, found a byte string literal `b\"migrations\"`\n"),
        format!("{usage}: string literal suffix `x` is not allowed here\n"),
        format!("{usage}\n"),
    ];
    for want in &expected {
        assert!(
            stderr.contains(want.as_str()),
            "missing {want:?} in:\n{stderr}"
        );
    }
    // The usage error alone: TWO, NONE and IDENT; nothing else fails (FINE
    // compiles).
    assert_eq!(stderr.matches(&format!("{usage}\n")).count(), 3, "{stderr}");
    assert!(stderr.contains("due to 8 previous errors"), "{stderr}");
}
