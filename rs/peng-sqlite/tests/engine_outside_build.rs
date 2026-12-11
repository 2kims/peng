//! A crate outside `rs/` that depends on peng-sqlite does not see
//! `rs/.cargo/config.toml`, so libsqlite3-sys is built with its default
//! flags unless the crate sets `LIBSQLITE3_FLAGS` itself (review B1). The
//! engine then refuses to run (category `bookkeeping`, a message naming
//! the differences) instead of failing on SQL the Go engine accepts.
//!
//! The test builds such a crate in a temporary directory twice, without
//! and with the flags, each with its own target directory under
//! `CARGO_TARGET_TMPDIR` so later runs reuse the builds.

use std::path::{Path, PathBuf};
use std::process::Command;

const MAIN_RS: &str = r#"use peng_sqlite::{DirSource, Migrator, Options};

fn main() {
    let d = std::path::PathBuf::from(std::env::args().nth(1).expect("dir"));
    let dsn = format!("sqlite:{}", d.join("app.db").display());
    let m = match Migrator::new(&dsn, DirSource(d.join("m")), Options::default()) {
        Ok(m) => m,
        Err(e) => {
            println!("error {:?} {}", e.category, e.message);
            return;
        }
    };
    let out = m.up();
    match out.error {
        None => println!("ok {}", out.applied.len()),
        Some(e) => println!("error {:?} {}", e.category, e.message),
    }
}
"#;

fn rs_dir() -> PathBuf {
    Path::new(env!("CARGO_MANIFEST_DIR")).join("..")
}

/// `LIBSQLITE3_FLAGS` as `rs/.cargo/config.toml` sets it.
fn workspace_flags() -> String {
    let config = std::fs::read_to_string(rs_dir().join(".cargo").join("config.toml")).unwrap();
    let line = config
        .lines()
        .find_map(|l| l.trim().strip_prefix("LIBSQLITE3_FLAGS"))
        .expect("LIBSQLITE3_FLAGS in rs/.cargo/config.toml");
    let value = line.trim().strip_prefix('=').unwrap().trim();
    value
        .strip_prefix('"')
        .and_then(|v| v.strip_suffix('"'))
        .expect("a basic string without escapes")
        .to_owned()
}

/// Writes the crate (path dependency on this peng-sqlite, the workspace's
/// lock file and toolchain) and builds and runs it on `dir` with `flags`
/// as `LIBSQLITE3_FLAGS` (`None`: unset). Returns its one output line.
fn run_outside(name: &str, flags: Option<&str>, dir: &Path) -> String {
    let krate = tempfile::tempdir().unwrap();
    let k = krate.path();
    std::fs::create_dir(k.join("src")).unwrap();
    std::fs::write(k.join("src").join("main.rs"), MAIN_RS).unwrap();
    let peng_sqlite = Path::new(env!("CARGO_MANIFEST_DIR"));
    std::fs::write(
        k.join("Cargo.toml"),
        format!(
            "[package]\nname = \"outside\"\nversion = \"0.0.0\"\nedition = \"2024\"\npublish = false\n\n[dependencies]\npeng-sqlite = {{ path = '{}' }}\n\n[workspace]\n",
            peng_sqlite.display()
        ),
    )
    .unwrap();
    std::fs::copy(rs_dir().join("Cargo.lock"), k.join("Cargo.lock")).unwrap();
    std::fs::copy(
        rs_dir().join("rust-toolchain.toml"),
        k.join("rust-toolchain.toml"),
    )
    .unwrap();

    let cargo = std::env::var_os("CARGO").unwrap_or_else(|| "cargo".into());
    let mut cmd = Command::new(cargo);
    cmd.args(["run", "--offline", "--quiet", "--"])
        .arg(dir)
        .current_dir(k)
        // A fresh target directory per run: a cached one (CI restores
        // target/) can hold artifacts another rustc built.
        .env(
            "CARGO_TARGET_DIR",
            Path::new(env!("CARGO_TARGET_TMPDIR")).join(format!(
                "{name}-{}-{}",
                std::process::id(),
                std::time::SystemTime::now()
                    .duration_since(std::time::UNIX_EPOCH)
                    .map_or(0, |d| d.as_nanos())
            )),
        )
        .env_remove("LIBSQLITE3_FLAGS")
        // Pin the workspace toolchain for every rustc cargo starts: cargo
        // runs rustc for registry crates inside the registry, where no
        // rust-toolchain.toml applies, so rustup would pick its default
        // toolchain for those (another rustc on CI runners) and
        // rust-toolchain.toml only for the path crates.
        .env("RUSTUP_TOOLCHAIN", toolchain_channel());
    // Nothing of the outer build may leak into the outside crate's.
    for (k, _) in std::env::vars_os() {
        let k = k.to_string_lossy();
        if k.starts_with("CARGO_") && k != "CARGO_HOME" && k != "CARGO_TARGET_DIR"
            || k.starts_with("RUSTC")
            || k.starts_with("RUSTFLAGS")
            || k == "RUSTDOCFLAGS"
        {
            cmd.env_remove(&*k);
        }
    }
    if let Some(f) = flags {
        cmd.env("LIBSQLITE3_FLAGS", f);
    }
    let out = cmd.output().expect("run cargo");
    assert!(
        out.status.success(),
        "{name}: cargo run failed: {}",
        String::from_utf8_lossy(&out.stderr)
    );
    String::from_utf8(out.stdout).unwrap().trim_end().to_owned()
}

