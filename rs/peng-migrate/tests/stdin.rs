//! `--stdin`: migrations as JSON on standard input (issues #17 and #26),
//! an array of the shape of peng-node's `MigrationInput[]`, or an object
//! that adds the migration order. Every output goes through
//! `support::run_with_stdin`, which checks it against the JSON Schema.

mod support;

use std::path::Path;

use serde_json::{Value, json};
use support::{Output, assert_usage, run, run_in, run_with_stdin};

const ENGINE_COMMANDS: [&str; 5] = ["up", "down", "adopt", "status", "drift"];

/// The flags `cmd` needs besides its source and DSN: adopt must be told how.
fn how(cmd: &str) -> &'static [&'static str] {
    if cmd == "adopt" {
        &["--from-user-version"]
    } else {
        &[]
    }
}

fn path_str(p: &Path) -> &str {
    p.to_str().expect("UTF-8 temp path")
}

/// Runs `cmd --dsn sqlite:db/app.db --base-dir <root> <extra>` in `root`.
fn engine(root: &Path, cmd: &str, extra: &[&str], stdin: Option<&[u8]>) -> Output {
    let mut args = vec![
        cmd,
        "--dsn",
        "sqlite:db/app.db",
        "--base-dir",
        path_str(root),
    ];
    args.extend_from_slice(extra);
    match stdin {
        Some(_) => run_with_stdin(&args, root, &[], stdin),
        None => run_in(&args, root, &[]),
    }
}

fn stdin_json(root: &Path, cmd: &str, input: &Value) -> Output {
    let bytes = serde_json::to_vec(input).unwrap();
    engine(root, cmd, &["--stdin"], Some(&bytes))
}

/// Standard base64 with padding.
fn b64(bytes: &[u8]) -> String {
    const A: &[u8; 64] = b"ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/";
    let mut s = String::new();
    for chunk in bytes.chunks(3) {
        let n = chunk
            .iter()
            .enumerate()
            .fold(0u32, |n, (i, &b)| n | (u32::from(b) << (16 - 8 * i)));
        for i in 0..4 {
            if i <= chunk.len() {
                s.push(A[(n >> (18 - 6 * i) & 63) as usize] as char);
            } else {
                s.push('=');
            }
        }
    }
    s
}

#[test]
fn b64_helper_is_standard() {
    assert_eq!(b64(b""), "");
    assert_eq!(b64(b"f"), "Zg==");
    assert_eq!(b64(b"fo"), "Zm8=");
    assert_eq!(b64(b"foo"), "Zm9v");
}

#[test]
fn dir_and_stdin_are_exclusive_and_one_is_required() {
    for cmd in ENGINE_COMMANDS {
        for args in [
            vec![cmd, "--dsn", "d", "--dir", "m", "--stdin"],
            vec![cmd, "--stdin", "--dsn", "d", "--dir=m"],
            vec![cmd, "--dsn", "d", "--dir=", "--stdin"],
            vec![cmd, "--dsn", "d"],
            vec![cmd, "--dsn", "d", "--stdin", "--stdin"],
            vec![cmd, "--dsn", "d", "--stdin=true"],
            vec![cmd, "--dsn", "d", "--stdin="],
            vec![cmd, "--stdin"],
        ] {
            let args = [&args[..], how(cmd)].concat();
            let root = tempfile::tempdir().unwrap();
            let o = run_with_stdin(&args, root.path(), &[], Some(b"[]"));
            assert_usage(&o, cmd);
            let msg = o.json["error"]["message"].as_str().unwrap();
            assert!(!msg.starts_with("unknown flag"), "{args:?}: {msg}");
        }
    }
    // Neither source: the message names both (exit 2).
    for cmd in ENGINE_COMMANDS {
        let o = run(&[&[cmd, "--dsn", "d"][..], how(cmd)].concat());
        assert_usage(&o, cmd);
        assert_eq!(
            o.json["error"]["message"],
            "missing required flag: one of --dir or --stdin"
        );
    }
    // Commands without --dir do not take --stdin.
    for (args, cmd) in [
        (
            vec!["validate", "--label", "l", "--file", "f", "--stdin"],
            "validate",
        ),
        (
            vec!["normalize-dsn", "--dsn", "d", "--stdin"],
            "normalize-dsn",
        ),
        (vec!["version", "--stdin"], "version"),
    ] {
        assert_usage(&run(&args), cmd);
    }
}

#[test]
fn stdin_can_come_first_or_last_among_the_flags() {
    let root = tempfile::tempdir().unwrap();
    let r = root.path();
    let o = run_with_stdin(
        &[
            "status",
            "--stdin",
            "--dsn",
            "sqlite:db/app.db",
            "--base-dir",
            path_str(r),
        ],
        r,
        &[],
        Some(b"[]"),
    );
    assert_eq!(o.exit, 0, "{}", o.stdout);
    assert_eq!(o.json["migrations"], json!([]));
}

