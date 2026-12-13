//! The `peng-migrate` command line (contract sections 1 and 2), driven
//! through the built binary. Every invocation goes through
//! `support::run_in`, which checks the output against the JSON Schema.
//!
//! The engine and the pure functions may still be stubs on this branch, so
//! engine results are checked for shape and exit status, not content.

mod support;

use std::path::Path;

use serde_json::{Value, json};
use support::schema::{self, Regex};
use support::{
    Output, assert_exit_matches_ok, assert_schema_valid, assert_usage, run, run_in, run_with_stdin,
};

/// A case root with one migration pair under `m/`.
fn fixture() -> tempfile::TempDir {
    let root = tempfile::tempdir().expect("temp dir");
    let m = root.path().join("m");
    std::fs::create_dir(&m).unwrap();
    std::fs::write(m.join("1_a.up.sql"), "CREATE TABLE t(x);\n").unwrap();
    std::fs::write(m.join("1_a.down.sql"), "DROP TABLE t;\n").unwrap();
    std::fs::write(root.path().join("ok.sql"), "SELECT 1;\n").unwrap();
    std::fs::write(root.path().join("txn.sql"), "BEGIN;\nSELECT 1;\n").unwrap();
    root
}

fn path_str(p: &Path) -> &str {
    p.to_str().expect("UTF-8 temp path")
}

/// Runs one engine command against the fixture with the corpus's flags.
fn engine_cmd(root: &Path, cmd: &str, extra: &[&str]) -> Output {
    let mut args = vec![
        cmd,
        "--dsn",
        "sqlite:db/app.db",
        "--dir",
        "m",
        "--base-dir",
        path_str(root),
    ];
    args.extend_from_slice(extra);
    run_in(&args, root, &[])
}

