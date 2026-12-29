//! Scenario runner (corpus/README.md, "Scenario files" and "Runner
//! rules"), plus the file steps and helpers the vector runner shares.
//!
//! The grader is independent of the engine it grades: database checks go
//! through its own `rusqlite` connection, DSNs are taken apart here, and
//! `hold_lock` locks the sidecar with `std::fs::File::try_lock`, never
//! with the engine's lock code.

use std::collections::BTreeSet;
use std::fs;
use std::path::{Component, Path, PathBuf};
use std::sync::{Barrier, mpsc};
use std::thread;
use std::time::{Duration, Instant};

use rusqlite::{Connection, OpenFlags, types::ValueRef};
use serde_json::{Map, Value, json};

use crate::{CaseResult, CommandResult, Engine, EngineError, canonical, project};

const DEFAULT_DSN: &str = "sqlite:db/app.db";
const DEFAULT_DIR: &str = "m";

/// How long `hold_lock` may take to get the lock before the step fails.
const LOCK_ACQUIRE_LIMIT: Duration = Duration::from_secs(30);

// ---------------------------------------------------------------------
// Shared helpers.

/// The `platform` value of the running platform.
pub(crate) fn this_platform() -> &'static str {
    if cfg!(windows) { "windows" } else { "unix" }
}

/// A corpus that breaks the format is a loud failure, like an engine
/// that cannot be driven.
pub(crate) fn corpus_error(where_: &Path, msg: &str) -> EngineError {
    EngineError(format!("corpus {}: {msg}", where_.display()))
}

/// Whether a case with this `platform` field runs here.
pub(crate) fn platform_runs(v: Option<&Value>) -> Result<bool, String> {
    match v {
        None => Ok(true),
        Some(Value::String(p)) if p == "any" => Ok(true),
        Some(Value::String(p)) if p == "unix" || p == "windows" => Ok(p == this_platform()),
        Some(other) => Err(format!("bad platform {other}")),
    }
}

/// Whether `id` matches `[a-z0-9][a-z0-9_.-]*`.
pub(crate) fn valid_id(id: &str) -> bool {
    let mut b = id.bytes();
    b.next()
        .is_some_and(|c| c.is_ascii_lowercase() || c.is_ascii_digit())
        && b.all(|c| c.is_ascii_lowercase() || c.is_ascii_digit() || b"_.-".contains(&c))
}

/// Standard base64 with padding (Go `base64.StdEncoding`).
pub(crate) fn b64decode(s: &str) -> Result<Vec<u8>, String> {
    fn val(c: u8) -> Option<u32> {
        Some(u32::from(match c {
            b'A'..=b'Z' => c - b'A',
            b'a'..=b'z' => c - b'a' + 26,
            b'0'..=b'9' => c - b'0' + 52,
            b'+' => 62,
            b'/' => 63,
            _ => return None,
        }))
    }
    let b = s.as_bytes();
    if !b.len().is_multiple_of(4) {
        return Err(format!("base64 length {} is not a multiple of 4", b.len()));
    }
    let mut out = Vec::with_capacity(b.len() / 4 * 3);
    for (i, chunk) in b.chunks(4).enumerate() {
        let last = (i + 1) * 4 == b.len();
        let pad = chunk.iter().rev().take_while(|&&c| c == b'=').count();
        if pad > 2 || (pad > 0 && !last) {
            return Err("misplaced base64 padding".into());
        }
        let mut n = 0u32;
        for &c in &chunk[..4 - pad] {
            n = (n << 6) | val(c).ok_or_else(|| format!("invalid base64 byte {c:#04x}"))?;
        }
        n <<= 6 * pad as u32;
        let bytes = [(n >> 16) as u8, (n >> 8) as u8, n as u8];
        // Go rejects non-zero bits in the padding position.
        if bytes[3 - pad..].iter().any(|&x| x != 0) {
            return Err("non-canonical base64 padding bits".into());
        }
        out.extend_from_slice(&bytes[..3 - pad]);
    }
    Ok(out)
}

/// The spellings of a case or vector root that projection replaces.
pub(crate) fn root_spellings(root: &Path) -> Vec<String> {
    let mut v = vec![root.to_string_lossy().into_owned()];
    if let Ok(r) = fs::canonicalize(root) {
        v.push(r.to_string_lossy().into_owned());
        #[cfg(windows)]
        if let Some(s) = v[1].strip_prefix(r"\\?\") {
            v.push(s.to_owned());
        }
    }
    v
}

/// Whether an engine response carries error category `internal`.
pub(crate) fn is_internal(v: &Value) -> bool {
    v.get("error")
        .and_then(|e| e.get("category"))
        .and_then(Value::as_str)
        == Some("internal")
}

/// A fresh, empty temporary directory for one case or vector kind,
/// removed on drop even when a `chmod` step made part of it unwritable.
pub(crate) struct TempRoot(Option<tempfile::TempDir>);

impl TempRoot {
    pub(crate) fn path(&self) -> &Path {
        self.0
            .as_ref()
            .map_or(Path::new(""), tempfile::TempDir::path)
    }
}

impl Drop for TempRoot {
    fn drop(&mut self) {
        if let Some(t) = self.0.take() {
            make_removable(t.path());
            let _ = t.close();
        }
    }
}

#[cfg(unix)]
fn make_removable(dir: &Path) {
    use std::os::unix::fs::PermissionsExt;
    let Ok(m) = fs::symlink_metadata(dir) else {
        return;
    };
    if !m.is_dir() {
        return;
    }
    let mode = m.permissions().mode();
    if mode & 0o700 != 0o700 {
        let _ = fs::set_permissions(dir, fs::Permissions::from_mode(mode | 0o700));
    }
    if let Ok(entries) = fs::read_dir(dir) {
        for e in entries.flatten() {
            make_removable(&e.path());
        }
    }
}

#[cfg(not(unix))]
fn make_removable(_dir: &Path) {}

pub(crate) fn temp_root(prefix: &str) -> Result<TempRoot, EngineError> {
    tempfile::Builder::new()
        .prefix(prefix)
        .tempdir()
        .map(|t| TempRoot(Some(t)))
        .map_err(|e| EngineError(format!("create temporary directory: {e}")))
}

/// A runner-side file step.
#[derive(Debug, Clone, PartialEq, Eq)]
pub(crate) enum FileOp {
    Write { path: String, body: Vec<u8> },
    Delete { path: String },
    Mkdir { path: String },
    Symlink { path: String, target: String },
    Chmod { path: String, mode: u32 },
}

fn str_field<'a>(m: &'a Map<String, Value>, k: &str) -> Result<&'a str, String> {
    m.get(k)
        .and_then(Value::as_str)
        .ok_or_else(|| format!("missing string field {k:?}"))
}

