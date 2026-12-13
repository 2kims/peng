//! Shared helpers: run the built `peng-migrate` binary and check every
//! output against `rs/schema/peng-migrate.schema.json`.

pub mod schema;

use std::io::Write;
use std::path::Path;
use std::process::{Command, Stdio};
use std::sync::OnceLock;

use serde_json::Value;

/// What one invocation produced.
#[derive(Debug, Clone)]
pub struct Output {
    pub json: Value,
    pub exit: i32,
    /// The exact stdout text.
    pub stdout: String,
}

/// The output JSON Schema.
pub fn output_schema() -> &'static Value {
    static SCHEMA: OnceLock<Value> = OnceLock::new();
    SCHEMA.get_or_init(|| {
        let path = Path::new(env!("CARGO_MANIFEST_DIR")).join("../schema/peng-migrate.schema.json");
        let text = std::fs::read_to_string(&path)
            .unwrap_or_else(|e| panic!("read {}: {e}", path.display()));
        serde_json::from_str(&text).unwrap_or_else(|e| panic!("parse {}: {e}", path.display()))
    })
}

/// Panics unless `doc` is valid against the output schema.
pub fn assert_schema_valid(doc: &Value) {
    let errs = schema::validate(output_schema(), doc).expect("schema uses only supported keywords");
    assert!(
        errs.is_empty(),
        "output does not match the schema: {doc}\n{errs:#?}"
    );
}

/// Runs `peng-migrate <args>` in `cwd` with `env` added, and checks the
/// contract's output rules: stdout is exactly one JSON object and `\n`,
/// valid against the schema, and the exit status is 0, 1 or 2 as `ok`
/// says (2 only for `usage` errors).
pub fn run_in(args: &[&str], cwd: &Path, env: &[(&str, &str)]) -> Output {
    run_with_stdin(args, cwd, env, None)
}

/// [`run_in`] with `stdin` written to the process's standard input (`None`:
/// standard input is `/dev/null`).
pub fn run_with_stdin(
    args: &[&str],
    cwd: &Path,
    env: &[(&str, &str)],
    stdin: Option<&[u8]>,
) -> Output {
    let mut cmd = Command::new(env!("CARGO_BIN_EXE_peng-migrate"));
    cmd.args(args)
        .current_dir(cwd)
        .env_remove("PENG_FAULT")
        .stdout(Stdio::piped())
        .stderr(Stdio::piped())
        .stdin(if stdin.is_some() {
            Stdio::piped()
        } else {
            Stdio::null()
        });
    for (k, v) in env {
        cmd.env(k, v);
    }
    let mut child = cmd.spawn().expect("spawn peng-migrate");
    if let Some(input) = stdin {
        let mut pipe = child.stdin.take().expect("stdin pipe");
        // A process that exits without reading closes the pipe: ignore.
        let _ = pipe.write_all(input);
    }
    let out = child.wait_with_output().expect("wait for peng-migrate");
    let stdout = String::from_utf8(out.stdout).expect("stdout is UTF-8");
    let exit = out
        .status
        .code()
        .expect("peng-migrate exited with a status");
    let line = stdout
        .strip_suffix('\n')
        .unwrap_or_else(|| panic!("stdout does not end in a newline: {stdout:?}"));
    assert!(
        !line.contains('\n'),
        "stdout has more than one line: {stdout:?}"
    );
    let json: Value = serde_json::from_str(line)
        .unwrap_or_else(|e| panic!("stdout is not JSON ({e}): {stdout:?}"));
    assert!(json.is_object(), "stdout is not a JSON object: {stdout}");
    assert_schema_valid(&json);
    let usage = json["error"]["category"] == "usage";
    assert_eq!(exit == 2, usage, "exit {exit} for {stdout}");
    let out = Output { json, exit, stdout };
    if !usage && env.iter().all(|(k, _)| *k != "PENG_FAULT") {
        assert_exit_matches_ok(&out);
    }
    out
}

/// [`run_in`] in a fresh temporary directory with no extra environment.
pub fn run(args: &[&str]) -> Output {
    let dir = tempfile::tempdir().expect("temp dir");
    run_in(args, dir.path(), &[])
}

/// Panics unless `out` is a usage error for `command` with exit status 2
/// and exactly the four envelope keys.
pub fn assert_usage(out: &Output, command: &str) {
    assert_eq!(out.exit, 2, "{}", out.stdout);
    let o = out.json.as_object().expect("object");
    assert_eq!(o.len(), 4, "{}", out.stdout);
    assert_eq!(out.json["schema"], 1);
    assert_eq!(out.json["command"], command, "{}", out.stdout);
    assert_eq!(out.json["ok"], false);
    let e = out.json["error"].as_object().expect("error object");
    assert_eq!(e.len(), 2, "{}", out.stdout);
    assert_eq!(e["category"], "usage");
    assert!(
        e["message"].as_str().is_some_and(|m| !m.is_empty()),
        "{}",
        out.stdout
    );
}

/// Panics unless the exit status agrees with `ok`: 0 for success, 1 for a
/// failure that is not a usage error.
pub fn assert_exit_matches_ok(out: &Output) {
    let ok = out.json["ok"].as_bool().expect("ok is a boolean");
    let want = if ok { 0 } else { 1 };
    assert_eq!(out.exit, want, "{}", out.stdout);
    if !ok {
        assert_ne!(out.json["error"]["category"], "usage", "{}", out.stdout);
    }
}