#[test]
fn every_output_matches_schema() {
    // Real outputs of every command (run_in validates each one).
    let root = fixture();
    let r = root.path();
    let mut outputs = vec![
        engine_cmd(r, "status", &[]),
        engine_cmd(r, "drift", &[]),
        engine_cmd(
            r,
            "up",
            &["--out-of-order", "warn", "--lock-timeout-ms", "5000"],
        ),
        engine_cmd(r, "status", &[]),
        engine_cmd(r, "drift", &[]),
        engine_cmd(r, "up", &[]),
        engine_cmd(r, "down", &["--lock-timeout-ms=5000"]),
        engine_cmd(r, "down", &[]),
        run_in(
            &["validate", "--label", "ok.sql", "--file", "ok.sql"],
            r,
            &[],
        ),
        run_in(
            &["validate", "--label", "txn.sql", "--file", "txn.sql"],
            r,
            &[],
        ),
        run_in(&["normalize-dsn", "--dsn", "sqlite:db/app.db"], r, &[]),
        run_in(
            &["normalize-dsn", "--dsn", "", "--base-dir", path_str(r)],
            r,
            &[],
        ),
        run(&["version"]),
        run(&["up", "--dsn", "", "--dir", "m"]),
        run(&["down", "--dsn", "", "--dir", "m"]),
        run(&["status", "--dsn", "", "--dir", "m"]),
        run(&["drift", "--dsn", "", "--dir", "m"]),
        // A failed operation: the file cannot be read.
        run(&["validate", "--label", "x", "--file", "does-not-exist.sql"]),
        // Usage errors.
        run(&[]),
        run(&["bogus"]),
        run(&["up"]),
        run(&["vectors"]),
        // --stdin (issue #17): a source, bad JSON, and both sources.
        run_with_stdin(
            &[
                "status",
                "--dsn",
                "sqlite:db/app.db",
                "--stdin",
                "--base-dir",
                path_str(r),
            ],
            r,
            &[],
            Some(br#"[{"version":"1","name":"a","up":"SELECT 1;","down_b64":"U0VMRUNUIDE7"}]"#),
        ),
        run_with_stdin(&["up", "--dsn", "d", "--stdin"], r, &[], Some(b"{")),
        run_with_stdin(
            &["up", "--dsn", "d", "--stdin", "--dir", "m"],
            r,
            &[],
            Some(b"[]"),
        ),
    ];
    // Each envelope names its command.
    for o in &outputs {
        assert!(o.json["command"].is_string(), "{}", o.stdout);
    }
    for (o, cmd) in outputs.drain(..8).zip([
        "status", "drift", "up", "status", "drift", "up", "down", "down",
    ]) {
        assert_eq!(o.json["command"], cmd, "{}", o.stdout);
    }

    // Hand-written documents for every shape the schema allows.
    let hex = "0123456789abcdef".repeat(4);
    for doc in valid_documents(&hex) {
        assert_schema_valid(&doc);
    }
}

fn valid_documents(hex: &str) -> Vec<Value> {
    vec![
        json!({"schema": 1, "command": "up", "ok": true, "applied": []}),
        json!({"schema": 1, "command": "up", "ok": true, "applied": [{"version": "1", "name": "a"}]}),
        json!({"schema": 1, "command": "up", "ok": false, "applied": [{"version": "1", "name": "a"}],
            "error": {"category": "out_of_order", "message": "m", "head": "5", "migrations": ["3_c", "4_d"]}}),
        json!({"schema": 1, "command": "up", "ok": false, "applied": [],
            "error": {"category": "fk_violation", "message": "m", "file": "m/2_b.up.sql", "more": 0,
                "violations": [{"table": "c", "columns": "p_id", "values": "(7)", "parent": "p", "new_rows": 1}]}}),
        json!({"schema": 1, "command": "up", "ok": false, "applied": [],
            "error": {"category": "sql", "message": "m", "version": "2", "name": "b", "direction": "up",
                "sqlite_code": "SQLITE_CONSTRAINT_UNIQUE", "sqlite_message": "UNIQUE constraint failed: t.x"}}),
        json!({"schema": 1, "command": "up", "ok": false, "applied": [],
            "error": {"category": "lock", "message": "m", "path": "/db.peng-lock", "cancelled": false}}),
        json!({"schema": 1, "command": "down", "ok": true, "reverted": null}),
        json!({"schema": 1, "command": "down", "ok": true, "reverted": {"version": "1", "name": "a"}}),
        json!({"schema": 1, "command": "down", "ok": false, "reverted": null,
            "error": {"category": "missing_files", "message": "m", "version": "1", "name": "a"}}),
        json!({"schema": 1, "command": "status", "ok": true, "migrations": [
            {"version": "1", "name": "a", "applied": true, "applied_at": "2024-01-02T03:04:05.5Z",
             "duration_ms": 3, "checksum_changed": true, "applied_checksum": "x", "current_checksum": hex},
            {"version": "2", "name": "b", "applied": true, "applied_at": "2024-01-02T03:04:05Z",
             "applied_checksum": "", "current_checksum": hex},
            {"version": "3", "name": "c", "applied": false, "out_of_order": true,
             "applied_checksum": "", "current_checksum": ""}]}),
        json!({"schema": 1, "command": "status", "ok": false,
            "error": {"category": "migration_pair", "message": "m", "version": "1", "name": "a", "missing": "down"}}),
        json!({"schema": 1, "command": "drift", "ok": true, "count": 0, "issues": []}),
        json!({"schema": 1, "command": "drift", "ok": true, "count": 1, "issues": [
            {"kind": "orphaned", "version": "1", "name": "a", "detail": "d"}]}),
        json!({"schema": 1, "command": "validate", "ok": true}),
        json!({"schema": 1, "command": "validate", "ok": false,
            "error": {"category": "validation", "message": "m", "file": "f", "line": 3, "what": "COMMIT"}}),
        json!({"schema": 1, "command": "normalize-dsn", "ok": true, "dsn": "file:/x.db?_txlock=immediate"}),
        json!({"schema": 1, "command": "normalize-dsn", "ok": false,
            "error": {"category": "dsn_invalid", "message": "peng/sqlite: empty DSN"}}),
        json!({"schema": 1, "command": "version", "ok": true, "engine": "rust", "engine_version": "0.1.0",
            "sqlite_version": "3.54.1", "compile_options": ["THREADSAFE=1"]}),
        json!({"schema": 1, "command": "", "ok": false, "error": {"category": "usage", "message": "m"}}),
        json!({"schema": 1, "command": "bogus", "ok": false, "error": {"category": "usage", "message": "m"}}),
    ]
}

/// Applies `edit` to a copy of `doc`.
fn mutate(doc: &Value, edit: impl FnOnce(&mut Value)) -> Value {
    let mut d = doc.clone();
    edit(&mut d);
    d
}

#[test]
fn schema_validator_rejects_wrong_documents() {
    let hex = "0123456789abcdef".repeat(4);
    let docs = valid_documents(&hex);
    let (up_ok, up_fk, up_sql, status, drift, validate, dsn, version, usage) = (
        &docs[1], &docs[3], &docs[4], &docs[9], &docs[12], &docs[14], &docs[15], &docs[17],
        &docs[19],
    );
    let entry = |i: usize, k: &str, v: Value| mutate(status, |d| d["migrations"][i][k] = v);
    let wrong = vec![
        ("schema 2", mutate(up_ok, |d| d["schema"] = json!(2))),
        (
            "up without applied",
            mutate(up_ok, |d| {
                d.as_object_mut().unwrap().remove("applied");
            }),
        ),
        (
            "ok with an error",
            mutate(up_ok, |d| {
                d["error"] = json!({"category": "sql", "message": "m"});
            }),
        ),
        (
            "failure without an error",
            json!({"schema": 1, "command": "status", "ok": false}),
        ),
        (
            "unknown envelope key",
            mutate(up_ok, |d| d["extra"] = json!(1)),
        ),
        (
            "applied entry with a third key",
            mutate(up_ok, |d| d["applied"][0]["at"] = json!("x")),
        ),
        (
            "unknown category",
            mutate(up_sql, |d| d["error"]["category"] = json!("nope")),
        ),
        (
            "unknown error key",
            mutate(up_sql, |d| d["error"]["hint"] = json!("x")),
        ),
        (
            "lower-case sqlite_code",
            mutate(up_sql, |d| {
                d["error"]["sqlite_code"] = json!("sqlite_error")
            }),
        ),
        (
            "bad direction",
            mutate(up_sql, |d| d["error"]["direction"] = json!("sideways")),
        ),
        (
            "line 0",
            mutate(validate, |d| d["error"]["line"] = json!(0)),
        ),
        (
            "line as string",
            mutate(validate, |d| d["error"]["line"] = json!("3")),
        ),
        (
            "six violations",
            mutate(up_fk, |d| {
                let v = d["error"]["violations"][0].clone();
                d["error"]["violations"] =
                    json!([v.clone(), v.clone(), v.clone(), v.clone(), v.clone(), v]);
            }),
        ),
        (
            "new_rows 0",
            mutate(up_fk, |d| {
                d["error"]["violations"][0]["new_rows"] = json!(0)
            }),
        ),
        (
            "violation without parent",
            mutate(up_fk, |d| {
                d["error"]["violations"][0]
                    .as_object_mut()
                    .unwrap()
                    .remove("parent");
            }),
        ),
        (
            "negative more",
            mutate(up_fk, |d| d["error"]["more"] = json!(-1)),
        ),
        (
            "applied_at with trailing zeros",
            entry(0, "applied_at", json!("2024-01-02T03:04:05.500Z")),
        ),
        (
            "applied_at with a zero fraction",
            entry(0, "applied_at", json!("2024-01-02T03:04:05.0Z")),
        ),
        (
            "applied_at with an offset",
            entry(0, "applied_at", json!("2024-01-02T03:04:05+00:00")),
        ),
        (
            "applied_at with a space",
            entry(0, "applied_at", json!("2024-01-02 03:04:05Z")),
        ),
        (
            "fractional duration_ms",
            entry(0, "duration_ms", json!(1.5)),
        ),
        (
            "checksum_changed false",
            entry(0, "checksum_changed", json!(false)),
        ),
        ("out_of_order false", entry(2, "out_of_order", json!(false))),
        (
            "upper-case checksum",
            entry(0, "current_checksum", json!(hex.to_uppercase())),
        ),
        ("short checksum", entry(0, "current_checksum", json!("abc"))),
        (
            "entry without applied",
            mutate(status, |d| {
                d["migrations"][0]
                    .as_object_mut()
                    .unwrap()
                    .remove("applied");
            }),
        ),
        (
            "unknown drift kind",
            mutate(drift, |d| d["issues"][0]["kind"] = json!("bogus")),
        ),
        ("negative count", mutate(drift, |d| d["count"] = json!(-1))),
        (
            "dsn without file:",
            mutate(dsn, |d| d["dsn"] = json!("sqlite:x.db")),
        ),
        (
            "unknown engine",
            mutate(version, |d| d["engine"] = json!("python")),
        ),
        (
            "compile option not a string",
            mutate(version, |d| d["compile_options"] = json!([1])),
        ),
        (
            "unknown command, not usage",
            mutate(usage, |d| d["error"]["category"] = json!("sql")),
        ),
        (
            "usage error with ok true",
            mutate(usage, |d| d["ok"] = json!(true)),
        ),
        (
            "command not a string",
            mutate(usage, |d| d["command"] = json!(null)),
        ),
        (
            "down reverted with a third key",
            mutate(&docs[7], |d| d["reverted"]["x"] = json!(1)),
        ),
        (
            "down reverted a string",
            mutate(&docs[7], |d| d["reverted"] = json!("1_a")),
        ),
        ("array", json!([])),
        ("string", json!("ok")),
    ];
    for (why, doc) in wrong {
        let errs = schema::validate(support::output_schema(), &doc).expect("supported schema");
        assert!(!errs.is_empty(), "accepted a wrong document ({why}): {doc}");
    }
}

#[test]
fn schema_validator_refuses_unknown_keywords() {
    for s in [
        json!({"propertyNames": {"pattern": "^a"}}),
        json!({"type": "object", "minProperties": 1}),
        json!({"then": {"required": ["a"]}}),
        json!({"$ref": "#/$defs/missing"}),
        json!({"$ref": "other.json#/x"}),
        json!({"type": "decimal"}),
        json!({"pattern": "a|b"}),
        json!(1),
    ] {
        assert!(schema::validate(&s, &json!({"a": "b"})).is_err(), "{s}");
    }
    assert_eq!(schema::validate(&json!(true), &json!(1)), Ok(vec![]));
    assert_eq!(schema::validate(&json!(false), &json!(1)).unwrap().len(), 1);
    // The real schema only uses supported keywords.
    assert_eq!(
        schema::validate(support::output_schema(), &json!({})).map(|e| e.is_empty()),
        Ok(false)
    );
}

#[test]
fn schema_patterns_match_like_ecmascript() {
    let ts = Regex::parse(r"^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d*[1-9])?Z$").unwrap();
    for s in [
        "2024-01-02T03:04:05Z",
        "2024-01-02T03:04:05.5Z",
        "2024-01-02T03:04:05.05Z",
        "2024-01-02T03:04:05.123456789Z",
    ] {
        assert!(ts.is_match(s), "{s}");
    }
    for s in [
        "2024-01-02T03:04:05.Z",
        "2024-01-02T03:04:05.50Z",
        "2024-01-02T03:04:05Zx",
        "x2024-01-02T03:04:05Z",
        "24-01-02T03:04:05Z",
        "",
    ] {
        assert!(!ts.is_match(s), "{s}");
    }
    let sum = Regex::parse("^([0-9a-f]{64})?$").unwrap();
    assert!(sum.is_match(""));
    assert!(sum.is_match(&"a".repeat(64)));
    assert!(!sum.is_match(&"a".repeat(63)));
    assert!(!sum.is_match(&"a".repeat(65)));
    let code = Regex::parse("^SQLITE_[A-Z_]+$").unwrap();
    assert!(code.is_match("SQLITE_BUSY"));
    assert!(!code.is_match("SQLITE_"));
    assert!(!code.is_match("SQLITE_busy"));
    let file = Regex::parse("^file:").unwrap();
    assert!(file.is_match("file:/x?a=b"));
    assert!(!file.is_match("xfile:"));
    let bare = Regex::parse(r"b+\$").unwrap();
    assert!(bare.is_match("abb$c"));
    assert!(!bare.is_match("ab"));
    for p in [
        r"\w", "[^a]", "(?:a)", "a*?", ".", "(a", "a)", "[a", "a{2,1}", r"\x",
    ] {
        assert!(Regex::parse(p).is_err(), "{p}");
    }
}

#[test]
fn exit_codes() {
    // Success: 0.
    let v = run(&["version"]);
    assert_eq!((v.exit, &v.json["ok"]), (0, &json!(true)), "{}", v.stdout);

    // Failed operations: 1, with the command's own envelope. An empty DSN
    // fails whatever the state of the DSN normalizer.
    for cmd in ["up", "down", "status", "drift"] {
        let o = run(&[cmd, "--dsn", "", "--dir", "m"]);
        assert_eq!(o.exit, 1, "{}", o.stdout);
        assert_eq!(o.json["command"], cmd);
        assert_eq!(o.json["ok"], false);
        assert!(o.json["error"]["category"].is_string());
    }
    let up = run(&["up", "--dsn", "  ", "--dir", "m"]);
    assert_eq!(up.json["applied"], json!([]), "{}", up.stdout);
    let n = run(&["normalize-dsn", "--dsn", ""]);
    assert_eq!(
        (n.exit, &n.json["command"]),
        (1, &json!("normalize-dsn")),
        "{}",
        n.stdout
    );
    assert!(n.json.get("dsn").is_none());

    let root = fixture();
    let r = root.path();
    let t = run_in(
        &["validate", "--label", "txn.sql", "--file", "txn.sql"],
        r,
        &[],
    );
    assert_eq!(t.exit, 1, "{}", t.stdout);
    assert_eq!(t.json["command"], "validate");
    // An unreadable file fails the operation as in Go's oracle
    // (`migrations_dir`, `path`, exit 1); it is not a usage error.
    let missing = run_in(
        &["validate", "--label", "x", "--file", "does-not-exist.sql"],
        r,
        &[],
    );
    assert_eq!(missing.exit, 1, "{}", missing.stdout);
    assert_eq!(missing.json["error"]["category"], "migrations_dir");
    assert_eq!(missing.json["error"]["path"], "does-not-exist.sql");

    // Whatever the engine returns, the exit status agrees with `ok`.
    for o in [
        engine_cmd(r, "status", &[]),
        engine_cmd(r, "up", &[]),
        engine_cmd(r, "drift", &[]),
        engine_cmd(r, "down", &[]),
        run_in(
            &["validate", "--label", "ok.sql", "--file", "ok.sql"],
            r,
            &[],
        ),
        run_in(
            &[
                "normalize-dsn",
                "--dsn",
                "sqlite:x.db",
                "--base-dir",
                path_str(r),
            ],
            r,
            &[],
        ),
    ] {
        assert_exit_matches_ok(&o);
    }
}

#[test]
fn planted_fault_changes_only_failure_exit() {
    let dir = tempfile::tempdir().unwrap();
    let env = [("PENG_FAULT", "cli_exit_zero_on_failure")];
    let failed = run_in(&["up", "--dsn", "", "--dir", "m"], dir.path(), &env);
    assert_eq!(failed.json["ok"], false);
    // 0 in a `faults` build (graded by the canary), 1 otherwise.
    assert!(matches!(failed.exit, 0 | 1), "{}", failed.stdout);
    // Usage errors still exit 2 with the fault planted.
    assert_usage(&run_in(&["up"], dir.path(), &env), "up");
}

#[test]
fn usage_errors_exit_2() {
    let ok = ["--dsn", "d", "--dir", "m"];
    let with = |cmd: &'static str, extra: &[&'static str]| {
        let mut a = vec![cmd];
        a.extend_from_slice(&ok);
        a.extend_from_slice(extra);
        a
    };
    let cases: Vec<(Vec<&str>, &str)> = vec![
        (vec![], ""),
        (vec!["bogus"], "bogus"),
        (vec!["UP", "--dsn", "d", "--dir", "m"], "UP"),
        (vec!["--dsn", "d"], "--dsn"),
        (vec!["up"], "up"),
        (vec!["up", "--dsn", "d"], "up"),
        (vec!["up", "--dir", "m"], "up"),
        (vec!["up", "--dsn", "d", "--dir"], "up"),
        (with("up", &["--bogus", "1"]), "up"),
        (with("up", &["--bogus=1"]), "up"),
        (with("up", &["--dsn", "e"]), "up"),
        (with("up", &["--dsn=e"]), "up"),
        (with("up", &["--out-of-order", "maybe"]), "up"),
        (with("up", &["--out-of-order", "WARN"]), "up"),
        (with("up", &["--out-of-order="]), "up"),
        (with("up", &["--lock-timeout-ms", "soon"]), "up"),
        (with("up", &["--lock-timeout-ms", "-1"]), "up"),
        (with("up", &["--lock-timeout-ms", "+5"]), "up"),
        (with("up", &["--lock-timeout-ms", "1.5"]), "up"),
        (with("up", &["--lock-timeout-ms="]), "up"),
        (
            with("up", &["--lock-timeout-ms", "1", "--lock-timeout-ms", "1"]),
            "up",
        ),
        (with("up", &["extra"]), "up"),
        (with("up", &["-d"]), "up"),
        (with("up", &["--"]), "up"),
        (with("down", &["--out-of-order", "warn"]), "down"),
        (with("status", &["--lock-timeout-ms", "5"]), "status"),
        (with("drift", &["--out-of-order", "error"]), "drift"),
        (with("status", &["--label", "x"]), "status"),
        (vec!["down", "--dir", "m"], "down"),
        (vec!["status", "--dsn", "d"], "status"),
        (vec!["drift"], "drift"),
        (vec!["validate", "--label", "l"], "validate"),
        (vec!["validate", "--file", "f"], "validate"),
        (
            vec!["validate", "--label", "l", "--file", "f", "--dsn", "d"],
            "validate",
        ),
        (vec!["normalize-dsn"], "normalize-dsn"),
        (vec!["normalize-dsn", "--base-dir", "/"], "normalize-dsn"),
        (
            vec!["normalize-dsn", "--dsn", "d", "--dir", "m"],
            "normalize-dsn",
        ),
        (vec!["version", "--dsn", "d"], "version"),
        (vec!["version", "extra"], "version"),
        (vec!["vectors"], "vectors"),
        (vec!["vectors", "--stdio", "--x"], "vectors"),
    ];
    for (args, cmd) in cases {
        let o = run(&args);
        assert_usage(&o, cmd);
    }

    // An unreadable --file is not a usage error: as in Go's oracle, the
    // operation fails (`migrations_dir` with `path`, exit 1; contract 1
    // keeps exit 2 for unknown commands and flags and missing flags).
    let dir = tempfile::tempdir().unwrap();
    let missing = dir.path().join("missing.sql");
    for file in [path_str(&missing), path_str(dir.path())] {
        let o = run(&["validate", "--label", "l", "--file", file]);
        assert_eq!(o.exit, 1, "{}", o.stdout);
        assert_eq!(o.json["ok"], false);
        assert_eq!(
            o.json["error"]["category"], "migrations_dir",
            "{}",
            o.stdout
        );
        assert_eq!(o.json["error"]["path"], file);
    }
}

