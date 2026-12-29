//! `peng-migrate adopt` (contract 1 and 5.11): flags, exit statuses and
//! the JSON shape. Every run goes through `support::run_in`, which checks
//! the schema and that exit 2 goes with category `usage`.

mod support;

use std::path::Path;

use serde_json::{Value, json};
use support::{Output, assert_usage, run, run_in, run_with_stdin};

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

/// Issue #26: `cmd --stdin` on the case's database.
fn piped(root: &Path, cmd: &str, extra: &[&str], input: &[u8]) -> Output {
    let base = root.to_str().expect("UTF-8 temp path");
    let mut args = vec![
        cmd,
        "--dsn",
        "sqlite:db/app.db",
        "--stdin",
        "--base-dir",
        base,
    ];
    args.extend_from_slice(extra);
    run_with_stdin(&args, root, &[], Some(input))
}

/// The migrations of `fixture` as `--stdin` takes them.
fn fixture_json() -> Vec<u8> {
    let list: Vec<_> = [("0001", "a"), ("0002", "b"), ("0003", "c")]
        .iter()
        .map(|(v, n)| {
            json!({
                "version": v,
                "name": n,
                "up": format!("CREATE TABLE {n} (x);\n"),
                "down": format!("DROP TABLE {n};\n"),
            })
        })
        .collect();
    serde_json::to_vec(&list).unwrap()
}

#[test]
fn adopt_from_stdin_then_up_matches_the_directory() {
    for how in [&["--from-user-version"][..], &["--through", "0002"]] {
        let root = fixture();
        let r = root.path();
        built(r);
        let out = piped(r, "adopt", how, &fixture_json());
        assert_eq!(out.exit, 0, "{}", out.stdout);
        assert_eq!(
            out.json["adopted"],
            json!([{"version": "0001", "name": "a"}, {"version": "0002", "name": "b"}])
        );
        let out = piped(r, "up", &[], &fixture_json());
        assert_eq!(out.exit, 0, "{}", out.stdout);
        assert_eq!(
            out.json["applied"],
            json!([{"version": "0003", "name": "c"}])
        );
        // The same files read with --dir show no drift.
        let base = r.to_str().unwrap();
        let args = [
            "drift",
            "--dsn",
            "sqlite:db/app.db",
            "--dir",
            "m",
            "--base-dir",
            base,
        ];
        let out = run_in(&args, r, &[]);
        assert_eq!(out.json["count"], json!(0), "{}", out.stdout);
    }
}

#[test]
fn adopt_from_stdin_on_a_missing_database_reads_everything_and_creates_nothing() {
    let root = tempfile::tempdir().unwrap();
    let base = root.path().to_str().unwrap();
    // Larger than any pipe buffer: a caller still writing must not see the
    // pipe close, so write_all is checked here (run_with_stdin ignores it).
    let big = format!("SELECT 1; -- {}\n", "x".repeat(4 << 20));
    let input = serde_json::to_vec(&json!([
        {"version": "0001", "name": "a", "up": big, "down": "SELECT 1;"}
    ]))
    .unwrap();
    let mut child = std::process::Command::new(env!("CARGO_BIN_EXE_peng-migrate"))
        .args(["adopt", "--dsn", "sqlite:db/app.db", "--stdin"])
        .args(["--from-user-version", "--base-dir", base])
        .stdin(std::process::Stdio::piped())
        .stdout(std::process::Stdio::piped())
        .spawn()
        .unwrap();
    let mut pipe = child.stdin.take().unwrap();
    std::io::Write::write_all(&mut pipe, &input).expect("adopt reads all of stdin");
    drop(pipe);
    let out = child.wait_with_output().unwrap();
    assert!(out.status.success());
    let json: serde_json::Value = serde_json::from_slice(&out.stdout).unwrap();
    assert_eq!(
        json,
        json!({"schema": 1, "command": "adopt", "ok": true, "adopted": []})
    );
    assert_eq!(std::fs::read_dir(root.path()).unwrap().count(), 0);
}