/// The flags of an engine step's opt-in fields, in this order: switches
/// `require_dir`, `atomic`, `exit_code`, `dev`, `require_order` (each `true`), then `newer` and
/// `checksum_changed` (`error` or `warn`). Which op takes which field is
/// checked by [`only_fields`].
fn guard_flags(m: &Map<String, Value>) -> Result<Vec<String>, String> {
    let mut flags = Vec::new();
    for (field, flag) in [
        ("require_dir", "--require-dir"),
        ("atomic", "--atomic"),
        ("exit_code", "--exit-code"),
        ("dev", "--dev"),
        ("require_order", "--require-order"),
    ] {
        match m.get(field) {
            None => {}
            Some(Value::Bool(true)) => flags.push(flag.to_owned()),
            Some(other) => return Err(format!("bad {field} {other} (want true)")),
        }
    }
    for (field, flag) in [
        ("newer", "--newer"),
        ("checksum_changed", "--checksum-changed"),
    ] {
        match m.get(field) {
            None => {}
            Some(Value::String(s)) if s == "error" || s == "warn" => {
                flags.push(flag.to_owned());
                flags.push(s.clone());
            }
            Some(other) => return Err(format!("bad {field} {other}")),
        }
    }
    Ok(flags)
}

fn only_fields(m: &Map<String, Value>, allowed: &[&str]) -> Result<(), String> {
    for k in m.keys() {
        if k != "op" && !allowed.contains(&k.as_str()) {
            return Err(format!("unexpected field {k:?}"));
        }
    }
    Ok(())
}

/// A relative path that stays inside the root.
fn rel_path(p: &str) -> Result<String, String> {
    let path = Path::new(p);
    let ok = !p.is_empty()
        && path
            .components()
            .all(|c| matches!(c, Component::Normal(_) | Component::CurDir));
    if ok {
        Ok(p.to_owned())
    } else {
        Err(format!(
            "path {p:?} must be relative and stay inside the root"
        ))
    }
}

/// Parses a file step whose op is `op`.
pub(crate) fn parse_file_op(op: &str, m: &Map<String, Value>) -> Result<FileOp, String> {
    let path = || rel_path(str_field(m, "path")?);
    Ok(match op {
        "write" => {
            only_fields(m, &["path", "body_b64"])?;
            FileOp::Write {
                path: path()?,
                body: b64decode(str_field(m, "body_b64")?)?,
            }
        }
        "delete" => {
            only_fields(m, &["path"])?;
            FileOp::Delete { path: path()? }
        }
        "mkdir" => {
            only_fields(m, &["path"])?;
            FileOp::Mkdir { path: path()? }
        }
        "symlink" => {
            only_fields(m, &["path", "target"])?;
            FileOp::Symlink {
                path: path()?,
                target: str_field(m, "target")?.to_owned(),
            }
        }
        "chmod" => {
            only_fields(m, &["path", "mode"])?;
            let mode = str_field(m, "mode")?;
            if !(3..=4).contains(&mode.len()) {
                return Err(format!("bad mode {mode:?}"));
            }
            FileOp::Chmod {
                path: path()?,
                mode: u32::from_str_radix(mode, 8).map_err(|_| format!("bad mode {mode:?}"))?,
            }
        }
        other => return Err(format!("unknown op {other:?}")),
    })
}

/// Performs a file step under `root`.
pub(crate) fn apply_file_op(root: &Path, op: &FileOp) -> Result<(), String> {
    let at = |p: &str| root.join(p);
    let r = match op {
        FileOp::Write { path, body } => {
            let p = at(path);
            if let Some(parent) = p.parent() {
                fs::create_dir_all(parent).map_err(|e| format!("write {path}: {e}"))?;
            }
            fs::write(&p, body)
        }
        FileOp::Delete { path } => fs::remove_file(at(path)),
        FileOp::Mkdir { path } => fs::create_dir_all(at(path)),
        FileOp::Symlink { path, target } => {
            let p = at(path);
            if let Some(parent) = p.parent() {
                fs::create_dir_all(parent).map_err(|e| format!("symlink {path}: {e}"))?;
            }
            symlink(target, &p)
        }
        FileOp::Chmod { path, mode } => chmod(&at(path), *mode),
    };
    r.map_err(|e| format!("{op:?}: {e}"))
}

#[cfg(unix)]
fn symlink(target: &str, link: &Path) -> std::io::Result<()> {
    std::os::unix::fs::symlink(target, link)
}

/// Windows: a directory or file symlink by what the target is now (the
/// corpus keeps symlink steps to unix cases; this serves the unit tests).
#[cfg(windows)]
fn symlink(target: &str, link: &Path) -> std::io::Result<()> {
    // Windows does not resolve '/' in a relative link target (Go's
    // runner uses filepath.FromSlash too).
    let target = &target.replace('/', "\\");
    let resolved = link.parent().unwrap_or(Path::new("")).join(target);
    if resolved.is_dir() {
        std::os::windows::fs::symlink_dir(target, link)
    } else {
        std::os::windows::fs::symlink_file(target, link)
    }
}

#[cfg(not(any(unix, windows)))]
fn symlink(_target: &str, _link: &Path) -> std::io::Result<()> {
    Err(std::io::Error::other(
        "symlink steps are for unix cases only",
    ))
}

#[cfg(unix)]
fn chmod(p: &Path, mode: u32) -> std::io::Result<()> {
    use std::os::unix::fs::PermissionsExt;
    fs::set_permissions(p, fs::Permissions::from_mode(mode))
}

#[cfg(not(unix))]
fn chmod(_p: &Path, _mode: u32) -> std::io::Result<()> {
    Err(std::io::Error::other("chmod steps are for unix cases only"))
}

// ---------------------------------------------------------------------
// Scenario files.

#[derive(Debug)]
struct Scenario {
    id: String,
    dsn: String,
    dir: String,
    steps: Vec<Step>,
}

#[derive(Debug)]
enum Step {
    File(FileOp),
    ExecSql(String),
    Engine {
        op: String,
        out_of_order: Option<String>,
        /// The command-line flags of the opt-in step fields
        /// ([`guard_flags`]).
        flags: Vec<String>,
        expect: Map<String, Value>,
    },
    /// `adopt`: the engine flags its `from_user_version` and `through`
    /// fields give (corpus/README.md).
    Adopt {
        flags: Vec<String>,
        expect: Map<String, Value>,
    },
    ConcurrentUp {
        n: usize,
        total: u64,
    },
    HoldLock(u64),
    Assert {
        field: String,
        value: Value,
    },
}