#[test]
fn flag_forms() {
    let root = fixture();
    let r = root.path();
    let base = path_str(r);
    let same = |forms: &[&[&str]]| {
        let outs: Vec<Output> = forms.iter().map(|a| run_in(a, r, &[])).collect();
        for o in &outs[1..] {
            assert_eq!(o.stdout, outs[0].stdout, "{forms:?}");
            assert_eq!(o.exit, outs[0].exit, "{forms:?}");
        }
        outs[0].clone()
    };

    let dsn = "sqlite:db/app.db?_txlock=immediate";
    same(&[
        &["normalize-dsn", "--dsn", dsn, "--base-dir", base],
        &["normalize-dsn", "--base-dir", base, "--dsn", dsn],
        &[
            "normalize-dsn",
            &format!("--dsn={dsn}"),
            &format!("--base-dir={base}"),
        ],
        &["normalize-dsn", "--base-dir", base, &format!("--dsn={dsn}")],
    ]);
    // A value may start with `--` or contain `=`; `--x=` gives "".
    same(&[
        &[
            "normalize-dsn",
            "--dsn",
            "--base-dir",
            "--base-dir",
            "--dsn",
        ],
        &["normalize-dsn", "--base-dir=--dsn", "--dsn=--base-dir"],
    ]);
    same(&[
        &["normalize-dsn", "--dsn", ""],
        &["normalize-dsn", "--dsn="],
    ]);
    let v = same(&[
        &["validate", "--label", "txn.sql", "--file", "txn.sql"],
        &["validate", "--file", "txn.sql", "--label", "txn.sql"],
        &["validate", "--file=txn.sql", "--label=txn.sql"],
        &["validate", "--label=txn.sql", "--file", "txn.sql"],
    ]);
    assert_eq!(v.json["command"], "validate");
    for cmd in ["status", "drift"] {
        same(&[
            &[
                cmd,
                "--dsn",
                "sqlite:db/app.db",
                "--dir",
                "m",
                "--base-dir",
                base,
            ],
            &[
                cmd,
                "--base-dir",
                base,
                "--dir",
                "m",
                "--dsn",
                "sqlite:db/app.db",
            ],
            &[
                cmd,
                "--dir=m",
                &format!("--base-dir={base}"),
                "--dsn=sqlite:db/app.db",
            ],
        ]);
    }
    // Failed writes (empty DSN) keep the database untouched, so the forms
    // can be compared too.
    let u = same(&[
        &[
            "up",
            "--dsn",
            "",
            "--dir",
            "m",
            "--out-of-order",
            "warn",
            "--lock-timeout-ms",
            "10",
        ],
        &[
            "up",
            "--lock-timeout-ms=10",
            "--out-of-order=warn",
            "--dir=m",
            "--dsn=",
        ],
        &[
            "up",
            "--out-of-order",
            "warn",
            "--dsn=",
            "--lock-timeout-ms",
            "10",
            "--dir",
            "m",
        ],
    ]);
    assert_eq!(u.json["command"], "up");
    same(&[
        &["down", "--dsn", "", "--dir", "m", "--lock-timeout-ms", "0"],
        &["down", "--lock-timeout-ms=0", "--dir", "m", "--dsn="],
    ]);
    // The flags reach the engine: every accepted form still runs it.
    for o in [
        engine_cmd(r, "up", &["--out-of-order=error"]),
        engine_cmd(
            r,
            "up",
            &["--out-of-order", "warn", "--lock-timeout-ms", "0"],
        ),
        engine_cmd(r, "down", &["--lock-timeout-ms=1000"]),
    ] {
        assert_ne!(o.json["error"]["category"], "usage", "{}", o.stdout);
    }
}