#[test]
fn adopt_with_bad_stdin_fails_and_leaves_the_database_alone() {
    let root = fixture();
    let r = root.path();
    let bad = |r: &Path| {
        let out = piped(r, "adopt", &["--from-user-version"], b"{");
        assert_eq!(out.exit, 1, "{}", out.stdout);
        assert_eq!(out.json["error"]["category"], "migrations_dir");
        assert_eq!(out.json["adopted"], json!([]), "{}", out.stdout);
    };
    // Bad input fails before adopt looks for the database.
    bad(r);
    assert!(!r.join("db").exists());
    built(r);
    let before = std::fs::read(r.join("db/app.db")).unwrap();
    bad(r);
    assert_eq!(std::fs::read(r.join("db/app.db")).unwrap(), before);
}

#[test]
fn adopt_from_stdin_refuses_an_order_as_it_does_an_order_file() {
    // Adopt does not support a migration order yet: an
    // order on stdin is refused as an order file in --dir is, never
    // dropped so that adopt goes by version order.
    let list: Value = serde_json::from_slice(&fixture_json()).unwrap();
    let line = format!("0001_a sha256:{}\n", "0".repeat(64));
    for order in ["", line.as_str()] {
        let input = serde_json::to_vec(&json!({"migrations": list, "order": order})).unwrap();
        for how in [&["--from-user-version"][..], &["--through", "0002"]] {
            let root = fixture();
            let r = root.path();
            built(r);
            let before = std::fs::read(r.join("db/app.db")).unwrap();
            let out = piped(r, "adopt", how, &input);
            assert_eq!(out.exit, 2, "{order:?} {how:?}: {}", out.stdout);
            assert_eq!(out.json["error"]["category"], "usage", "{}", out.stdout);
            let msg = out.json["error"]["message"].as_str().unwrap();
            assert!(
                msg.contains("a migration order file is not supported yet"),
                "{msg}"
            );
            assert_eq!(out.json["adopted"], json!([]), "{}", out.stdout);
            assert_eq!(std::fs::read(r.join("db/app.db")).unwrap(), before);
        }
    }
    // On a database with something to adopt, a malformed order fails as
    // the order, before the refusal.
    let root = fixture();
    let r = root.path();
    built(r);
    let input = serde_json::to_vec(&json!({"migrations": list, "order": "x\n"})).unwrap();
    let out = piped(r, "adopt", &["--through", "0002"], &input);
    assert_eq!(out.exit, 1, "{}", out.stdout);
    assert_eq!(
        out.json["error"]["category"], "migration_order",
        "{}",
        out.stdout
    );
    assert_eq!(out.json["adopted"], json!([]), "{}", out.stdout);
}

#[test]
fn adopt_from_stdin_ignores_an_order_when_there_is_nothing_to_adopt() {
    // The no-op steps come before the order is looked at, so even a
    // malformed order succeeds there: a missing or empty database, one
    // peng manages, and user_version 0 with --from-user-version.
    let list: Value = serde_json::from_slice(&fixture_json()).unwrap();
    let input = serde_json::to_vec(&json!({"migrations": list, "order": "x\n"})).unwrap();
    let noop = |r: &Path, how: &[&str]| {
        let out = piped(r, "adopt", how, &input);
        assert_eq!(out.exit, 0, "{how:?}: {}", out.stdout);
        assert_eq!(out.json["adopted"], json!([]), "{}", out.stdout);
    };
    for how in [&["--from-user-version"][..], &["--through", "0002"]] {
        let root = fixture();
        let r = root.path();
        noop(r, how);
        assert!(!r.join("db").exists());
        std::fs::create_dir(r.join("db")).unwrap();
        std::fs::write(r.join("db/app.db"), b"").unwrap();
        noop(r, how);
        let root = fixture();
        let r = root.path();
        assert_eq!(piped(r, "up", &[], &fixture_json()).exit, 0);
        noop(r, how);
    }
    let root = fixture();
    let r = root.path();
    std::fs::create_dir(r.join("db")).unwrap();
    let c = rusqlite::Connection::open(r.join("db/app.db")).unwrap();
    c.execute_batch("CREATE TABLE a (x);").unwrap();
    drop(c);
    noop(r, &["--from-user-version"]);
}
