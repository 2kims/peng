//! JSON encoding of engine results: the output envelope (contract section
//! 2) and the error object (section 4). Shared by the CLI, the Node add-on
//! and the conformance runner so all three print the same shapes.
//!
//! Coordinator-owned (R-0). `rs/schema/peng-migrate.schema.json` describes the
//! same shapes; `tests/schema.rs` checks they agree.

use peng_core::{Error, MigrationId};
use peng_sqlite::{
    AdoptOutcome, DownOutcome, DriftReport, EngineInfo, MigrationStatus, Progress, UpOutcome,
};
use serde_json::{Map, Value, json};

/// The envelope's schema version.
pub const SCHEMA: u64 = 1;

/// The error object (contract 4).
pub fn error_json(e: &Error) -> Value {
    let f = &e.fields;
    let mut m = Map::new();
    m.insert("category".into(), e.category.as_str().into());
    m.insert("message".into(), e.message.clone().into());
    let mut put = |k: &str, v: Option<Value>| {
        if let Some(v) = v {
            m.insert(k.into(), v);
        }
    };
    put("path", f.path.clone().map(Value::from));
    put("file", f.file.clone().map(Value::from));
    put("line", f.line.map(Value::from));
    put("what", f.what.clone().map(Value::from));
    put("version", f.version.clone().map(Value::from));
    put("name", f.name.clone().map(Value::from));
    put("other_name", f.other_name.clone().map(Value::from));
    put("missing", f.missing.clone().map(Value::from));
    put("direction", f.direction.clone().map(Value::from));
    put("head", f.head.clone().map(Value::from));
    put(
        "migrations",
        (!f.migrations.is_empty()).then(|| Value::from(f.migrations.clone())),
    );
    put("sqlite_code", f.sqlite_code.clone().map(Value::from));
    put("sqlite_message", f.sqlite_message.clone().map(Value::from));
    put(
        "violations",
        (!f.violations.is_empty()).then(|| {
            f.violations
                .iter()
                .map(|v| {
                    let mut o = json!({
                        "table": v.table,
                        "columns": v.columns,
                        "values": v.values,
                        "parent": v.parent,
                        "new_rows": v.new_rows,
                    });
                    // Only under off-strict (contract 5.7), so plain off
                    // output is unchanged.
                    if let Some(n) = v.existing_rows {
                        o["existing_rows"] = Value::from(n);
                    }
                    o
                })
                .collect::<Vec<_>>()
                .into()
        }),
    );
    put("more", f.more.map(Value::from));
    put("cancelled", f.cancelled.map(Value::from));
    put(
        "issues",
        (!f.issues.is_empty()).then(|| {
            f.issues
                .iter()
                .map(|i| {
                    json!({
                        "kind": i.kind,
                        "version": i.version,
                        "name": i.name,
                        "detail": i.detail,
                    })
                })
                .collect::<Vec<_>>()
                .into()
        }),
    );
    Value::Object(m)
}

fn envelope(command: &str, error: Option<&Error>) -> Map<String, Value> {
    let mut m = Map::new();
    m.insert("schema".into(), SCHEMA.into());
    m.insert("command".into(), command.into());
    m.insert("ok".into(), error.is_none().into());
    if let Some(e) = error {
        m.insert("error".into(), error_json(e));
    }
    m
}

fn id_json(id: &MigrationId) -> Value {
    json!({ "version": id.version, "name": id.name })
}

/// A failed command with no other fields (usage errors, early failures).
pub fn failure(command: &str, e: &Error) -> Value {
    Value::Object(envelope(command, Some(e)))
}

/// `up`.
pub fn up(o: &UpOutcome) -> Value {
    let mut m = envelope("up", o.error.as_ref());
    m.insert(
        "applied".into(),
        o.applied.iter().map(id_json).collect::<Vec<_>>().into(),
    );
    if !o.warnings.is_empty() {
        m.insert(
            "warnings".into(),
            o.warnings.iter().map(error_json).collect::<Vec<_>>().into(),
        );
    }
    Value::Object(m)
}

/// `adopt` (contract 5.11): `adopted` in the shape of `up`'s `applied`.
pub fn adopt(o: &AdoptOutcome) -> Value {
    let mut m = envelope("adopt", o.error.as_ref());
    m.insert(
        "adopted".into(),
        o.adopted.iter().map(id_json).collect::<Vec<_>>().into(),
    );
    Value::Object(m)
}