#[test]
fn version_reports_sqlite_pin() {
    let o = run(&["version"]);
    assert_eq!(o.exit, 0, "{}", o.stdout);
    let j = &o.json;
    assert_eq!(j["command"], "version");
    assert_eq!(j["ok"], true);
    assert_eq!(j["engine"], "rust");
    assert_eq!(j["engine_version"], env!("CARGO_PKG_VERSION"));
    assert_eq!(j["sqlite_version"], "3.54.1");
    let opts: Vec<&str> = j["compile_options"]
        .as_array()
        .expect("compile_options is an array")
        .iter()
        .map(|v| v.as_str().expect("string option"))
        .collect();
    assert!(opts.contains(&"DEFAULT_MEMSTATUS=0"), "{opts:?}");
    assert!(
        !opts.iter().any(|o| o.starts_with("ENABLE_LOAD_EXTENSION")),
        "{opts:?}"
    );
}

/// Contract 1: an empty `--dir` or `--file` is a usage error, like an
/// absent flag, and nothing is created; an empty `--dsn` reaches the
/// engine (`dsn_invalid`); an empty `--label` is a valid label.
#[test]
fn empty_flag_values() {
    let root = fixture();
    let r = root.path();
    for cmd in ["up", "down", "status", "drift"] {
        for args in [
            vec![cmd, "--dsn", "x.db", "--dir", ""],
            vec![cmd, "--dir=", "--dsn=x.db"],
        ] {
            let o = run_in(&args, r, &[]);
            assert_usage(&o, cmd);
            assert_eq!(
                o.json["error"]["message"], "missing required flag: one of --dir or --stdin",
                "{}",
                o.stdout
            );
        }
        let o = run_in(&[cmd, "--dsn", "", "--dir", "m"], r, &[]);
        assert_eq!(o.exit, 1, "{}", o.stdout);
        assert_eq!(o.json["error"]["category"], "dsn_invalid", "{}", o.stdout);
        assert_eq!(
            o.json["error"]["message"], "peng/sqlite: empty DSN",
            "{}",
            o.stdout
        );
    }
    assert!(!r.join("x.db").exists(), "an empty --dir created x.db");

    let o = run_in(&["validate", "--label", "l", "--file", ""], r, &[]);
    assert_usage(&o, "validate");
    assert_eq!(
        o.json["error"]["message"], "missing required flag --file",
        "{}",
        o.stdout
    );
    let o = run_in(&["validate", "--label", "", "--file", "ok.sql"], r, &[]);
    assert_eq!(o.exit, 0, "{}", o.stdout);
    assert_eq!(o.json["ok"], true, "{}", o.stdout);
    let o = run_in(&["normalize-dsn", "--dsn", ""], r, &[]);
    assert_eq!(o.json["error"]["category"], "dsn_invalid", "{}", o.stdout);
}