const ASSERTIONS: [&str; 7] = [
    "table_exists",
    "table_absent",
    "query_int",
    "bookkeeping_rows",
    "database_absent",
    "file_exists",
    "foreign_keys_on_next_connection",
];

fn parse_step(v: &Value) -> Result<Step, String> {
    let m = v.as_object().ok_or("step is not an object")?;
    let op = str_field(m, "op")?;
    Ok(match op {
        "write" | "delete" | "mkdir" | "symlink" | "chmod" => Step::File(parse_file_op(op, m)?),
        "exec_sql" => {
            only_fields(m, &["sql_b64"])?;
            let sql = b64decode(str_field(m, "sql_b64")?)?;
            Step::ExecSql(String::from_utf8(sql).map_err(|_| "exec_sql: SQL is not UTF-8")?)
        }
        "up" | "down" | "status" | "drift" => {
            only_fields(
                m,
                match op {
                    "up" => &[
                        "out_of_order",
                        "require_dir",
                        "newer",
                        "checksum_changed",
                        "atomic",
                        "dev",
                        "require_order",
                        "expect",
                    ],
                    "status" => &["require_dir", "require_order", "expect"],
                    "drift" => &["exit_code", "require_order", "expect"],
                    _ => &["require_order", "expect"],
                },
            )?;
            let expect = m
                .get("expect")
                .and_then(Value::as_object)
                .ok_or("missing object field \"expect\"")?
                .clone();
            let out_of_order = match m.get("out_of_order") {
                None => None,
                Some(Value::String(s)) if s == "error" || s == "warn" => Some(s.clone()),
                Some(other) => return Err(format!("bad out_of_order {other}")),
            };
            Step::Engine {
                op: op.to_owned(),
                out_of_order,
                flags: guard_flags(m)?,
                expect,
            }
        }
        "adopt" => {
            only_fields(m, &["from_user_version", "through", "expect"])?;
            let expect = m
                .get("expect")
                .and_then(Value::as_object)
                .ok_or("missing object field \"expect\"")?
                .clone();
            let mut flags = Vec::new();
            match m.get("from_user_version") {
                None => {}
                Some(Value::Bool(true)) => flags.push("--from-user-version".to_owned()),
                Some(other) => return Err(format!("bad from_user_version {other}")),
            }
            match m.get("through") {
                None => {}
                Some(Value::String(v)) => flags.extend(["--through".to_owned(), v.clone()]),
                Some(other) => return Err(format!("bad through {other}")),
            }
            Step::Adopt { flags, expect }
        }
        "concurrent_up" => {
            only_fields(m, &["n", "expect_total_applied"])?;
            let n = m.get("n").and_then(Value::as_u64).filter(|&n| n >= 2);
            let total = m.get("expect_total_applied").and_then(Value::as_u64);
            let (Some(n), Some(total)) = (n, total) else {
                return Err("concurrent_up needs n >= 2 and expect_total_applied >= 0".into());
            };
            Step::ConcurrentUp {
                n: usize::try_from(n).map_err(|_| "n too large")?,
                total,
            }
        }
        "hold_lock" => {
            only_fields(m, &["ms"])?;
            let ms = m.get("ms").and_then(Value::as_u64).filter(|&ms| ms >= 1);
            Step::HoldLock(ms.ok_or("hold_lock needs ms >= 1")?)
        }
        "assert" => {
            let fields: Vec<&String> = m.keys().filter(|k| *k != "op").collect();
            let [field] = fields[..] else {
                return Err(format!("assert needs exactly one field, has {fields:?}"));
            };
            if !ASSERTIONS.contains(&field.as_str()) {
                return Err(format!("unknown assertion {field:?}"));
            }
            let value = m[field].clone();
            check_assertion_value(field, &value)?;
            Step::Assert {
                field: field.clone(),
                value,
            }
        }
        other => return Err(format!("unknown op {other:?}")),
    })
}

fn check_assertion_value(field: &str, v: &Value) -> Result<(), String> {
    let ok = match field {
        "table_exists" | "table_absent" | "file_exists" => v.is_string(),
        "query_int" => v.as_object().is_some_and(|o| {
            o.len() == 2
                && o.get("sql_b64").is_some_and(Value::is_string)
                && o.get("equals").is_some_and(Value::is_i64)
        }),
        "bookkeeping_rows" => v.as_array().is_some_and(|rows| {
            rows.iter().all(|r| {
                r.as_array()
                    .is_some_and(|c| c.len() == 3 && c.iter().all(Value::is_string))
            })
        }),
        "database_absent" | "foreign_keys_on_next_connection" => v == &Value::Bool(true),
        _ => false,
    };
    if ok {
        Ok(())
    } else {
        Err(format!("bad value for assertion {field}: {v}"))
    }
}

/// Loads every scenario file; `Ok(None)` for one that does not run on
/// this platform.
fn load(path: &Path) -> Result<Option<Scenario>, String> {
    let text = fs::read(path).map_err(|e| format!("read: {e}"))?;
    let v: Value = serde_json::from_slice(&text).map_err(|e| format!("parse: {e}"))?;
    let m = v.as_object().ok_or("not an object")?;
    only_fields(m, &["id", "description", "platform", "dsn", "dir", "steps"])?;
    let id = str_field(m, "id")?.to_owned();
    if !valid_id(&id) {
        return Err(format!("bad id {id:?}"));
    }
    if path.file_stem().and_then(|s| s.to_str()) != Some(id.as_str()) {
        return Err(format!("id {id:?} does not match the file name"));
    }
    if !platform_runs(m.get("platform"))? {
        eprintln!("SKIP scenario/{id} (platform {})", m["platform"]);
        return Ok(None);
    }
    let opt = |k: &str, d: &str| -> Result<String, String> {
        match m.get(k) {
            None => Ok(d.to_owned()),
            Some(Value::String(s)) => Ok(s.clone()),
            Some(other) => Err(format!("bad {k} {other}")),
        }
    };
    let steps = m
        .get("steps")
        .and_then(Value::as_array)
        .filter(|s| !s.is_empty())
        .ok_or("steps must be a non-empty array")?
        .iter()
        .enumerate()
        .map(|(i, s)| parse_step(s).map_err(|e| format!("step {i}: {e}")))
        .collect::<Result<Vec<_>, _>>()?;
    Ok(Some(Scenario {
        id,
        dsn: opt("dsn", DEFAULT_DSN)?,
        dir: opt("dir", DEFAULT_DIR)?,
        steps,
    }))
}

