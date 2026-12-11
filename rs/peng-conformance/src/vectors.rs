//! Vector runner (corpus/README.md, "Vector files" and "Runner rules").
//!
//! Each kind's cases go to one `vectors --stdio` process whose working
//! directory is a fresh temporary directory, the vector root, where every
//! case's `setup` steps were performed first.

use std::collections::{BTreeMap, BTreeSet};
use std::fs;
use std::path::{Path, PathBuf};

use serde_json::{Map, Value};

use crate::scenarios::{
    FileOp, apply_file_op, corpus_error, is_internal, parse_file_op, platform_runs, root_spellings,
    temp_root, valid_id,
};
use crate::{CaseResult, Engine, EngineError, canonical, project, subset_match};

/// The vector kinds of contract section 7.
pub(crate) const KINDS: [&str; 9] = [
    "filename",
    "checksum",
    "applied_at",
    "empty",
    "validator",
    "directive",
    "dsn",
    "fk_encode",
    "collect",
];

struct VectorCase {
    id: String,
    request: Map<String, Value>,
    expect: Value,
    setup: Vec<FileOp>,
}

pub(crate) fn run(
    engine: &dyn Engine,
    corpus_dir: &Path,
    sel: &[&str],
) -> Result<Vec<CaseResult>, EngineError> {
    let base = corpus_dir.join("vectors");
    for k in sel {
        if !KINDS.contains(k) {
            return Err(corpus_error(&base, &format!("unknown vector kind {k:?}")));
        }
    }
    let mut kinds = BTreeMap::new();
    let entries = fs::read_dir(&base).map_err(|e| corpus_error(&base, &e.to_string()))?;
    for e in entries {
        let e = e.map_err(|e| corpus_error(&base, &e.to_string()))?;
        let name = e.file_name().to_string_lossy().into_owned();
        if !KINDS.contains(&name.as_str()) || !e.path().is_dir() {
            return Err(corpus_error(&e.path(), "not a vector kind directory"));
        }
        if sel.is_empty() || sel.contains(&name.as_str()) {
            kinds.insert(name, e.path());
        }
    }
    for k in sel {
        if !kinds.contains_key(*k) {
            return Err(corpus_error(&base.join(k), "no vector files for this kind"));
        }
    }
    let mut out = Vec::new();
    for (kind, dir) in &kinds {
        let cases = load_kind(kind, dir)?;
        out.extend(run_kind(engine, kind, &cases)?);
    }
    Ok(out)
}

fn load_kind(kind: &str, dir: &Path) -> Result<Vec<VectorCase>, EngineError> {
    let mut files = BTreeSet::<PathBuf>::new();
    for e in fs::read_dir(dir).map_err(|e| corpus_error(dir, &e.to_string()))? {
        let p = e.map_err(|e| corpus_error(dir, &e.to_string()))?.path();
        if p.extension().is_some_and(|x| x == "json") && p.is_file() {
            files.insert(p);
        } else {
            return Err(corpus_error(&p, "not a vector file (*.json)"));
        }
    }
    if files.is_empty() {
        return Err(corpus_error(dir, "no vector files"));
    }
    let mut ids = BTreeSet::new();
    let mut cases = Vec::new();
    for f in &files {
        for c in load_file(kind, f).map_err(|e| corpus_error(f, &e))? {
            if !ids.insert(c.id.clone()) {
                return Err(corpus_error(f, &format!("duplicate {kind} id {:?}", c.id)));
            }
            cases.push(c);
        }
    }
    Ok(cases)
}

fn load_file(kind: &str, path: &Path) -> Result<Vec<VectorCase>, String> {
    let text = fs::read(path).map_err(|e| format!("read: {e}"))?;
    let v: Value = serde_json::from_slice(&text).map_err(|e| format!("parse: {e}"))?;
    let m = v.as_object().ok_or("not an object")?;
    if let Some(k) = m.keys().find(|k| *k != "kind" && *k != "cases") {
        return Err(format!("unexpected field {k:?}"));
    }
    if m.get("kind").and_then(Value::as_str) != Some(kind) {
        return Err(format!(
            "kind is {}, want {kind:?}",
            m.get("kind").unwrap_or(&Value::Null)
        ));
    }
    let raw = m
        .get("cases")
        .and_then(Value::as_array)
        .filter(|c| !c.is_empty())
        .ok_or("cases must be a non-empty array")?;
    let mut out = Vec::new();
    for (i, c) in raw.iter().enumerate() {
        if let Some(case) = load_case(c).map_err(|e| format!("case {i}: {e}"))? {
            out.push(case);
        }
    }
    Ok(out)
}