/// SIGINT cancels a running `up` as Go's `signal.NotifyContext` does: one
/// JSON object with category `cancelled`, exit 1, nothing applied, the
/// migration rolled back and no journal left behind. Unix only (Windows
/// has no SIGINT to send to another process).
#[test]
fn sigint_cancels_a_running_migration() {
    signal_cancels_a_running_migration("INT");
}

/// SIGTERM, what service managers and installers send to stop a process,
/// cancels exactly as SIGINT does (contract section 1).
#[test]
fn sigterm_cancels_a_running_migration() {
    signal_cancels_a_running_migration("TERM");
}

/// SIGHUP (the controlling terminal went away) cancels as SIGINT does.
#[test]
fn sighup_cancels_a_running_migration() {
    signal_cancels_a_running_migration("HUP");
}

/// Sends `SIG<sig>` to a `peng-migrate up` whose migration is running and
/// checks the cancelled result. Unix only.
fn signal_cancels_a_running_migration(sig: &str) {
    if cfg!(windows) {
        return;
    }
    use std::process::{Command, Stdio};
    use std::time::{Duration, Instant};

    let root = tempfile::tempdir().unwrap();
    let r = root.path();
    let m = r.join("m");
    std::fs::create_dir(&m).unwrap();
    std::fs::write(
        m.join("1_a.up.sql"),
        "-- peng:foreign_keys off\nCREATE TABLE t (x);\nWITH RECURSIVE c(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM c WHERE i < 300000000) INSERT INTO t SELECT i FROM c;\n",
    )
    .unwrap();
    std::fs::write(m.join("1_a.down.sql"), "DROP TABLE t;\n").unwrap();
    let db = r.join("db/app.db");
    let journal = r.join("db/app.db-journal");

    let mut child = Command::new(env!("CARGO_BIN_EXE_peng-migrate"))
        .args([
            "up",
            "--dsn",
            "sqlite:db/app.db",
            "--dir",
            "m",
            "--base-dir",
        ])
        .arg(r)
        .current_dir(r)
        .env_remove("PENG_FAULT")
        .stdin(Stdio::null())
        .stdout(Stdio::piped())
        .stderr(Stdio::piped())
        .spawn()
        .expect("spawn peng-migrate");
    // The body is running once its transaction has a journal.
    let start = Instant::now();
    while !journal.exists() {
        assert!(
            start.elapsed() < Duration::from_secs(60),
            "the migration never started"
        );
        if let Some(status) = child.try_wait().unwrap() {
            panic!("peng-migrate exited early: {status}");
        }
        std::thread::sleep(Duration::from_millis(20));
    }
    std::thread::sleep(Duration::from_millis(300));
    let sent = Command::new("kill")
        .args([&format!("-{sig}"), &child.id().to_string()])
        .status()
        .expect("run kill");
    assert!(sent.success());

    let start = Instant::now();
    while child.try_wait().unwrap().is_none() {
        if start.elapsed() > Duration::from_secs(60) {
            let _ = child.kill();
            panic!("peng-migrate kept running after SIG{sig}");
        }
        std::thread::sleep(Duration::from_millis(20));
    }
    let out = child.wait_with_output().unwrap();
    let stdout = String::from_utf8(out.stdout).unwrap();
    assert_eq!(out.status.code(), Some(1), "{stdout}");
    let line = stdout.strip_suffix('\n').expect("one line");
    assert!(!line.contains('\n'), "{stdout}");
    let json: Value = serde_json::from_str(line).unwrap();
    assert_schema_valid(&json);
    assert_eq!(json["ok"], false, "{stdout}");
    assert_eq!(json["error"]["category"], "cancelled", "{stdout}");
    assert_eq!(json["applied"], json!([]), "{stdout}");

    assert!(!journal.exists(), "the journal was left behind");
    let c = survivors(&db);
    assert_eq!(c, (0, 0), "table t or a bookkeeping row survived");
}