pub(crate) fn run(
    engine: &dyn Engine,
    corpus_dir: &Path,
    sel: Option<&str>,
) -> Result<Vec<CaseResult>, EngineError> {
    let dir = corpus_dir.join("scenarios");
    let entries = fs::read_dir(&dir).map_err(|e| corpus_error(&dir, &e.to_string()))?;
    let mut files = BTreeSet::new();
    for e in entries {
        let e = e.map_err(|e| corpus_error(&dir, &e.to_string()))?;
        let p = e.path();
        if p.extension().is_some_and(|x| x == "json") {
            files.insert(p);
        } else {
            return Err(corpus_error(&p, "not a scenario file (*.json)"));
        }
    }
    let mut scenarios = Vec::new();
    for f in &files {
        if let Some(s) = load(f).map_err(|e| corpus_error(f, &e))? {
            scenarios.push(s);
        }
    }
    let mut out = Vec::new();
    for s in scenarios {
        if sel.is_some_and(|f| !s.id.contains(f)) {
            continue;
        }
        out.push(run_case(engine, &s)?);
    }
    Ok(out)
}

// ---------------------------------------------------------------------
// One scenario.

struct Case<'a> {
    engine: &'a dyn Engine,
    root: PathBuf,
    roots: Vec<String>,
    dsn: String,
    dir: String,
    db: Result<Dsn, String>,
    results: Vec<Value>,
    failures: Vec<String>,
    internal: bool,
}

fn run_case(engine: &dyn Engine, s: &Scenario) -> Result<CaseResult, EngineError> {
    let tmp = temp_root("peng-case-")?;
    let root = tmp.path().to_path_buf();
    let mut c = Case {
        engine,
        roots: root_spellings(&root),
        db: parse_dsn(&s.dsn, &root),
        root,
        dsn: s.dsn.clone(),
        dir: s.dir.clone(),
        results: Vec::new(),
        failures: Vec::new(),
        internal: false,
    };
    let checks = s
        .steps
        .iter()
        .filter(|st| {
            matches!(
                st,
                Step::Engine { .. }
                    | Step::Adopt { .. }
                    | Step::ConcurrentUp { .. }
                    | Step::Assert { .. }
            )
        })
        .count();
    if checks == 0 {
        c.failures
            .push("scenario has no engine step and no assertion".into());
    }
    let mut holder: Option<Holder> = None;
    for (i, step) in s.steps.iter().enumerate() {
        let r = c.step(step, &mut holder);
        if matches!(
            step,
            Step::Engine { .. } | Step::Adopt { .. } | Step::ConcurrentUp { .. }
        ) && let Some(h) = holder.take()
        {
            h.finish();
        }
        match r {
            Ok(()) => {}
            Err(StepError::Engine(e)) => {
                return Err(EngineError(format!("scenario/{} step {i}: {e}", s.id)));
            }
            Err(StepError::Runner(e)) => {
                c.failures.push(format!("step {i}: {e} (scenario stopped)"));
                break;
            }
        }
    }
    if let Some(h) = holder.take() {
        h.finish();
    }
    let outcome = if c.internal {
        "internal"
    } else if c.failures.is_empty() {
        "ok"
    } else {
        "mismatch"
    };
    Ok(CaseResult {
        kind: "scenario".into(),
        id: s.id.clone(),
        outcome: outcome.into(),
        hash: canonical::digest(&Value::Array(c.results)),
        detail: c.failures.join("; "),
    })
}

enum StepError {
    /// The engine could not be driven: the whole run fails.
    Engine(EngineError),
    /// A runner-side step failed: the scenario stops as `mismatch`.
    Runner(String),
}

impl From<EngineError> for StepError {
    fn from(e: EngineError) -> Self {
        StepError::Engine(e)
    }
}