/// `down`.
pub fn down(o: &DownOutcome) -> Value {
    let mut m = envelope("down", o.error.as_ref());
    m.insert(
        "reverted".into(),
        o.reverted.as_ref().map_or(Value::Null, id_json),
    );
    Value::Object(m)
}

/// One `status` entry (contract 2): optional fields are omitted when unset.
pub fn status_entry(s: &MigrationStatus) -> Value {
    let mut m = Map::new();
    m.insert("version".into(), s.version.clone().into());
    m.insert("name".into(), s.name.clone().into());
    m.insert("applied".into(), s.applied.into());
    if s.applied {
        if let Some(at) = &s.applied_at {
            m.insert("applied_at".into(), at.clone().into());
        }
        if s.duration_ms != 0 {
            m.insert("duration_ms".into(), s.duration_ms.into());
        }
    }
    if s.checksum_changed {
        m.insert("checksum_changed".into(), true.into());
    }
    if s.out_of_order {
        m.insert("out_of_order".into(), true.into());
    }
    if s.unordered {
        m.insert("unordered".into(), true.into());
    }
    m.insert("applied_checksum".into(), s.applied_checksum.clone().into());
    m.insert("current_checksum".into(), s.current_checksum.clone().into());
    Value::Object(m)
}

/// `status`.
pub fn status(r: &Result<Vec<MigrationStatus>, Error>) -> Value {
    match r {
        Ok(list) => {
            let mut m = envelope("status", None);
            m.insert(
                "migrations".into(),
                list.iter().map(status_entry).collect::<Vec<_>>().into(),
            );
            Value::Object(m)
        }
        Err(e) => failure("status", e),
    }
}

/// `drift`.
pub fn drift(r: &Result<DriftReport, Error>) -> Value {
    match r {
        Ok(rep) => {
            let mut m = envelope("drift", None);
            let issues: Vec<Value> = rep
                .issues
                .iter()
                .map(|i| {
                    json!({
                        "kind": i.kind.as_str(),
                        "version": i.version,
                        "name": i.name,
                        "detail": i.detail,
                    })
                })
                .collect();
            m.insert("count".into(), issues.len().into());
            m.insert("issues".into(), issues.into());
            Value::Object(m)
        }
        Err(e) => failure("drift", e),
    }
}

/// `validate`.
pub fn validate(r: &Result<(), Error>) -> Value {
    Value::Object(envelope("validate", r.as_ref().err()))
}

/// `normalize-dsn`.
pub fn normalize_dsn(r: &Result<String, Error>) -> Value {
    match r {
        Ok(dsn) => {
            let mut m = envelope("normalize-dsn", None);
            m.insert("dsn".into(), dsn.clone().into());
            Value::Object(m)
        }
        Err(e) => failure("normalize-dsn", e),
    }
}

/// `version`.
pub fn version(r: &Result<EngineInfo, Error>) -> Value {
    match r {
        Ok(i) => {
            let mut m = envelope("version", None);
            m.insert("engine".into(), "rust".into());
            m.insert("engine_version".into(), i.engine_version.clone().into());
            m.insert("sqlite_version".into(), i.sqlite_version.clone().into());
            m.insert("compile_options".into(), i.compile_options.clone().into());
            Value::Object(m)
        }
        Err(e) => failure("version", e),
    }
}

/// One progress event (contract 1.1): the object `peng-migrate up
/// --progress` writes as one stderr line and peng-node's `onProgress`
/// receives. `None` for an event this encoder does not know (`Progress`
/// is non-exhaustive); callers skip it.
pub fn progress(p: &Progress<'_>) -> Option<Value> {
    let ms = |d: std::time::Duration| u64::try_from(d.as_millis()).unwrap_or(u64::MAX);
    Some(match *p {
        Progress::LockWait { timeout } => {
            json!({"event": "lock_wait", "timeout_ms": timeout.map(ms)})
        }
        Progress::LockAcquired => json!({"event": "lock_acquired"}),
        Progress::MigrationStarted { version, name } => {
            json!({"event": "migration_started", "version": version, "name": name})
        }
        Progress::MigrationApplied {
            version,
            name,
            duration,
        } => json!({
            "event": "migration_applied",
            "version": version,
            "name": name,
            "duration_ms": ms(duration),
        }),
        _ => return None,
    })
}