/// Under `nohup` (SIGHUP ignored at start) a hang-up does not cancel a
/// running `up`; SIGTERM still does. Go's
/// TestRun_IgnoredStopSignalsStayIgnored is the twin. Unix only.
#[test]
fn nohup_keeps_sighup_ignored() {
    ignored_stop_signal_stays_ignored(&["nohup"], "-HUP");
}

/// A script's background job starts with SIGINT ignored
/// (`peng-migrate up &` in `sh`): a Ctrl-C meant for the script does not
/// cancel it. Go's TestRun_IgnoredStopSignalsStayIgnored is the twin.
#[test]
fn an_ignored_sigint_stays_ignored() {
    ignored_stop_signal_stays_ignored(&["sh", "-c", "trap '' INT; exec \"$0\" \"$@\""], "-INT");
}

/// Starts `up` on a slow migration through `launcher` (which leaves `sig`
/// ignored), sends `sig`, checks the run goes on, then stops it with
/// SIGTERM. Unix only.
fn ignored_stop_signal_stays_ignored(launcher: &[&str], sig: &str) {
    if cfg!(windows) {
        return;
    }
    use std::process::{Command, Stdio};
    use std::time::{Duration, Instant};

    let root = tempfile::tempdir().unwrap();
    let r = root.path();
    let m = r.join("m");
    std::fs::create_dir(&m).unwrap();
    std::fs::write(
        m.join("1_a.up.sql"),
        "-- peng:foreign_keys off\nCREATE TABLE t (x);\nWITH RECURSIVE c(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM c WHERE i < 300000000) INSERT INTO t SELECT i FROM c;\n",
    )
    .unwrap();
    std::fs::write(m.join("1_a.down.sql"), "DROP TABLE t;\n").unwrap();
    let journal = r.join("db/app.db-journal");
    let mut child = Command::new(launcher[0])
        .args(&launcher[1..])
        .arg(env!("CARGO_BIN_EXE_peng-migrate"))
        .args([
            "up",
            "--dsn",
            "sqlite:db/app.db",
            "--dir",
            "m",
            "--base-dir",
        ])
        .arg(r)
        .current_dir(r)
        .env_remove("PENG_FAULT")
        .stdin(Stdio::null())
        .stdout(Stdio::piped())
        .stderr(Stdio::piped())
        .spawn()
        .expect("spawn nohup peng-migrate");
    let start = Instant::now();
    while !journal.exists() {
        assert!(
            start.elapsed() < Duration::from_secs(60),
            "the migration never started"
        );
        if let Some(status) = child.try_wait().unwrap() {
            panic!("peng-migrate exited early: {status}");
        }
        std::thread::sleep(Duration::from_millis(20));
    }
    std::thread::sleep(Duration::from_millis(300));
    let pid = child.id().to_string();
    let kill = |sig: &str| {
        assert!(
            Command::new("kill")
                .args([sig, &pid])
                .status()
                .expect("run kill")
                .success()
        );
    };
    kill(sig);
    std::thread::sleep(Duration::from_secs(1));
    assert!(
        child.try_wait().unwrap().is_none(),
        "{sig}, ignored at start, stopped the run"
    );
    kill("-TERM");
    let start = Instant::now();
    while child.try_wait().unwrap().is_none() {
        if start.elapsed() > Duration::from_secs(60) {
            let _ = child.kill();
            panic!("peng-migrate kept running after SIGTERM");
        }
        std::thread::sleep(Duration::from_millis(20));
    }
    let out = child.wait_with_output().unwrap();
    let stdout = String::from_utf8(out.stdout).unwrap();
    let json: Value = serde_json::from_str(stdout.trim_end()).unwrap();
    assert_eq!(json["error"]["category"], "cancelled", "{stdout}");
}

