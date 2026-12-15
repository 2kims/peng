//! peng-lint's Postgres findings must be squawk's. For every fixture, and
//! with and without --assume-in-transaction, this runs the squawk CLI of
//! the pinned version and peng-lint, and compares rule, position, message
//! and help. squawk prints 0-based lines and columns; peng-lint 1-based.
//!
//! The squawk binary comes from $SQUAWK_BIN or PATH and must report the
//! version pinned in Cargo.toml. Without one (or with another version)
//! the test is skipped, unless PENG_LINT_REQUIRE_SQUAWK is set, as the
//! peng-lint workflow (.github/workflows/peng-lint.yml) does.

use std::path::{Path, PathBuf};
use std::process::{Command, Stdio};

use serde_json::Value;

const BIN: &str = env!("CARGO_BIN_EXE_peng-lint");

fn pinned_version() -> String {
    let manifest = include_str!("../Cargo.toml");
    let line = manifest
        .lines()
        .find(|l| l.starts_with("squawk-linter = \"="))
        .expect("squawk-linter pin in Cargo.toml");
    line.trim_start_matches("squawk-linter = \"=")
        .trim_end_matches('"')
        .to_owned()
}

fn squawk() -> Option<PathBuf> {
    let bin = std::env::var_os("SQUAWK_BIN").map_or_else(|| PathBuf::from("squawk"), PathBuf::from);
    let required = std::env::var_os("PENG_LINT_REQUIRE_SQUAWK").is_some();
    let want = pinned_version();
    match Command::new(&bin).arg("--version").output() {
        Ok(o) if o.status.success() => {
            let got = String::from_utf8_lossy(&o.stdout).trim().to_owned();
            if got.split_whitespace().any(|w| w == want) {
                Some(bin)
            } else if required {
                panic!("squawk at {} is {got:?}; the pin is {want}", bin.display());
            } else {
                // A squawk user's own install, of another version: not ours to judge.
                eprintln!(
                    "skipping: {} is {got:?}, not the pinned {want}",
                    bin.display()
                );
                None
            }
        }
        _ if required => panic!(
            "PENG_LINT_REQUIRE_SQUAWK is set but no squawk {want} at {}",
            bin.display()
        ),
        _ => {
            eprintln!("skipping: no squawk {want} (set SQUAWK_BIN or put it on PATH)");
            None
        }
    }
}

type Key = (String, u64, u64, u64, u64, String, Option<String>);

fn squawk_findings(bin: &Path, cwd: &Path, file: &Path, extra: &[&str]) -> Vec<Key> {
    let o = Command::new(bin)
        .current_dir(cwd)
        .env_remove("GITHUB_ACTIONS")
        .stdin(Stdio::null())
        .args(["--reporter", "json"])
        .args(extra)
        .arg(file)
        .output()
        .unwrap();
    let v: Value = serde_json::from_slice(&o.stdout).unwrap_or_else(|e| {
        panic!(
            "squawk {}: {e}: {}",
            file.display(),
            String::from_utf8_lossy(&o.stderr)
        )
    });
    let mut keys: Vec<Key> = v
        .as_array()
        .unwrap()
        .iter()
        .map(|f| {
            let n = |k: &str| f[k].as_u64().unwrap() + 1;
            (
                f["rule_name"].as_str().unwrap().to_owned(),
                n("line"),
                n("column"),
                n("line_end"),
                n("column_end"),
                f["message"].as_str().unwrap().to_owned(),
                f["help"].as_str().map(str::to_owned),
            )
        })
        .collect();
    keys.sort();
    keys
}

fn our_findings(cwd: &Path, file: &Path, extra: &[&str]) -> Vec<Key> {
    let o = Command::new(BIN)
        .current_dir(cwd)
        .env_remove("GITHUB_ACTIONS")
        .stdin(Stdio::null())
        .args(["--dialect", "postgres", "--reporter", "json"])
        .args(extra)
        .arg(file)
        .output()
        .unwrap();
    let v: Value = serde_json::from_slice(&o.stdout).unwrap_or_else(|e| {
        panic!(
            "peng-lint {}: {e}: {}",
            file.display(),
            String::from_utf8_lossy(&o.stderr)
        )
    });
    let mut keys: Vec<Key> = v["violations"]
        .as_array()
        .unwrap()
        .iter()
        .map(|f| {
            let n = |k: &str| f[k].as_u64().unwrap();
            (
                f["rule"].as_str().unwrap().to_owned(),
                n("line"),
                n("column"),
                n("line_end"),
                n("column_end"),
                f["message"].as_str().unwrap().to_owned(),
                f["help"].as_str().map(str::to_owned),
            )
        })
        .collect();
    keys.sort();
    keys
}

#[test]
fn postgres_findings_match_squawk() {
    let Some(bin) = squawk() else { return };
    // An empty directory, so neither tool finds a config file.
    let cwd = tempfile::tempdir().unwrap();
    let dir = Path::new(env!("CARGO_MANIFEST_DIR")).join("tests/fixtures/postgres");
    let mut fixtures: Vec<PathBuf> = std::fs::read_dir(&dir)
        .unwrap()
        .map(|e| e.unwrap().path())
        .filter(|p| p.extension().is_some_and(|e| e == "sql"))
        .collect();
    fixtures.sort();
    assert!(
        fixtures.len() >= 10,
        "fixtures missing in {}",
        dir.display()
    );

    let mut compared = 0;
    for file in &fixtures {
        for extra in [
            &[][..],
            &["--assume-in-transaction"][..],
            &["--pg-version", "10"][..],
        ] {
            let theirs = squawk_findings(&bin, cwd.path(), file, extra);
            let ours = our_findings(cwd.path(), file, extra);
            assert_eq!(ours, theirs, "{} {extra:?}", file.display());
            compared += theirs.len();
        }
    }
    assert!(
        compared > 50,
        "only {compared} findings compared; the fixtures are too clean"
    );
}