impl Case<'_> {
    fn step(&mut self, step: &Step, holder: &mut Option<Holder>) -> Result<(), StepError> {
        match step {
            Step::File(op) => apply_file_op(&self.root, op).map_err(StepError::Runner),
            Step::ExecSql(sql) => self.exec_sql(sql).map_err(StepError::Runner),
            Step::Engine {
                op,
                out_of_order,
                flags,
                expect,
            } => self.engine_step(op, out_of_order.as_deref(), flags, expect),
            Step::Adopt { flags, expect } => self.adopt_step(flags, expect),
            Step::ConcurrentUp { n, total } => self.concurrent_up(*n, *total),
            Step::HoldLock(ms) => {
                if let Some(h) = holder.take() {
                    h.finish();
                }
                let db = self.db.as_ref().map_err(|e| StepError::Runner(e.clone()))?;
                *holder = Some(Holder::start(&db.path, *ms).map_err(StepError::Runner)?);
                Ok(())
            }
            Step::Assert { field, value } => {
                let r = self.assertion(field, value);
                let pass = r.is_ok();
                if let Err(e) = r {
                    self.failures.push(format!("assert {field}: {e}"));
                }
                self.results.push(json!({"assert": field, "pass": pass}));
                Ok(())
            }
        }
    }

    fn args(&self, op: &str, out_of_order: Option<&str>) -> Vec<String> {
        let mut a = vec![
            op.to_owned(),
            "--dsn".into(),
            self.dsn.clone(),
            "--dir".into(),
            self.dir.clone(),
            "--base-dir".into(),
            self.root.to_string_lossy().into_owned(),
        ];
        if let Some(o) = out_of_order {
            a.push("--out-of-order".into());
            a.push(o.to_owned());
        }
        a
    }

    fn engine_step(
        &mut self,
        op: &str,
        out_of_order: Option<&str>,
        flags: &[String],
        expect: &Map<String, Value>,
    ) -> Result<(), StepError> {
        let mut args = self.args(op, out_of_order);
        args.extend_from_slice(flags);
        let res = self.engine.command(&args, &self.root)?;
        self.internal |= is_internal(&res.json);
        if let Err(e) = check_envelope(&res.json, op) {
            self.failures.push(format!("{op}: {e}"));
        }
        let projected = project(&res.json, &self.roots);
        if let Err(e) = check_expect(expect, &res, &projected) {
            self.failures.push(format!("{op}: {e}"));
        }
        self.results.push(projected);
        Ok(())
    }

    /// An `adopt` step: [`Case::engine_step`] with the adopt flags.
    fn adopt_step(
        &mut self,
        flags: &[String],
        expect: &Map<String, Value>,
    ) -> Result<(), StepError> {
        self.engine_step("adopt", None, flags, expect)
    }

    fn concurrent_up(&mut self, n: usize, total: u64) -> Result<(), StepError> {
        let args = self.args("up", None);
        let barrier = Barrier::new(n);
        let engine = self.engine;
        let root = &self.root;
        let outcomes: Vec<Result<CommandResult, EngineError>> = thread::scope(|s| {
            let handles: Vec<_> = (0..n)
                .map(|_| {
                    s.spawn(|| {
                        barrier.wait();
                        engine.command(&args, root)
                    })
                })
                .collect();
            handles
                .into_iter()
                .map(|h| {
                    h.join().unwrap_or_else(|_| {
                        Err(EngineError("concurrent_up thread panicked".into()))
                    })
                })
                .collect()
        });
        let mut sum = 0u64;
        let mut problems = Vec::new();
        for (i, o) in outcomes.into_iter().enumerate() {
            let res = o?;
            self.internal |= is_internal(&res.json);
            if let Err(e) = check_envelope(&res.json, "up") {
                problems.push(format!("process {i}: {e}"));
            }
            if res.exit != 0 {
                problems.push(format!("process {i} exited {}: {}", res.exit, res.json));
            }
            match res.json.get("applied").and_then(Value::as_array) {
                Some(a) => sum += a.len() as u64,
                None => problems.push(format!("process {i}: no applied array")),
            }
        }
        if sum != total {
            problems.push(format!("{sum} migrations applied in total, want {total}"));
        }
        let pass = problems.is_empty();
        if !pass {
            self.failures
                .push(format!("concurrent_up: {}", problems.join("; ")));
        }
        self.results
            .push(json!({"assert": "concurrent_up", "pass": pass}));
        Ok(())
    }

    fn exec_sql(&self, sql: &str) -> Result<(), String> {
        let db = self.db.as_ref().map_err(Clone::clone)?;
        let conn = Connection::open_with_flags(
            &db.path,
            OpenFlags::SQLITE_OPEN_READ_WRITE
                | OpenFlags::SQLITE_OPEN_CREATE
                | OpenFlags::SQLITE_OPEN_NO_MUTEX,
        )
        .map_err(|e| format!("exec_sql: open {}: {e}", db.path.display()))?;
        conn.busy_timeout(Duration::from_secs(5))
            .and_then(|()| conn.execute_batch("PRAGMA foreign_keys = ON"))
            .and_then(|()| conn.execute_batch(sql))
            .map_err(|e| format!("exec_sql: {e}"))
    }

    /// Opens the database without creating it; `Ok(None)` when the file
    /// does not exist.
    fn open_existing(&self) -> Result<Option<Connection>, String> {
        let db = self.db.as_ref().map_err(Clone::clone)?;
        if !stat_exists(&db.path)? {
            return Ok(None);
        }
        let conn = Connection::open_with_flags(
            &db.path,
            OpenFlags::SQLITE_OPEN_READ_WRITE | OpenFlags::SQLITE_OPEN_NO_MUTEX,
        )
        .map_err(|e| format!("open {}: {e}", db.path.display()))?;
        conn.busy_timeout(Duration::from_secs(5))
            .map_err(|e| e.to_string())?;
        Ok(Some(conn))
    }

    fn must_open(&self) -> Result<Connection, String> {
        self.open_existing()?
            .ok_or_else(|| "the database file does not exist".to_owned())
    }

    /// `Ok(())` when the assertion passes, else why not.
    fn assertion(&self, field: &str, v: &Value) -> Result<(), String> {
        let s = || v.as_str().unwrap_or_default();
        match field {
            "table_exists" | "table_absent" => {
                let want = field == "table_exists";
                let exists = match self.open_existing()? {
                    None => false,
                    Some(conn) => {
                        conn.execute_batch("PRAGMA foreign_keys = ON")
                            .map_err(|e| e.to_string())?;
                        let n: i64 = conn
                            .query_row(
                                "SELECT count(*) FROM main.sqlite_schema WHERE type = 'table' AND name = ?1",
                                [s()],
                                |r| r.get(0),
                            )
                            .map_err(|e| e.to_string())?;
                        n > 0
                    }
                };
                if exists == want {
                    Ok(())
                } else if want {
                    Err(format!("table {:?} does not exist", s()))
                } else {
                    Err(format!("table {:?} exists", s()))
                }
            }
            "query_int" => {
                let sql = b64decode(v["sql_b64"].as_str().unwrap_or_default())?;
                let sql = String::from_utf8(sql).map_err(|_| "SQL is not UTF-8")?;
                let want = v["equals"].as_i64().unwrap_or_default();
                let conn = self.must_open()?;
                conn.execute_batch("PRAGMA foreign_keys = ON")
                    .map_err(|e| e.to_string())?;
                let got = query_single_int(&conn, &sql)?;
                if got == want {
                    Ok(())
                } else {
                    Err(format!("query returned {got}, want {want}"))
                }
            }
            "bookkeeping_rows" => {
                let conn = self.must_open()?;
                let rows = bookkeeping_rows(&conn)?;
                let got = Value::from(
                    rows.into_iter()
                        .map(|r| Value::from(r.to_vec()))
                        .collect::<Vec<_>>(),
                );
                if &got == v {
                    Ok(())
                } else {
                    Err(format!("rows {got}, want {v}"))
                }
            }
            "database_absent" => {
                let db = self.db.as_ref().map_err(Clone::clone)?;
                if stat_exists(&db.path)? {
                    Err(format!("{} exists", db.path.display()))
                } else {
                    Ok(())
                }
            }
            "file_exists" => {
                let p = rel_path(s())?;
                if self.root.join(&p).exists() {
                    Ok(())
                } else {
                    Err(format!("{p} does not exist"))
                }
            }
            "foreign_keys_on_next_connection" => {
                let db = self.db.as_ref().map_err(Clone::clone)?;
                let conn = self.must_open()?;
                for p in db.pragmas() {
                    conn.execute_batch(&format!("PRAGMA {p}"))
                        .map_err(|e| format!("PRAGMA {p}: {e}"))?;
                }
                let on: i64 = conn
                    .query_row("PRAGMA foreign_keys", [], |r| r.get(0))
                    .map_err(|e| e.to_string())?;
                if on == 1 {
                    Ok(())
                } else {
                    Err(format!("PRAGMA foreign_keys = {on}"))
                }
            }
            other => Err(format!("unknown assertion {other}")),
        }
    }
}

/// Whether `path` exists, following symlinks like Go's `os.Stat`. A stat
/// failing with not-exist or not-a-directory means absent; any other
/// failure is an error, not an answer.
fn stat_exists(path: &Path) -> Result<bool, String> {
    match fs::metadata(path) {
        Ok(_) => Ok(true),
        Err(e) if is_absent(&e) => Ok(false),
        Err(e) => Err(format!("stat {}: {e}", path.display())),
    }
}

fn is_absent(e: &std::io::Error) -> bool {
    matches!(
        e.kind(),
        std::io::ErrorKind::NotFound | std::io::ErrorKind::NotADirectory
    )
}