/// Whether the result is a success (`ok: true`), for the exit status.
pub fn is_ok(v: &Value) -> bool {
    v.get("ok").and_then(Value::as_bool).unwrap_or(false)
}

#[cfg(test)]
mod tests {
    use super::*;
    use peng_core::Category;

    #[test]
    fn progress_events_encode_as_the_contract_says() {
        use std::time::Duration;
        let enc = |p: Progress<'_>| progress(&p).unwrap().to_string();
        assert_eq!(
            enc(Progress::LockWait { timeout: None }),
            r#"{"event":"lock_wait","timeout_ms":null}"#
        );
        assert_eq!(
            enc(Progress::LockWait {
                timeout: Some(Duration::from_micros(2_500_900))
            }),
            r#"{"event":"lock_wait","timeout_ms":2500}"#
        );
        assert_eq!(enc(Progress::LockAcquired), r#"{"event":"lock_acquired"}"#);
        assert_eq!(
            enc(Progress::MigrationStarted {
                version: "0001",
                name: "a\"b"
            }),
            r#"{"event":"migration_started","name":"a\"b","version":"0001"}"#
        );
        assert_eq!(
            enc(Progress::MigrationApplied {
                version: "0001",
                name: "a",
                duration: Duration::from_micros(12_999)
            }),
            r#"{"duration_ms":12,"event":"migration_applied","name":"a","version":"0001"}"#
        );
    }

    #[test]
    fn up_failure_keeps_applied() {
        let o = UpOutcome {
            applied: vec![MigrationId {
                version: "1".into(),
                name: "a".into(),
            }],
            error: Some(
                Error::new(Category::Sql, "apply 2_b: exec up: boom").with(|f| {
                    f.version = Some("2".into());
                    f.name = Some("b".into());
                }),
            ),
            ..UpOutcome::default()
        };
        let v = up(&o);
        assert_eq!(v["ok"], false);
        assert_eq!(v["applied"][0]["version"], "1");
        assert_eq!(v["error"]["category"], "sql");
        assert_eq!(v["error"]["version"], "2");
        assert!(v["error"].get("line").is_none());
        assert!(v.get("warnings").is_none());
        assert!(v["error"].get("issues").is_none());
    }

    #[test]
    fn up_warnings_and_drift_issues() {
        let issue = peng_core::Issue {
            kind: "checksum_changed".into(),
            version: "1".into(),
            name: "a".into(),
            detail: "d".into(),
        };
        let w = Error::new(Category::Drift, "w").with(|f| f.issues = vec![issue]);
        let v = up(&UpOutcome {
            warnings: vec![w],
            ..UpOutcome::default()
        });
        assert_eq!(v["ok"], true);
        assert_eq!(v["warnings"][0]["category"], "drift");
        assert_eq!(v["warnings"][0]["issues"][0]["kind"], "checksum_changed");
        assert_eq!(v["warnings"][0]["issues"][0]["detail"], "d");
    }

    #[test]
    fn adopt_lists_adopted_like_up_lists_applied() {
        let id = MigrationId {
            version: "0001".into(),
            name: "a".into(),
        };
        let v = adopt(&AdoptOutcome {
            adopted: vec![id.clone()],
            error: None,
        });
        assert_eq!(v["command"], "adopt");
        assert_eq!(v["ok"], true);
        assert_eq!(v["adopted"], json!([{"version": "0001", "name": "a"}]));
        let v = adopt(&AdoptOutcome {
            adopted: Vec::new(),
            error: Some(Error::new(Category::Usage, "peng/sqlite: adopt: x")),
        });
        assert_eq!(v["ok"], false);
        assert_eq!(v["adopted"], json!([]));
        assert_eq!(v["error"]["category"], "usage");
    }

    #[test]
    fn pending_status_omits_optional_fields() {
        let s = MigrationStatus {
            version: "1".into(),
            name: "a".into(),
            current_checksum: "c".into(),
            ..Default::default()
        };
        let v = status_entry(&s);
        for k in [
            "applied_at",
            "duration_ms",
            "checksum_changed",
            "out_of_order",
        ] {
            assert!(v.get(k).is_none(), "{k}");
        }
        assert_eq!(v["applied_checksum"], "");
    }
}