fn load_case(c: &Value) -> Result<Option<VectorCase>, String> {
    let m = c.as_object().ok_or("not an object")?;
    for k in m.keys() {
        if ![
            "id",
            "description",
            "platform",
            "request",
            "expect",
            "setup",
        ]
        .contains(&k.as_str())
        {
            return Err(format!("unexpected field {k:?}"));
        }
    }
    let id = m.get("id").and_then(Value::as_str).ok_or("missing id")?;
    if !valid_id(id) {
        return Err(format!("bad id {id:?}"));
    }
    let request = m
        .get("request")
        .and_then(Value::as_object)
        .ok_or_else(|| format!("{id}: missing object field \"request\""))?
        .clone();
    if request.contains_key("kind") || request.contains_key("id") {
        return Err(format!(
            "{id}: request must not carry kind or id (the runner adds them)"
        ));
    }
    let expect = m
        .get("expect")
        .filter(|e| e.is_object())
        .ok_or_else(|| format!("{id}: missing object field \"expect\""))?
        .clone();
    let mut setup = Vec::new();
    if let Some(s) = m.get("setup") {
        for (i, step) in s
            .as_array()
            .ok_or_else(|| format!("{id}: setup is not an array"))?
            .iter()
            .enumerate()
        {
            let sm = step
                .as_object()
                .ok_or_else(|| format!("{id}: setup {i} is not an object"))?;
            let op = sm.get("op").and_then(Value::as_str).unwrap_or_default();
            if !["write", "mkdir", "symlink", "chmod"].contains(&op) {
                return Err(format!(
                    "{id}: setup {i}: op {op:?} is not allowed in setup"
                ));
            }
            setup.push(parse_file_op(op, sm).map_err(|e| format!("{id}: setup {i}: {e}"))?);
        }
    }
    if !platform_runs(m.get("platform")).map_err(|e| format!("{id}: {e}"))? {
        eprintln!("SKIP {id} (platform {})", m["platform"]);
        return Ok(None);
    }
    Ok(Some(VectorCase {
        id: id.to_owned(),
        request,
        expect,
        setup,
    }))
}

fn run_kind(
    engine: &dyn Engine,
    kind: &str,
    cases: &[VectorCase],
) -> Result<Vec<CaseResult>, EngineError> {
    if cases.is_empty() {
        return Ok(Vec::new());
    }
    let tmp = temp_root("peng-vectors-")?;
    let root = tmp.path();
    let roots = root_spellings(root);
    let mut setup_failures = BTreeMap::new();
    for c in cases {
        for op in &c.setup {
            if let Err(e) = apply_file_op(root, op) {
                setup_failures.insert(c.id.clone(), format!("setup: {e}"));
                break;
            }
        }
    }
    let requests: Vec<Value> = cases
        .iter()
        .map(|c| {
            let mut r = c.request.clone();
            r.insert("kind".into(), kind.into());
            r.insert("id".into(), c.id.clone().into());
            Value::Object(r)
        })
        .collect();
    let responses = engine
        .vectors(&requests, root)
        .map_err(|e| EngineError(format!("vectors/{kind}: {e}")))?;
    if responses.len() != requests.len() {
        return Err(EngineError(format!(
            "vectors/{kind}: engine {} returned {} responses for {} requests",
            engine.name(),
            responses.len(),
            requests.len()
        )));
    }
    let mut out = Vec::with_capacity(cases.len());
    for (c, resp) in cases.iter().zip(&responses) {
        let projected = project(resp, &roots);
        let mut detail = setup_failures.get(&c.id).cloned().unwrap_or_default();
        let matched = if c.expect.get("ok").is_none() {
            Err("expect has no \"ok\" (a case cannot pass without expectations)".to_owned())
        } else {
            subset_match(&crate::project::project_expect(&c.expect), &projected)
        };
        if let Err(e) = matched {
            if !detail.is_empty() {
                detail.push_str("; ");
            }
            detail.push_str(&format!("{e}; response {projected}"));
        }
        let outcome = if is_internal(resp) {
            "internal"
        } else if detail.is_empty() {
            "ok"
        } else {
            "mismatch"
        };
        out.push(CaseResult {
            kind: kind.to_owned(),
            id: c.id.clone(),
            outcome: outcome.into(),
            hash: canonical::digest(&Value::Array(vec![projected])),
            detail,
        });
    }
    Ok(out)
}