#[test]
fn bad_json_and_wrong_shapes_fail_as_migrations_dir() {
    let ok = json!({"version": "1", "name": "a", "up": "SELECT 1;", "down": "SELECT 1;"});
    let with = |edit: &dyn Fn(&mut Value)| {
        let mut m = ok.clone();
        edit(&mut m);
        serde_json::to_vec(&json!([m])).unwrap()
    };
    let cases: Vec<(Vec<u8>, &str)> = vec![
        (b"".to_vec(), "parse migrations from stdin: "),
        (b"[".to_vec(), "parse migrations from stdin: "),
        (b"[] []".to_vec(), "parse migrations from stdin: "),
        (b"[\"\xff\"]".to_vec(), "parse migrations from stdin: "),
        (b"{}".to_vec(), "migrations on stdin must be a JSON array"),
        (b"null".to_vec(), "migrations on stdin must be a JSON array"),
        (
            b"[1]".to_vec(),
            "migrations on stdin: [0] must be an object",
        ),
        (
            with(&|m| {
                m.as_object_mut().unwrap().remove("version");
            }),
            "migrations on stdin: [0]: \"version\" must be a string",
        ),
        (
            with(&|m| m["name"] = json!(1)),
            "migrations on stdin: [0]: \"name\" must be a string",
        ),
        (
            with(&|m| m["up"] = json!(["SELECT 1;"])),
            "migrations on stdin: [0]: \"up\" must be a string",
        ),
        (
            with(&|m| {
                m.as_object_mut().unwrap().remove("down");
            }),
            "migrations on stdin: [0]: give exactly one of \"down\" and \"down_b64\"",
        ),
        (
            with(&|m| m["up_b64"] = json!("U0VMRUNUIDE7")),
            "migrations on stdin: [0]: give exactly one of \"up\" and \"up_b64\"",
        ),
        (
            with(&|m| {
                m.as_object_mut().unwrap().remove("down");
                m["down_b64"] = json!("not base64!");
            }),
            "migrations on stdin: [0]: \"down_b64\" is not valid base64 (standard alphabet, padded)",
        ),
        (
            with(&|m| m["checksum"] = json!("x")),
            "migrations on stdin: [0]: unknown field \"checksum\"",
        ),
    ];
    for cmd in ENGINE_COMMANDS {
        for (input, want) in &cases {
            let root = tempfile::tempdir().unwrap();
            let o = engine(
                root.path(),
                cmd,
                &[&["--stdin"][..], how(cmd)].concat(),
                Some(input),
            );
            assert_eq!(o.exit, 1, "{cmd} {input:?}: {}", o.stdout);
            let e = &o.json["error"];
            assert_eq!(e["category"], "migrations_dir", "{}", o.stdout);
            let msg = e["message"].as_str().unwrap();
            assert!(msg.starts_with(want), "{cmd} {input:?}: {msg}");
            // Nothing else: no path for stdin.
            assert_eq!(e.as_object().unwrap().len(), 2, "{}", o.stdout);
            // Read before the database is opened: nothing is created.
            assert!(!root.path().join("db").exists(), "{cmd} {input:?}");
        }
    }
}

#[test]
fn second_migration_is_named_by_its_index() {
    let root = tempfile::tempdir().unwrap();
    let o = stdin_json(
        root.path(),
        "up",
        &json!([
            {"version": "1", "name": "a", "up": "SELECT 1;", "down": "SELECT 1;"},
            {"version": "2", "name": "b", "up": "SELECT 1;"},
        ]),
    );
    assert_eq!(
        o.json["error"]["message"],
        "migrations on stdin: [1]: give exactly one of \"down\" and \"down_b64\""
    );
    assert_eq!(o.json["applied"], json!([]));
}

#[test]
fn invalid_ids_fail_as_the_in_memory_source_does() {
    let root = tempfile::tempdir().unwrap();
    let o = stdin_json(
        root.path(),
        "up",
        &json!([
            {"version": "1", "name": "a", "up": "SELECT 1;", "down": "SELECT 1;"},
            {"version": "2x", "name": "b", "up": "SELECT 1;", "down": "SELECT 1;"},
            {"version": "3", "name": "c-d", "up": "SELECT 1;", "down": "SELECT 1;"},
        ]),
    );
    assert_eq!(o.exit, 1, "{}", o.stdout);
    assert_eq!(o.json["applied"], json!([]));
    assert_eq!(
        o.json["error"],
        json!({
            "category": "migration_pair",
            "message": "migration \"2x_b\" is not a valid migration id: the version must be ASCII \
                        digits and the name ASCII letters, digits and underscores, as in \
                        <version>_<name>.up.sql",
            "version": "2x",
            "name": "b",
        })
    );
    // Duplicate versions are checked as for a directory.
    let o = stdin_json(
        root.path(),
        "status",
        &json!([
            {"version": "1", "name": "b", "up": "SELECT 1;", "down": "SELECT 1;"},
            {"version": "1", "name": "a", "up": "SELECT 1;", "down": "SELECT 1;"},
        ]),
    );
    assert_eq!(o.json["error"]["category"], "migration_pair");
    assert_eq!(o.json["error"]["other_name"], "b");
}