/// A stop signal ends `up --stdin` while it waits for its input: the
/// pipe stays open (an installer that never closes it), SIGTERM still
/// gives one JSON object with category `cancelled` and exit 1, and the
/// database is not created. Unix only.
#[test]
fn sigterm_stops_an_up_waiting_on_stdin() {
    if cfg!(windows) {
        return;
    }
    use std::process::{Command, Stdio};
    use std::time::{Duration, Instant};

    let root = tempfile::tempdir().unwrap();
    let r = root.path();
    let mut child = Command::new(env!("CARGO_BIN_EXE_peng-migrate"))
        .args(["up", "--dsn", "app.db", "--stdin", "--base-dir"])
        .arg(r)
        .current_dir(r)
        .env_remove("PENG_FAULT")
        .stdin(Stdio::piped())
        .stdout(Stdio::piped())
        .stderr(Stdio::piped())
        .spawn()
        .expect("spawn peng-migrate");
    let stdin = child.stdin.take();
    // The stop handler is installed before the command runs; give the
    // process time to reach the read.
    std::thread::sleep(Duration::from_millis(500));
    assert!(
        child.try_wait().unwrap().is_none(),
        "exited before the signal"
    );
    let sent = Command::new("kill")
        .args(["-TERM", &child.id().to_string()])
        .status()
        .expect("run kill");
    assert!(sent.success());

    let start = Instant::now();
    while child.try_wait().unwrap().is_none() {
        if start.elapsed() > Duration::from_secs(20) {
            let _ = child.kill();
            panic!("peng-migrate kept waiting on stdin after SIGTERM");
        }
        std::thread::sleep(Duration::from_millis(20));
    }
    drop(stdin);
    let out = child.wait_with_output().unwrap();
    let stdout = String::from_utf8(out.stdout).unwrap();
    assert_eq!(out.status.code(), Some(1), "{stdout}");
    let json: Value = serde_json::from_str(stdout.trim_end()).unwrap();
    assert_schema_valid(&json);
    assert_eq!(json["error"]["category"], "cancelled", "{stdout}");
    assert_eq!(json["applied"], json!([]), "{stdout}");
    assert!(!r.join("app.db").exists(), "the database was created");
}

/// What survived a cancelled `up`: (1 if table t is still there, applied
/// rows), read through the binary itself so this crate needs no SQLite
/// dependency.
fn survivors(db: &Path) -> (usize, usize) {
    assert!(db.exists());
    let root = db.parent().unwrap().parent().unwrap();
    let o = run_in(
        &[
            "status",
            "--dsn",
            "sqlite:db/app.db",
            "--dir",
            "m",
            "--base-dir",
            path_str(root),
        ],
        root,
        &[],
    );
    assert_eq!(o.json["ok"], true, "{}", o.stdout);
    let applied = o.json["migrations"]
        .as_array()
        .unwrap()
        .iter()
        .filter(|m| m["applied"] == true)
        .count();
    // `up` of a migration whose body is `CREATE TABLE t` would fail if t
    // survived, so a successful re-run proves it was rolled back; use a
    // copy so the check does not leave the database changed.
    let copy = tempfile::tempdir().unwrap();
    std::fs::create_dir(copy.path().join("db")).unwrap();
    std::fs::copy(db, copy.path().join("db/app.db")).unwrap();
    let m = copy.path().join("m");
    std::fs::create_dir(&m).unwrap();
    std::fs::write(m.join("1_a.up.sql"), "CREATE TABLE t (x);\n").unwrap();
    std::fs::write(m.join("1_a.down.sql"), "DROP TABLE t;\n").unwrap();
    let up = run_in(
        &[
            "up",
            "--dsn",
            "sqlite:db/app.db",
            "--dir",
            "m",
            "--base-dir",
            path_str(copy.path()),
        ],
        copy.path(),
        &[],
    );
    let t_left = usize::from(up.json["ok"] != true);
    (t_left, applied)
}

