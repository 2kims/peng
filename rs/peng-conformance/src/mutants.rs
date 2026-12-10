//! Output-level planted mutants: an [`Engine`] wrapper that perturbs a real
//! engine's results, so the runner can be proven to catch each defect
//! class before the Rust engine exists (plan 5.2). Engine-level mutants are
//! `peng-migrate` built with `--features faults` and `PENG_FAULT` set.

use std::path::Path;

use peng_core::Category;
use serde_json::Value;

use crate::{CommandResult, Engine, EngineError};

/// A perturbation of engine output.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum OutputMutant {
    /// `up` reports one fewer applied migration.
    DropLastApplied,
    /// Every failure exits 0.
    ExitZeroOnFailure,
    /// Error categories are replaced by `sql`.
    WrongCategory,
    /// Validator `line` is off by one.
    LineOffByOne,
    /// Exact messages lose their last character.
    TruncatedMessage,
    /// `status` reports nothing applied.
    StatusAllPending,
    /// Vector `checksum` responses are upper-case.
    ChecksumUppercase,
}

impl OutputMutant {
    /// Every output mutant.
    pub const ALL: [OutputMutant; 7] = [
        OutputMutant::DropLastApplied,
        OutputMutant::ExitZeroOnFailure,
        OutputMutant::WrongCategory,
        OutputMutant::LineOffByOne,
        OutputMutant::TruncatedMessage,
        OutputMutant::StatusAllPending,
        OutputMutant::ChecksumUppercase,
    ];
}

/// Wraps an engine and applies one [`OutputMutant`].
#[derive(Debug)]
pub struct MutantEngine<E> {
    pub inner: E,
    pub mutant: OutputMutant,
}

fn error_mut(v: &mut Value) -> Option<&mut serde_json::Map<String, Value>> {
    v.get_mut("error").and_then(Value::as_object_mut)
}

fn category(e: &serde_json::Map<String, Value>) -> Option<Category> {
    e.get("category")
        .and_then(Value::as_str)
        .and_then(Category::parse)
}

impl OutputMutant {
    /// Perturbs an error object (both commands and vectors).
    fn error(self, v: &mut Value, validator: bool) {
        let Some(e) = error_mut(v) else { return };
        match self {
            OutputMutant::WrongCategory => {
                e.insert("category".into(), "sql".into());
            }
            OutputMutant::LineOffByOne
                if validator || category(e) == Some(Category::Validation) =>
            {
                if let Some(l) = e.get("line").and_then(Value::as_i64) {
                    e.insert("line".into(), (l + 1).into());
                }
            }
            OutputMutant::TruncatedMessage
                if category(e).is_some_and(Category::message_is_exact) =>
            {
                if let Some(Value::String(m)) = e.get_mut("message") {
                    m.pop();
                }
            }
            _ => {}
        }
    }

    fn command(self, args: &[String], r: &mut CommandResult) {
        let cmd = args.first().map_or("", String::as_str);
        self.error(&mut r.json, false);
        match self {
            OutputMutant::DropLastApplied if cmd == "up" => {
                if let Some(Value::Array(a)) = r.json.get_mut("applied") {
                    a.pop();
                }
            }
            OutputMutant::ExitZeroOnFailure if r.exit != 0 => r.exit = 0,
            OutputMutant::StatusAllPending if cmd == "status" => {
                if let Some(Value::Array(ms)) = r.json.get_mut("migrations") {
                    for m in ms.iter_mut().filter_map(Value::as_object_mut) {
                        m.insert("applied".into(), false.into());
                        m.insert("applied_checksum".into(), "".into());
                        for k in ["applied_at", "duration_ms", "checksum_changed"] {
                            m.remove(k);
                        }
                    }
                }
            }
            _ => {}
        }
    }

    fn vector(self, req: &Value, resp: &mut Value) {
        let kind = req.get("kind").and_then(Value::as_str).unwrap_or_default();
        self.error(resp, kind == "validator");
        if self == OutputMutant::ChecksumUppercase
            && kind == "checksum"
            && let Some(Value::String(c)) = resp.get_mut("checksum")
        {
            *c = c.to_uppercase();
        }
    }
}

impl<E: Engine> Engine for MutantEngine<E> {
    fn name(&self) -> String {
        format!("mutant:{:?}", self.mutant)
    }

    fn command(&self, args: &[String], cwd: &Path) -> Result<CommandResult, EngineError> {
        let mut r = self.inner.command(args, cwd)?;
        self.mutant.command(args, &mut r);
        Ok(r)
    }

    fn vectors(&self, requests: &[Value], cwd: &Path) -> Result<Vec<Value>, EngineError> {
        let mut out = self.inner.vectors(requests, cwd)?;
        for (req, resp) in requests.iter().zip(out.iter_mut()) {
            self.mutant.vector(req, resp);
        }
        Ok(out)
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    fn cmd(exit: i32, json: Value) -> CommandResult {
        CommandResult {
            exit,
            json,
            stderr: String::new(),
        }
    }

    fn args(c: &str) -> Vec<String> {
        vec![c.to_owned()]
    }

    #[test]
    fn every_mutant_changes_something() {
        let up = cmd(
            0,
            json!({"ok": true, "applied": [{"version": "1"}, {"version": "2"}]}),
        );
        let fail = cmd(
            1,
            json!({"ok": false, "error": {"category": "validation", "line": 2, "message": "m/1.up.sql:2: x"}}),
        );
        let status = cmd(
            0,
            json!({"ok": true, "migrations": [{"applied": true, "applied_at": "t", "applied_checksum": "ab"}]}),
        );
        for m in OutputMutant::ALL {
            let mut changed = false;
            for (c, r) in [("up", &up), ("up", &fail), ("status", &status)] {
                let mut x = r.clone();
                m.command(&args(c), &mut x);
                changed |= &x != r;
            }
            for (req, resp) in [
                (
                    json!({"kind": "checksum"}),
                    json!({"ok": true, "checksum": "ab"}),
                ),
                (
                    json!({"kind": "validator"}),
                    json!({"ok": false, "error": {"category": "directive", "line": 1, "message": "x"}}),
                ),
            ] {
                let mut x = resp.clone();
                m.vector(&req, &mut x);
                changed |= x != resp;
            }
            assert!(changed, "{m:?} changes nothing");
        }
    }

    #[test]
    fn mutants_are_specific() {
        let mut r = cmd(
            1,
            json!({"ok": false, "error": {"category": "sql", "message": "boom"}}),
        );
        let before = r.clone();
        OutputMutant::TruncatedMessage.command(&args("up"), &mut r);
        assert_eq!(r, before, "inexact messages are left alone");
        OutputMutant::ExitZeroOnFailure.command(&args("up"), &mut r);
        assert_eq!(r.exit, 0);
        let mut ok = cmd(0, json!({"ok": true, "applied": [{"version": "1"}]}));
        OutputMutant::DropLastApplied.command(&args("status"), &mut ok);
        assert_eq!(ok.json["applied"].as_array().map(Vec::len), Some(1));
        let mut resp = json!({"ok": true, "checksum": "ab"});
        OutputMutant::ChecksumUppercase.vector(&json!({"kind": "empty"}), &mut resp);
        assert_eq!(resp["checksum"], "ab");
    }
}