/// The single integer `sql` returns: one row, one column, an INTEGER.
fn query_single_int(conn: &Connection, sql: &str) -> Result<i64, String> {
    let mut stmt = conn.prepare(sql).map_err(|e| e.to_string())?;
    if stmt.column_count() != 1 {
        return Err(format!("query has {} columns, want 1", stmt.column_count()));
    }
    let mut rows = stmt.query([]).map_err(|e| e.to_string())?;
    let row = rows
        .next()
        .map_err(|e| e.to_string())?
        .ok_or("query returned no row")?;
    let got = match row.get_ref(0).map_err(|e| e.to_string())? {
        ValueRef::Integer(i) => i,
        other => return Err(format!("query returned {other:?}, not an integer")),
    };
    if rows.next().map_err(|e| e.to_string())?.is_some() {
        return Err("query returned more than one row".into());
    }
    Ok(got)
}

fn bookkeeping_rows(conn: &Connection) -> Result<Vec<[String; 3]>, String> {
    let mut stmt = conn
        .prepare("SELECT version, name, checksum FROM main.peng_migrations ORDER BY version")
        .map_err(|e| e.to_string())?;
    let mut rows = stmt.query([]).map_err(|e| e.to_string())?;
    let mut out = Vec::new();
    while let Some(r) = rows.next().map_err(|e| e.to_string())? {
        let mut row: [String; 3] = Default::default();
        for (i, cell) in row.iter_mut().enumerate() {
            *cell = match r.get_ref(i).map_err(|e| e.to_string())? {
                ValueRef::Text(t) => {
                    String::from_utf8(t.to_vec()).map_err(|_| format!("column {i} is not UTF-8"))?
                }
                other => return Err(format!("column {i} is {other:?}, not TEXT")),
            };
        }
        out.push(row);
    }
    Ok(out)
}

/// `schema` 1 and `command` equal to `op` (corpus/README.md, "Runner
/// rules").
fn check_envelope(json: &Value, op: &str) -> Result<(), String> {
    if json.get("schema") != Some(&Value::from(1)) {
        return Err(format!(
            "envelope schema is {}, want 1",
            json.get("schema")
                .map_or("missing".into(), Value::to_string)
        ));
    }
    if json.get("command").and_then(Value::as_str) != Some(op) {
        return Err(format!(
            "envelope command is {}, want {op:?}",
            json.get("command")
                .map_or("missing".into(), Value::to_string)
        ));
    }
    if !json.get("ok").is_some_and(Value::is_boolean) {
        return Err("envelope has no boolean ok".into());
    }
    Ok(())
}

/// Matches an engine step's `expect` (with its optional `exit`).
fn check_expect(
    expect: &Map<String, Value>,
    res: &CommandResult,
    projected: &Value,
) -> Result<(), String> {
    let mut e = expect.clone();
    let exit = e.remove("exit");
    let Some(ok) = e.get("ok") else {
        return Err("expect has no \"ok\" (a case cannot pass without expectations)".into());
    };
    let want_exit = match exit {
        Some(x) => x
            .as_i64()
            .ok_or_else(|| format!("expect.exit {x} is not an integer"))?,
        None if ok == &Value::Bool(true) => 0,
        None => 1,
    };
    crate::subset_match(
        &crate::project::project_expect(&Value::Object(e)),
        projected,
    )?;
    if i64::from(res.exit) != want_exit {
        return Err(format!("exit status {}, want {want_exit}", res.exit));
    }
    Ok(())
}

// ---------------------------------------------------------------------
// DSNs and the lock.

/// The runner's own reading of a scenario DSN: the database path and the
/// `_pragma` values a normalized DSN would carry.
#[derive(Debug, Clone, PartialEq, Eq)]
pub(crate) struct Dsn {
    pub(crate) path: PathBuf,
    pragmas: Vec<String>,
}

impl Dsn {
    /// The pragmas a fresh connection with the normalized DSN applies:
    /// `busy_timeout` first, `foreign_keys(1)` added when absent
    /// (contract 5.9).
    pub(crate) fn pragmas(&self) -> Vec<String> {
        let has = |p: &str| self.pragmas.iter().any(|v| v.to_lowercase().starts_with(p));
        let mut out = Vec::new();
        if !has("busy_timeout") {
            out.push("busy_timeout(5000)".to_owned());
        }
        let (busy, rest): (Vec<&String>, Vec<&String>) = self
            .pragmas
            .iter()
            .partition(|v| v.to_lowercase().starts_with("busy_timeout"));
        out.extend(busy.into_iter().cloned());
        out.extend(rest.into_iter().cloned());
        if !has("foreign_keys") {
            out.push("foreign_keys(1)".to_owned());
        }
        out
    }
}

fn percent_decode(s: &str, plus_is_space: bool) -> Result<String, String> {
    let b = s.as_bytes();
    let mut out = Vec::with_capacity(b.len());
    let mut i = 0;
    while i < b.len() {
        match b[i] {
            b'%' => {
                let hex = b
                    .get(i + 1..i + 3)
                    .and_then(|h| std::str::from_utf8(h).ok())
                    .and_then(|h| u8::from_str_radix(h, 16).ok())
                    .ok_or_else(|| format!("bad percent escape in {s:?}"))?;
                out.push(hex);
                i += 3;
            }
            b'+' if plus_is_space => {
                out.push(b' ');
                i += 1;
            }
            c => {
                out.push(c);
                i += 1;
            }
        }
    }
    String::from_utf8(out).map_err(|_| format!("{s:?} decodes to invalid UTF-8"))
}

/// Takes a scenario DSN apart (contract 5.9, enough for the corpus's
/// file-backed DSNs): scheme, path relative to `root`, `_pragma` values.
pub(crate) fn parse_dsn(dsn: &str, root: &Path) -> Result<Dsn, String> {
    let s = dsn.trim();
    let (mut p, params) = s.split_once('?').unwrap_or((s, ""));
    let mut is_file = false;
    for scheme in [
        "sqlite3://",
        "sqlite://",
        "sqlite3:",
        "sqlite:",
        "file://",
        "file:",
    ] {
        if p.len() >= scheme.len() && p[..scheme.len()].eq_ignore_ascii_case(scheme) {
            p = &p[scheme.len()..];
            is_file = scheme.starts_with("file");
            break;
        }
    }
    let p = if is_file {
        percent_decode(p, false)?
    } else {
        p.to_owned()
    };
    if p.is_empty() || p.starts_with(":memory:") {
        return Err(format!("DSN {dsn:?} names no database file"));
    }
    let mut pragmas = Vec::new();
    for kv in params.split('&').filter(|kv| !kv.is_empty()) {
        let (k, v) = kv.split_once('=').unwrap_or((kv, ""));
        let k = percent_decode(k, true)?;
        let v = percent_decode(v, true)?;
        if k == "_pragma" {
            pragmas.push(v);
        } else if (k == "mode" && v == "memory") || (k == "vfs" && v == "memdb") {
            return Err(format!("DSN {dsn:?} is in-memory"));
        }
    }
    let path = Path::new(&p);
    let path = if path.is_absolute() {
        clean(path)
    } else {
        clean(&root.join(path))
    };
    Ok(Dsn { path, pragmas })
}