#[test]
fn errors_in_bodies_name_the_in_memory_label() {
    let root = tempfile::tempdir().unwrap();
    let o = stdin_json(
        root.path(),
        "up",
        &json!([{"version": "7", "name": "x", "up": "-- nothing\n", "down": "SELECT 1;"}]),
    );
    assert_eq!(
        o.json["error"]["category"], "empty_migration",
        "{}",
        o.stdout
    );
    assert_eq!(o.json["error"]["file"], "7_x.up.sql");
}

#[test]
fn down_with_a_missing_migration_names_the_in_memory_source() {
    let root = tempfile::tempdir().unwrap();
    let r = root.path();
    let one = json!([{"version": "1", "name": "a", "up": "SELECT 1;", "down": "SELECT 1;"}]);
    assert_eq!(stdin_json(r, "up", &one).exit, 0);
    let o = stdin_json(r, "down", &json!([]));
    assert_eq!(o.json["error"]["category"], "missing_files", "{}", o.stdout);
    assert_eq!(
        o.json["error"]["message"],
        "migration 1 (a) is recorded as applied but its files are missing from in-memory migrations"
    );
}

/// Bodies as bytes: a BOM, CRLF, a byte that is not UTF-8 in a comment, a
/// trailing space. The same bytes in files give the same checksums.
#[test]
fn stdin_bodies_checksum_like_the_same_files() {
    let up1: &[u8] = b"\xef\xbb\xbfCREATE TABLE t(x);\r\n-- caf\xe9 \n";
    let down1: &[u8] = b"DROP TABLE t;";
    let up2: &[u8] = b"INSERT INTO t VALUES ('\xc3\xa9');\n";
    let down2: &[u8] = b"DELETE FROM t;\n";
    let root = tempfile::tempdir().unwrap();
    let r = root.path();
    let m = r.join("m");
    std::fs::create_dir(&m).unwrap();
    for (f, b) in [
        ("0001_init.up.sql", up1),
        ("0001_init.down.sql", down1),
        ("0002_seed.up.sql", up2),
        ("0002_seed.down.sql", down2),
    ] {
        std::fs::write(m.join(f), b).unwrap();
    }
    // Given in a different order than the directory sorts them; the second
    // has UTF-8 string bodies, the first base64 ones.
    let input = json!([
        {"version": "0002", "name": "seed", "up": std::str::from_utf8(up2).unwrap(),
         "down": std::str::from_utf8(down2).unwrap()},
        {"version": "0001", "name": "init", "up_b64": b64(up1), "down_b64": b64(down1)},
    ]);
    let applied = stdin_json(r, "up", &input);
    assert_eq!(applied.exit, 0, "{}", applied.stdout);
    assert_eq!(
        applied.json["applied"],
        json!([{"version": "0001", "name": "init"}, {"version": "0002", "name": "seed"}])
    );
    let drift = engine(r, "drift", &["--dir", "m"], None);
    assert_eq!(drift.exit, 0, "{}", drift.stdout);
    assert_eq!(drift.json["count"], 0, "{}", drift.stdout);
    assert_eq!(drift.json["issues"], json!([]));
    let from_dir = engine(r, "status", &["--dir", "m"], None);
    let from_stdin = stdin_json(r, "status", &input);
    assert_eq!(from_dir.json, from_stdin.json);
    for s in from_dir.json["migrations"].as_array().unwrap() {
        assert_eq!(s["applied_checksum"], s["current_checksum"], "{s}");
        assert!(s.get("checksum_changed").is_none(), "{s}");
    }
    // A string body and the base64 of the same bytes are the same body.
    let as_b64 = json!([
        {"version": "0001", "name": "init", "up_b64": b64(up1), "down_b64": b64(down1)},
        {"version": "0002", "name": "seed", "up_b64": b64(up2), "down_b64": b64(down2)},
    ]);
    assert_eq!(stdin_json(r, "status", &as_b64).json, from_dir.json);
    assert_eq!(stdin_json(r, "drift", &as_b64).json["count"], 0);
    // Down reverts through stdin too.
    let down = stdin_json(r, "down", &input);
    assert_eq!(
        down.json["reverted"],
        json!({"version": "0002", "name": "seed"})
    );
}

#[test]
fn empty_array_is_an_empty_set() {
    let root = tempfile::tempdir().unwrap();
    let o = stdin_json(root.path(), "up", &json!([]));
    assert_eq!(o.exit, 0, "{}", o.stdout);
    assert_eq!(o.json["applied"], json!([]));
}
