//! `peng-migrate adopt` (contract 1 and 5.11): flags, exit statuses and
//! the JSON shape. Every run goes through `support::run_in`, which checks
//! the schema and that exit 2 goes with category `usage`.

mod support;

use std::path::Path;

use serde_json::json;
use support::{Output, assert_usage, run, run_in};

/// A case root with migrations `0001_a..0003_c` under `m/`.
fn fixture() -> tempfile::TempDir {
    let root = tempfile::tempdir().expect("temp dir");
    let m = root.path().join("m");
    std::fs::create_dir(&m).unwrap();
    for (v, n) in [("0001", "a"), ("0002", "b"), ("0003", "c")] {
        std::fs::write(
            m.join(format!("{v}_{n}.up.sql")),
            format!("CREATE TABLE {n} (x);\n"),
        )
        .unwrap();
        std::fs::write(
            m.join(format!("{v}_{n}.down.sql")),
            format!("DROP TABLE {n};\n"),
        )
        .unwrap();
    }
    root
}

fn adopt(root: &Path, extra: &[&str]) -> Output {
    let base = root.to_str().expect("UTF-8 temp path");
    let mut args = vec![
        "adopt",
        "--dsn",
        "sqlite:db/app.db",
        "--dir",
        "m",
        "--base-dir",
        base,
    ];
    args.extend_from_slice(extra);
    run_in(&args, root, &[])
}

/// A database another runner built: tables a and b, user_version 2.
fn built(root: &Path) {
    std::fs::create_dir_all(root.join("db")).unwrap();
    let c = rusqlite::Connection::open(root.join("db/app.db")).unwrap();
    c.execute_batch("CREATE TABLE a (x); CREATE TABLE b (x); PRAGMA user_version = 2;")
        .unwrap();
}

#[test]
fn adopt_flags_are_checked() {
    let root = fixture();
    for extra in [
        &[][..],
        &["--from-user-version", "--through", "1"],
        &["--from-user-version=1"],
        &["--from-user-version="],
        &["--from-user-version", "--from-user-version"],
        &["--through", "x"],
        &["--through", "-1"],
        &["--through", "+1"],
        &["--through", "1a"],
        &["--through", " 1"],
        &["--through", ""],
        &["--through"],
        &["--through", "1", "--through", "2"],
        &["--through", "1", "--lock-timeout-ms", "x"],
        &["--through", "1", "--out-of-order", "warn"],
    ] {
        let out = adopt(root.path(), extra);
        assert_usage(&out, "adopt");
    }
    // A switch belongs to adopt only.
    let base = root.path().to_str().unwrap();
    let out = run_in(
        &[
            "up",
            "--dsn",
            "sqlite:db/app.db",
            "--dir",
            "m",
            "--base-dir",
            base,
            "--from-user-version",
        ],
        root.path(),
        &[],
    );
    assert_usage(&out, "up");
    let out = run_in(&["adopt", "--through", "1", "--dir", "m"], root.path(), &[]);
    assert_usage(&out, "adopt");
    assert_usage(&run(&["adopt", "--dsn", "x.db"]), "adopt");
    // Nothing was created by any of them.
    assert!(!root.path().join("db").exists());
}

#[test]
fn adopt_then_up() {
    let root = fixture();
    let r = root.path();
    // A missing file: a no-op, and nothing is created.
    let out = adopt(r, &["--from-user-version"]);
    assert_eq!(out.exit, 0, "{}", out.stdout);
    assert_eq!(
        out.json,
        json!({"schema": 1, "command": "adopt", "ok": true, "adopted": []})
    );
    assert!(!r.join("db").exists());

    built(r);
    let out = adopt(r, &["--from-user-version", "--lock-timeout-ms", "5000"]);
    assert_eq!(out.exit, 0, "{}", out.stdout);
    assert_eq!(
        out.json["adopted"],
        json!([{"version": "0001", "name": "a"}, {"version": "0002", "name": "b"}])
    );
    let out = adopt(r, &["--through=0003"]);
    assert_eq!(out.json["adopted"], json!([]), "{}", out.stdout);
    let base = r.to_str().unwrap();
    let up = run_in(
        &[
            "up",
            "--dsn",
            "sqlite:db/app.db",
            "--dir",
            "m",
            "--base-dir",
            base,
        ],
        r,
        &[],
    );
    assert_eq!(
        up.json["applied"],
        json!([{"version": "0003", "name": "c"}]),
        "{}",
        up.stdout
    );
}

#[test]
fn adopt_refusals_are_usage_with_adopted_list() {
    let root = fixture();
    built(root.path());
    let c = rusqlite::Connection::open(root.path().join("db/app.db")).unwrap();
    c.execute_batch("PRAGMA user_version = 4").unwrap();
    for (extra, msg) in [
        (
            &["--from-user-version"][..],
            "peng/sqlite: adopt: version 4 is beyond the highest migration, 0003_c",
        ),
        (
            &["--through", "4"],
            "peng/sqlite: adopt: no migration has version 4",
        ),
        (
            &["--through", "2147483648"],
            "peng/sqlite: adopt: no migration has version 2147483648",
        ),
    ] {
        let out = adopt(root.path(), extra);
        assert_eq!(out.exit, 2, "{extra:?}: {}", out.stdout);
        assert_eq!(out.json["ok"], false);
        assert_eq!(out.json["adopted"], json!([]));
        assert_eq!(out.json["error"]["category"], "usage");
        assert_eq!(out.json["error"]["message"], msg, "{extra:?}");
    }
}

/// `--through` takes any version naming: timestamps adopt through the
/// middle one, and up applies the rest.
#[test]
fn adopt_through_timestamp_versions() {
    let root = tempfile::tempdir().expect("temp dir");
    let r = root.path();
    let m = r.join("m");
    std::fs::create_dir(&m).unwrap();
    for (v, n) in [
        ("20260101120000", "a"),
        ("20260102120000", "b"),
        ("20260103120000", "c"),
    ] {
        std::fs::write(
            m.join(format!("{v}_{n}.up.sql")),
            format!("CREATE TABLE {n} (x);\n"),
        )
        .unwrap();
        std::fs::write(m.join(format!("{v}_{n}.down.sql")), "SELECT 1;\n").unwrap();
    }
    built(r);
    let out = adopt(r, &["--through", "20260102120000"]);
    assert_eq!(out.exit, 0, "{}", out.stdout);
    assert_eq!(
        out.json["adopted"],
        json!([
            {"version": "20260101120000", "name": "a"},
            {"version": "20260102120000", "name": "b"}
        ])
    );
    let base = r.to_str().unwrap();
    let up = run_in(
        &[
            "up",
            "--dsn",
            "sqlite:db/app.db",
            "--dir",
            "m",
            "--base-dir",
            base,
        ],
        r,
        &[],
    );
    assert_eq!(
        up.json["applied"],
        json!([{"version": "20260103120000", "name": "c"}]),
        "{}",
        up.stdout
    );
}