/// Lexical cleaning (Go `filepath.Clean` on absolute paths).
fn clean(p: &Path) -> PathBuf {
    let mut out = PathBuf::new();
    for c in p.components() {
        match c {
            Component::CurDir => {}
            Component::ParentDir => {
                out.pop();
            }
            other => out.push(other),
        }
    }
    out
}

/// The sidecar the engine locks for the database at `db` (contract 5.8):
/// symlinks resolved in the whole path, a dangling symlink chain followed
/// by hand, else the directory resolved, else the path unchanged.
pub(crate) fn lock_path(db: &Path) -> PathBuf {
    let mut p = clean(db);
    let mut resolved = None;
    for _ in 0..40 {
        if let Ok(real) = fs::canonicalize(&p) {
            resolved = Some(real);
            break;
        }
        match fs::symlink_metadata(&p) {
            Ok(m) if m.file_type().is_symlink() => {}
            _ => break,
        }
        let Ok(target) = fs::read_link(&p) else { break };
        p = if target.is_absolute() {
            clean(&target)
        } else {
            clean(&p.parent().unwrap_or(Path::new("/")).join(target))
        };
    }
    let resolved =
        resolved.unwrap_or_else(|| match (p.parent().map(fs::canonicalize), p.file_name()) {
            (Some(Ok(dir)), Some(name)) => dir.join(name),
            _ => p.clone(),
        });
    let mut s = resolved.into_os_string();
    s.push(".peng-lock");
    PathBuf::from(s)
}

/// A thread holding the engine's lock for a while (`hold_lock`).
pub(crate) struct Holder {
    handle: thread::JoinHandle<()>,
}

impl Holder {
    /// Takes the lock for the database at `db` and holds it for `ms`
    /// milliseconds from now; returns once the lock is held.
    pub(crate) fn start(db: &Path, ms: u64) -> Result<Holder, String> {
        let path = lock_path(db);
        if let Some(dir) = path.parent() {
            create_dirs(dir).map_err(|e| format!("hold_lock: create {}: {e}", dir.display()))?;
        }
        let file = open_lock_file(&path)
            .map_err(|e| format!("hold_lock: open {}: {e}", path.display()))?;
        let (tx, rx) = mpsc::channel();
        let handle = thread::spawn(move || {
            let limit = Instant::now() + LOCK_ACQUIRE_LIMIT;
            loop {
                match file.try_lock() {
                    Ok(()) => break,
                    Err(fs::TryLockError::WouldBlock) if Instant::now() < limit => {
                        thread::sleep(Duration::from_millis(10));
                    }
                    Err(e) => {
                        let _ = tx.send(Err(e.to_string()));
                        return;
                    }
                }
            }
            let _ = tx.send(Ok(()));
            thread::sleep(Duration::from_millis(ms));
            let _ = file.unlock();
        });
        match rx.recv() {
            Ok(Ok(())) => Ok(Holder { handle }),
            Ok(Err(e)) => Err(format!("hold_lock: lock {}: {e}", path.display())),
            Err(_) => Err("hold_lock: holder thread died".into()),
        }
    }

    /// Waits until the lock is released.
    pub(crate) fn finish(self) {
        let _ = self.handle.join();
    }
}

#[cfg(unix)]
fn create_dirs(dir: &Path) -> std::io::Result<()> {
    use std::os::unix::fs::DirBuilderExt;
    fs::DirBuilder::new()
        .recursive(true)
        .mode(0o755)
        .create(dir)
}

#[cfg(not(unix))]
fn create_dirs(dir: &Path) -> std::io::Result<()> {
    fs::create_dir_all(dir)
}