/// A migrations directory whose one migration needs a math function
/// (`SQLITE_ENABLE_MATH_FUNCTIONS`, on in the Go engine).
fn sqrt_project() -> tempfile::TempDir {
    let d = tempfile::tempdir().unwrap();
    let m = d.path().join("m");
    std::fs::create_dir(&m).unwrap();
    std::fs::write(
        m.join("1_a.up.sql"),
        "CREATE TABLE t AS SELECT sqrt(16) AS x;\n",
    )
    .unwrap();
    std::fs::write(m.join("1_a.down.sql"), "DROP TABLE t;\n").unwrap();
    d
}

#[test]
fn engine_outside_build_checks_compile_options() {
    let flags = workspace_flags();
    let (plain, with_flags) = (sqrt_project(), sqrt_project());
    let (p, w) = (plain.path().to_path_buf(), with_flags.path().to_path_buf());
    let default_build = std::thread::spawn(move || run_outside("outside-default", None, &p));
    let flags_build = std::thread::spawn(move || run_outside("outside-flags", Some(&flags), &w));
    let default_out = default_build.join().unwrap();
    let flags_out = flags_build.join().unwrap();

    // Default libsqlite3-sys flags: refused before the database is opened.
    let prefix = "error Bookkeeping peng/sqlite: SQLite was built with different compile options than peng requires (missing ";
    assert!(default_out.starts_with(prefix), "{default_out}");
    assert!(
        default_out.ends_with("); set LIBSQLITE3_FLAGS as described in docs/rust-engine.md"),
        "{default_out}"
    );
    let (missing, unexpected) = default_out[prefix.len()..]
        .split_once(", unexpected ")
        .expect("missing and unexpected options");
    for want in [
        "ENABLE_MATH_FUNCTIONS",
        "ENABLE_GEOPOLY",
        "LIKE_DOESNT_MATCH_BLOBS",
    ] {
        assert!(missing.split(' ').any(|o| o == want), "{default_out}");
    }
    for want in ["DEFAULT_FOREIGN_KEYS", "ENABLE_LOAD_EXTENSION", "USE_URI"] {
        assert!(
            unexpected.split([' ', ')']).any(|o| o == want),
            "{default_out}"
        );
    }
    assert!(!plain.path().join("app.db").exists());

    // The workspace's flags: the migration applies, sqrt included.
    assert_eq!(flags_out, "ok 1");
    let db = rusqlite::Connection::open(with_flags.path().join("app.db")).unwrap();
    let x: f64 = db.query_row("SELECT x FROM t", [], |r| r.get(0)).unwrap();
    assert!((x - 4.0).abs() < f64::EPSILON, "{x}");
}

/// The channel rs/rust-toolchain.toml pins.
fn toolchain_channel() -> String {
    let t = std::fs::read_to_string(rs_dir().join("rust-toolchain.toml")).unwrap();
    t.lines()
        .find_map(|l| {
            let v = l.trim().strip_prefix("channel")?.trim().strip_prefix('=')?;
            Some(v.trim().trim_matches('"').to_owned())
        })
        .expect("channel in rust-toolchain.toml")
}