/// Runs `peng-migrate <args>` in `cwd` and returns (exit, stdout, stderr).
fn run_raw(args: &[&str], cwd: &Path) -> (i32, String, String) {
    let out = std::process::Command::new(env!("CARGO_BIN_EXE_peng-migrate"))
        .args(args)
        .current_dir(cwd)
        .env_remove("PENG_FAULT")
        .stdin(std::process::Stdio::null())
        .output()
        .expect("spawn peng-migrate");
    (
        out.status.code().expect("exit status"),
        String::from_utf8(out.stdout).unwrap(),
        String::from_utf8(out.stderr).unwrap(),
    )
}

/// The stderr lines of a `--progress` run, each parsed as one JSON object.
fn progress_events(stderr: &str) -> Vec<Value> {
    assert!(
        stderr.is_empty() || stderr.ends_with('\n'),
        "stderr does not end in a newline: {stderr:?}"
    );
    stderr
        .lines()
        .map(|l| {
            let v: Value = serde_json::from_str(l)
                .unwrap_or_else(|e| panic!("stderr line is not JSON ({e}): {l:?}"));
            assert!(v.is_object(), "{l}");
            v
        })
        .collect()
}

/// `up --progress` writes one JSON object per line on stderr, in order:
/// the lock wait, the lock, then each migration started and applied.
/// stdout is byte-identical to a run without `--progress`, which writes
/// nothing on stderr.
#[test]
fn up_progress_writes_events_on_stderr_and_leaves_stdout_unchanged() {
    let root = fixture();
    let r = root.path();
    std::fs::write(r.join("m/2_b.up.sql"), "CREATE TABLE u(x);\n").unwrap();
    std::fs::write(r.join("m/2_b.down.sql"), "DROP TABLE u;\n").unwrap();
    let base = [
        "up",
        "--dsn",
        "sqlite:db/app.db",
        "--dir",
        "m",
        "--base-dir",
    ];
    let mut plain: Vec<&str> = base.to_vec();
    plain.push(path_str(r));
    let mut with: Vec<&str> = plain.clone();
    with.push("--progress");

    let (code0, out0, err0) = run_raw(&plain, r);
    assert_eq!(code0, 0, "{out0}");
    assert_eq!(err0, "", "stderr without --progress");
    std::fs::remove_dir_all(r.join("db")).unwrap();
    let (code1, out1, err1) = run_raw(&with, r);
    assert_eq!(code1, 0, "{out1}");
    assert_eq!(out1, out0, "stdout changed with --progress");

    let events = progress_events(&err1);
    let names: Vec<&str> = events
        .iter()
        .map(|e| e["event"].as_str().expect("event is a string"))
        .collect();
    assert_eq!(
        names,
        [
            "lock_wait",
            "lock_acquired",
            "migration_started",
            "migration_applied",
            "migration_started",
            "migration_applied"
        ],
        "{err1}"
    );
    assert_eq!(events[0], json!({"event": "lock_wait", "timeout_ms": null}));
    assert_eq!(events[1], json!({"event": "lock_acquired"}));
    assert_eq!(
        events[2],
        json!({"event": "migration_started", "version": "1", "name": "a"})
    );
    assert_eq!(
        events[4],
        json!({"event": "migration_started", "version": "2", "name": "b"})
    );
    for (i, (v, n)) in [(3, ("1", "a")), (5, ("2", "b"))] {
        let e = events[i].as_object().unwrap();
        assert_eq!(e.len(), 4, "{err1}");
        assert_eq!(e["event"], "migration_applied");
        assert_eq!(e["version"], v);
        assert_eq!(e["name"], n);
        assert!(e["duration_ms"].is_u64(), "{err1}");
    }

    // Nothing pending: only the lock events; a timeout is reported.
    let mut again = with.clone();
    again.extend(["--lock-timeout-ms", "250"]);
    let (code2, _, err2) = run_raw(&again, r);
    assert_eq!(code2, 0);
    assert_eq!(
        progress_events(&err2),
        [
            json!({"event": "lock_wait", "timeout_ms": 250}),
            json!({"event": "lock_acquired"})
        ]
    );
}

/// A failing migration: started is reported, applied is not, and the
/// result on stdout is the failure.
#[test]
fn up_progress_stops_at_a_failing_migration() {
    let root = fixture();
    let r = root.path();
    std::fs::write(r.join("m/2_b.up.sql"), "CREATE TABLE t(x);\n").unwrap();
    std::fs::write(r.join("m/2_b.down.sql"), "SELECT 1;\n").unwrap();
    let o = engine_cmd(r, "up", &["--progress"]);
    assert_eq!(o.json["ok"], false, "{}", o.stdout);
    let (_, _, err) = run_raw(
        &[
            "up",
            "--dsn",
            "sqlite:db/app.db",
            "--dir",
            "m",
            "--base-dir",
            path_str(r),
            "--progress",
        ],
        r,
    );
    let names: Vec<Value> = progress_events(&err)
        .into_iter()
        .map(|e| e["event"].clone())
        .collect();
    assert_eq!(
        names,
        [
            json!("lock_wait"),
            json!("lock_acquired"),
            json!("migration_started")
        ],
        "{err}"
    );
}

/// `--progress` is a switch: it takes no value, it is given at most once,
/// and only `up` accepts it.
#[test]
fn progress_is_a_switch_of_up_only() {
    let root = fixture();
    let r = root.path();
    let o = engine_cmd(r, "up", &["--progress=true"]);
    assert_usage(&o, "up");
    let o = engine_cmd(r, "up", &["--progress", "--progress"]);
    assert_usage(&o, "up");
    assert_eq!(
        o.json["error"]["message"], "flag --progress given twice",
        "{}",
        o.stdout
    );
    for cmd in ["down", "status", "drift"] {
        let o = engine_cmd(r, cmd, &["--progress"]);
        assert_usage(&o, cmd);
    }
    // A switch does not take the next argument as its value.
    let o = run_in(
        &[
            "up",
            "--progress",
            "--dsn",
            "sqlite:db/app.db",
            "--dir",
            "m",
            "--base-dir",
            path_str(r),
        ],
        r,
        &[],
    );
    assert_eq!(o.json["ok"], true, "{}", o.stdout);
}