fn open_lock_file(path: &Path) -> std::io::Result<fs::File> {
    let mut o = fs::OpenOptions::new();
    o.read(true).write(true).create(true).truncate(false);
    #[cfg(unix)]
    {
        use std::os::unix::fs::OpenOptionsExt;
        o.mode(0o600);
    }
    o.open(path)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn base64_is_strict() {
        assert_eq!(b64decode("").unwrap(), b"");
        assert_eq!(b64decode("Zg==").unwrap(), b"f");
        assert_eq!(b64decode("Zm8=").unwrap(), b"fo");
        assert_eq!(b64decode("Zm9v").unwrap(), b"foo");
        assert_eq!(b64decode("LS0geApDT01NSVQ7").unwrap(), b"-- x\nCOMMIT;");
        assert_eq!(b64decode("/+8=").unwrap(), [0xff, 0xef]);
        for bad in ["Zg", "Zg=", "Z===", "Zh==", "Zg==Zg==", "Zm9v!", "Zm 9"] {
            assert!(b64decode(bad).is_err(), "{bad}");
        }
    }

    #[test]
    fn ids() {
        for ok in ["a", "0", "commit-after-comment", "x_1.2"] {
            assert!(valid_id(ok), "{ok}");
        }
        for bad in ["", "-a", "A", "a b", "a/b", "_a"] {
            assert!(!valid_id(bad), "{bad}");
        }
    }

    #[test]
    fn dsn_paths() {
        let root = Path::new("/r/case");
        let d = parse_dsn("sqlite:db/app.db", root).unwrap();
        assert_eq!(d.path, Path::new("/r/case/db/app.db"));
        assert_eq!(d.pragmas(), ["busy_timeout(5000)", "foreign_keys(1)"]);
        let d = parse_dsn(
            " SQLITE3://./x/../app.db?_pragma=foreign_keys(0)&_pragma=busy_timeout%281%29 ",
            root,
        )
        .unwrap();
        assert_eq!(d.path, Path::new("/r/case/app.db"));
        assert_eq!(d.pragmas(), ["busy_timeout(1)", "foreign_keys(0)"]);
        let d = parse_dsn("file:/abs/a%20b.db?mode=rwc", root).unwrap();
        assert_eq!(d.path, Path::new("/abs/a b.db"));
        assert!(parse_dsn("sqlite::memory:", root).is_err());
        assert!(parse_dsn("file:x.db?mode=memory", root).is_err());
        assert!(parse_dsn("sqlite:", root).is_err());
    }

    #[test]
    fn adopt_steps_carry_their_flags() {
        let flags = |v: Value| match parse_step(&v).unwrap() {
            Step::Adopt { flags, .. } => flags,
            other => panic!("{other:?}"),
        };
        assert_eq!(
            flags(json!({"op": "adopt", "from_user_version": true, "expect": {"ok": true}})),
            ["--from-user-version"]
        );
        assert_eq!(
            flags(json!({"op": "adopt", "through": "0003", "expect": {"ok": true}})),
            ["--through", "0003"]
        );
        assert!(flags(json!({"op": "adopt", "expect": {"ok": false}})).is_empty());
        for bad in [
            json!({"op": "adopt", "from_user_version": false, "expect": {}}),
            json!({"op": "adopt", "through": 3, "expect": {}}),
            json!({"op": "adopt", "out_of_order": "warn", "expect": {}}),
            json!({"op": "adopt", "through": "1"}),
        ] {
            assert!(parse_step(&bad).is_err(), "{bad}");
        }
    }

    #[test]
    fn expect_rules() {
        let res = |exit: i32, json: Value| CommandResult {
            exit,
            json,
            stderr: String::new(),
        };
        let obj = |v: Value| v.as_object().unwrap().clone();
        let ok = json!({"ok": true, "applied": []});
        let bad = json!({"ok": false, "applied": []});
        assert!(check_expect(&obj(json!({"ok": true})), &res(0, ok.clone()), &ok).is_ok());
        assert!(check_expect(&obj(json!({"ok": true})), &res(1, ok.clone()), &ok).is_err());
        assert!(check_expect(&obj(json!({"ok": false})), &res(1, bad.clone()), &bad).is_ok());
        assert!(check_expect(&obj(json!({"ok": false})), &res(0, bad.clone()), &bad).is_err());
        assert!(
            check_expect(
                &obj(json!({"ok": false, "exit": 2})),
                &res(2, bad.clone()),
                &bad
            )
            .is_ok()
        );
        assert!(check_expect(&obj(json!({})), &res(0, ok.clone()), &ok).is_err());
        assert!(check_expect(&obj(json!({"applied": []})), &res(0, ok.clone()), &ok).is_err());
    }

    #[test]
    fn envelope_rules() {
        assert!(check_envelope(&json!({"schema": 1, "command": "up", "ok": true}), "up").is_ok());
        assert!(check_envelope(&json!({"schema": 2, "command": "up", "ok": true}), "up").is_err());
        assert!(
            check_envelope(&json!({"schema": 1, "command": "down", "ok": true}), "up").is_err()
        );
        assert!(check_envelope(&json!({"schema": 1, "command": "up"}), "up").is_err());
    }

    #[test]
    fn steps_reject_unknown_fields_and_bad_values() {
        assert!(parse_step(&json!({"op": "up", "expect": {"ok": true}})).is_ok());
        assert!(parse_step(&json!({"op": "up", "expct": {"ok": true}})).is_err());
        assert!(
            parse_step(&json!({"op": "status", "expect": {"ok": true}, "out_of_order": "warn"}))
                .is_err()
        );
        assert!(
            parse_step(&json!({"op": "assert", "table_exists": "t", "table_absent": "u"})).is_err()
        );
        assert!(parse_step(&json!({"op": "assert", "table_exist": "t"})).is_err());
        assert!(parse_step(&json!({"op": "assert", "database_absent": false})).is_err());
        assert!(parse_step(&json!({"op": "write", "path": "../x", "body_b64": ""})).is_err());
        assert!(parse_step(&json!({"op": "write", "path": "/x", "body_b64": ""})).is_err());
        assert!(
            parse_step(&json!({"op": "concurrent_up", "n": 1, "expect_total_applied": 1})).is_err()
        );
        assert!(parse_step(&json!({"op": "sleep"})).is_err());
    }

    #[test]
    fn lock_path_follows_symlinks() {
        let tmp = tempfile::tempdir().unwrap();
        let real = fs::canonicalize(tmp.path()).unwrap();
        fs::create_dir(real.join("data")).unwrap();
        symlink(real.join("data").to_str().unwrap(), &real.join("link")).unwrap();
        // The file does not exist: the directory is resolved.
        assert_eq!(
            lock_path(&tmp.path().join("link").join("app.db")),
            real.join("data").join("app.db.peng-lock")
        );
        // A dangling symlink chain is followed by hand.
        symlink(
            Path::new("data").join("real.db").to_str().unwrap(),
            &real.join("a.db"),
        )
        .unwrap();
        symlink("a.db", &real.join("b.db")).unwrap();
        assert_eq!(
            lock_path(&tmp.path().join("b.db")),
            real.join("data").join("real.db.peng-lock")
        );
        // An existing file through a symlink resolves fully.
        fs::write(real.join("data").join("real.db"), b"").unwrap();
        assert_eq!(
            lock_path(&tmp.path().join("link").join("..").join("b.db")),
            real.join("data").join("real.db.peng-lock")
        );
        // Nothing resolvable: unchanged.
        assert_eq!(
            lock_path(Path::new("/no/such/dir/app.db")),
            Path::new("/no/such/dir/app.db.peng-lock")
        );
    }

    #[test]
    fn holder_excludes_and_releases() {
        let tmp = tempfile::tempdir().unwrap();
        let db = tmp.path().join("db").join("app.db");
        let start = Instant::now();
        let h = Holder::start(&db, 300).unwrap();
        let lock = lock_path(&db);
        let f = open_lock_file(&lock).unwrap();
        assert!(matches!(f.try_lock(), Err(fs::TryLockError::WouldBlock)));
        h.finish();
        assert!(start.elapsed() >= Duration::from_millis(300));
        f.try_lock().unwrap();
    }

    #[test]
    fn write_and_symlink_create_parents() {
        let tmp = tempfile::tempdir().unwrap();
        let root = tmp.path();
        let w = json!({"op": "write", "path": "a/src/x.sql", "body_b64": "eAo="});
        let l = json!({"op": "symlink", "path": "a/m/1_x.up.sql", "target": "../src/x.sql"});
        for st in [&w, &l] {
            let op = parse_file_op(st["op"].as_str().unwrap(), st.as_object().unwrap()).unwrap();
            apply_file_op(root, &op).unwrap();
        }
        assert_eq!(fs::read(root.join("a/m/1_x.up.sql")).unwrap(), b"x\n");
    }

    #[test]
    fn absent_means_not_exist_or_not_a_directory() {
        let tmp = tempfile::tempdir().unwrap();
        let file = tmp.path().join("f");
        fs::write(&file, "x").unwrap();
        assert_eq!(stat_exists(&file), Ok(true));
        assert_eq!(stat_exists(tmp.path()), Ok(true));
        assert_eq!(stat_exists(&tmp.path().join("missing")), Ok(false));
        assert_eq!(stat_exists(&file.join("under-a-file")), Ok(false));
    }
}
