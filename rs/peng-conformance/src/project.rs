//! Projection and subset match (corpus/README.md, "Projection" and
//! "Vector files").

use peng_core::Category;
use serde_json::{Map, Value};

/// The placeholder that replaces the case or vector root.
pub(crate) const ROOT: &str = "$ROOT";

/// The placeholder that replaces a parseable `applied_at`.
pub(crate) const TS: &str = "$TS";

/// Whether the Windows backslash rule applies on this platform.
pub(crate) const WINDOWS: bool = cfg!(windows);

pub(crate) fn project(result: &Value, roots: &[String]) -> Value {
    project_with(result, roots, WINDOWS)
}

/// [`project`] with the Windows backslash rule switched by `windows`, so
/// both behaviors are testable on every platform.
pub(crate) fn project_with(result: &Value, roots: &[String], windows: bool) -> Value {
    // Longest spelling first: on macOS `/private/var/x` contains `/var/x`.
    let mut roots: Vec<&str> = roots
        .iter()
        .map(String::as_str)
        .filter(|r| !r.is_empty())
        .collect();
    roots.sort_by(|a, b| b.len().cmp(&a.len()).then_with(|| a.cmp(b)));
    roots.dedup();
    let mut v = walk(result, &roots, windows);
    if let Value::Object(m) = &mut v {
        m.remove("schema");
        m.remove("command");
    }
    v
}

fn walk(v: &Value, roots: &[&str], windows: bool) -> Value {
    match v {
        Value::Object(m) => {
            let mut out = Map::new();
            for (k, x) in m {
                match k.as_str() {
                    "duration_ms" => {}
                    "applied_at" if x.as_str().is_some_and(is_rfc3339) => {
                        out.insert(k.clone(), Value::String(TS.into()));
                    }
                    "error" => {
                        let mut e = walk(x, roots, windows);
                        if let Value::Object(em) = &mut e
                            && !em
                                .get("category")
                                .and_then(Value::as_str)
                                .and_then(Category::parse)
                                .is_some_and(Category::message_is_exact)
                        {
                            em.remove("message");
                        }
                        out.insert(k.clone(), e);
                    }
                    _ => {
                        out.insert(k.clone(), walk(x, roots, windows));
                    }
                }
            }
            Value::Object(out)
        }
        Value::Array(a) => Value::Array(a.iter().map(|x| walk(x, roots, windows)).collect()),
        Value::String(s) => Value::String(replace_roots(s, roots, windows)),
        other => other.clone(),
    }
}

fn replace_roots(s: &str, roots: &[&str], windows: bool) -> String {
    let mut out = s.to_owned();
    for r in roots {
        if out.contains(r) {
            out = out.replace(r, ROOT);
        }
    }
    // Rule 3, after the roots: on Windows every backslash in every string.
    if windows {
        out = out.replace('\\', "/");
    }
    out
}

/// Applies the Windows half of rule 3 to an expectation, on Windows only:
/// see [`project_expect_with`].
pub(crate) fn project_expect(expect: &Value) -> Value {
    project_expect_with(expect, WINDOWS)
}

/// With `windows`, every backslash in every string value of `expect` (not
/// in keys, as for results) becomes a slash; otherwise `expect` is
/// returned as is. Expectations hold no roots or timestamps to replace.
/// Both sides of a match are then projected the same way, so escaped text
/// in exact messages (Go `%q` escapes such as `\"` or `\x00`) and
/// deliberate backslash labels (`C:\proj`) still match on Windows.
pub(crate) fn project_expect_with(expect: &Value, windows: bool) -> Value {
    if !windows {
        return expect.clone();
    }
    match expect {
        Value::Object(m) => Value::Object(
            m.iter()
                .map(|(k, v)| (k.clone(), project_expect_with(v, true)))
                .collect(),
        ),
        Value::Array(a) => Value::Array(a.iter().map(|v| project_expect_with(v, true)).collect()),
        Value::String(s) => Value::String(s.replace('\\', "/")),
        other => other.clone(),
    }
}

/// Whether `s` parses as RFC 3339 the way Go's
/// `time.Parse(time.RFC3339, s)` accepts it: `YYYY-MM-DDTHH:MM:SS`, an
/// optional fraction (`.` or `,` and digits), then `Z` or `±HH:MM`; with
/// Go's range checks (day against the month and leap years; the zone
/// offset only up to `24:60`, as Go's general parser allows).
pub(crate) fn is_rfc3339(s: &str) -> bool {
    let b = s.as_bytes();
    let num = |from: usize, len: usize| -> Option<u32> {
        let d = b.get(from..from + len)?;
        d.iter().try_fold(0u32, |acc, c| {
            c.is_ascii_digit().then(|| acc * 10 + u32::from(c - b'0'))
        })
    };
    let at = |i: usize, c: u8| b.get(i) == Some(&c);
    let (Some(year), Some(month), Some(day)) = (num(0, 4), num(5, 2), num(8, 2)) else {
        return false;
    };
    if !(at(4, b'-') && at(7, b'-') && at(10, b'T')) {
        return false;
    }
    if !(1..=12).contains(&month) || day < 1 || day > days_in_month(year, month) {
        return false;
    }
    // Go's layout `15` takes one or two digits for the hour.
    let mut i = 11;
    let hour_len = if b.get(i + 1) == Some(&b':') { 1 } else { 2 };
    let Some(hour) = num(i, hour_len) else {
        return false;
    };
    i += hour_len;
    let (Some(min), Some(sec)) = (num(i + 1, 2), num(i + 4, 2)) else {
        return false;
    };
    if !(at(i, b':') && at(i + 3, b':')) || hour > 23 || min > 59 || sec > 59 {
        return false;
    }
    i += 6;
    if matches!(b.get(i), Some(b'.' | b',')) && b.get(i + 1).is_some_and(u8::is_ascii_digit) {
        i += 1;
        while b.get(i).is_some_and(u8::is_ascii_digit) {
            i += 1;
        }
    }
    match b.get(i) {
        Some(b'Z') => i + 1 == b.len(),
        Some(b'+' | b'-') => {
            i + 6 == b.len()
                && at(i + 3, b':')
                && num(i + 1, 2).is_some_and(|h| h <= 24)
                && num(i + 4, 2).is_some_and(|m| m <= 60)
        }
        _ => false,
    }
}

fn days_in_month(year: u32, month: u32) -> u32 {
    match month {
        2 if year.is_multiple_of(4) && (!year.is_multiple_of(100) || year.is_multiple_of(400)) => {
            29
        }
        2 => 28,
        4 | 6 | 9 | 11 => 30,
        _ => 31,
    }
}

pub(crate) fn subset_match(expect: &Value, actual: &Value) -> Result<(), String> {
    subset_at("$", expect, actual)
}

fn subset_at(path: &str, expect: &Value, actual: &Value) -> Result<(), String> {
    match (expect, actual) {
        (Value::Object(em), Value::Object(am)) => {
            for (k, ev) in em {
                let p = format!("{path}.{k}");
                match am.get(k) {
                    Some(av) => subset_at(&p, ev, av)?,
                    None => return Err(format!("{p}: missing, want {ev}")),
                }
            }
            Ok(())
        }
        (Value::Array(ea), Value::Array(aa)) => {
            if ea.len() != aa.len() {
                return Err(format!(
                    "{path}: {} elements, want {}: got {actual}, want {expect}",
                    aa.len(),
                    ea.len()
                ));
            }
            for (i, (ev, av)) in ea.iter().zip(aa).enumerate() {
                subset_at(&format!("{path}[{i}]"), ev, av)?;
            }
            Ok(())
        }
        _ if expect == actual => Ok(()),
        _ => Err(format!("{path}: got {actual}, want {expect}")),
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    fn roots() -> Vec<String> {
        vec!["/var/t/case".into(), "/private/var/t/case".into()]
    }

    #[test]
    fn drops_duration_ms_everywhere() {
        let got = project(
            &json!({"duration_ms": 3, "migrations": [{"version": "1", "duration_ms": 7}]}),
            &[],
        );
        assert_eq!(got, json!({"migrations": [{"version": "1"}]}));
    }

    #[test]
    fn replaces_rfc3339_applied_at_only() {
        let got = project(
            &json!({"migrations": [
                {"applied_at": "2026-12-10T10:00:00Z"},
                {"applied_at": "2026-12-10T10:00:00.123Z"},
                {"applied_at": "2026-12-10T10:00:00+09:00"},
                {"applied_at": "2026-12-10 10:00:00"},
                {"applied_at": "2026-02-30T10:00:00Z"},
                {"applied_at": 5},
                {"other": "2026-12-10T10:00:00Z"}
            ]}),
            &[],
        );
        assert_eq!(
            got,
            json!({"migrations": [
                {"applied_at": "$TS"},
                {"applied_at": "$TS"},
                {"applied_at": "$TS"},
                {"applied_at": "2026-12-10 10:00:00"},
                {"applied_at": "2026-02-30T10:00:00Z"},
                {"applied_at": 5},
                {"other": "2026-12-10T10:00:00Z"}
            ]})
        );
    }

    #[test]
    fn rfc3339_corners() {
        for ok in [
            "2024-02-29T00:00:00Z",
            "2026-12-10T1:02:03Z",
            "2026-12-10T23:59:59,5Z",
            "2026-12-10T10:00:00.1234567891Z",
            "2026-12-10T10:00:00-23:59",
            "2026-12-10T10:00:00+24:60",
        ] {
            assert!(is_rfc3339(ok), "{ok}");
        }
        for bad in [
            "",
            "2023-02-29T00:00:00Z",
            "2026-13-10T10:00:00Z",
            "2026-12-10t10:00:00Z",
            "2026-12-10T10:00:00z",
            "2026-12-10T10:00:00",
            "2026-12-10T24:00:00Z",
            "2026-12-10T10:60:00Z",
            "2026-12-10T10:00:60Z",
            "2026-12-10T10:00:00.Z",
            "2026-12-10T10:00:00+25:00",
            "2026-12-10T10:00:00+0900",
            "2026-12-10T10:00:00Z ",
            "26-12-10T10:00:00Z",
        ] {
            assert!(!is_rfc3339(bad), "{bad}");
        }
    }

    #[test]
    fn replaces_both_root_spellings() {
        let got = project(
            &json!({"error": {"category": "validation", "message": "/private/var/t/case/m/1.up.sql:1: x",
                    "file": "/var/t/case/m/1.up.sql"}, "x": ["/elsewhere/var/t/case"]}),
            &roots(),
        );
        assert_eq!(
            got,
            json!({"error": {"category": "validation", "message": "$ROOT/m/1.up.sql:1: x",
                    "file": "$ROOT/m/1.up.sql"}, "x": ["/elsewhere$ROOT"]})
        );
    }

    #[test]
    fn windows_backslash_rule() {
        // A root with backslashes (as on Windows), a path under it, a
        // label relative to --dir, a message embedding one, nested values,
        // and a key with a backslash (keys are not rewritten).
        let win_root = vec!["C:\\Temp\\case".to_owned()];
        let input = json!({
            "path": "C:\\Temp\\case\\db\\app.db",
            "error": {"category": "validation", "file": "m\\1_a.up.sql",
                      "message": "apply 1_a: m\\1_a.up.sql:1: COMMIT is not allowed"},
            "migrations": [{"up_label": "one\\m\\1_a.up.sql", "n": 1}],
            "k\\ey": "plain"
        });
        let on_windows = json!({
            "path": "$ROOT/db/app.db",
            "error": {"category": "validation", "file": "m/1_a.up.sql",
                      "message": "apply 1_a: m/1_a.up.sql:1: COMMIT is not allowed"},
            "migrations": [{"up_label": "one/m/1_a.up.sql", "n": 1}],
            "k\\ey": "plain"
        });
        let elsewhere = json!({
            "path": "$ROOT\\db\\app.db",
            "error": {"category": "validation", "file": "m\\1_a.up.sql",
                      "message": "apply 1_a: m\\1_a.up.sql:1: COMMIT is not allowed"},
            "migrations": [{"up_label": "one\\m\\1_a.up.sql", "n": 1}],
            "k\\ey": "plain"
        });
        // Both behaviors, on every platform.
        assert_eq!(project_with(&input, &win_root, true), on_windows);
        assert_eq!(project_with(&input, &win_root, false), elsewhere);
        // Roots are replaced before the slashes are turned: a root spelled
        // with backslashes still matches.
        assert_eq!(
            project_with(&json!({"p": "C:\\Temp\\case\\x"}), &win_root, true),
            json!({"p": "$ROOT/x"})
        );
        // Strings without a backslash are untouched either way.
        let plain = json!({"p": "/var/t/case/m/x", "q": "a/b"});
        assert_eq!(
            project_with(&plain, &roots(), true),
            json!({"p": "$ROOT/m/x", "q": "a/b"})
        );
        // `project` applies the rule exactly on Windows.
        let want = if WINDOWS { on_windows } else { elsewhere };
        assert_eq!(project(&input, &win_root), want);
        assert_eq!(WINDOWS, std::env::consts::OS == "windows");
    }

    /// Simulates the Windows projection on any-platform cases whose
    /// expected text holds backslashes that are not path separators: a Go
    /// `%q` escape in an exact message (directive/unknown-double-quoted),
    /// in an FK key (fk_encode/text-nul), and the `C:\` label of
    /// validator/label-4. Projecting only the result breaks them;
    /// projecting the expectation too makes them match.
    #[test]
    fn windows_rule_applies_to_expectations() {
        let win_root = vec!["C:\\Temp\\case".to_owned()];
        let cases = [
            (
                json!({"ok": false, "error": {"category": "directive", "file": "m/1_a.up.sql", "line": 1,
                       "message": "m/1_a.up.sql:1: unknown value \"\\\"off\\\"\" in peng:foreign_keys directive (want off or off-strict)"}}),
                json!({"schema": 1, "command": "vectors", "ok": false, "id": "unknown-double-quoted",
                       "error": {"category": "directive", "file": "m\\1_a.up.sql", "line": 1,
                       "message": "m\\1_a.up.sql:1: unknown value \"\\\"off\\\"\" in peng:foreign_keys directive (want off or off-strict)"}}),
            ),
            (
                json!({"ok": true, "encoded": "(\"\\x00\")"}),
                json!({"ok": true, "id": "text-nul", "encoded": "(\"\\x00\")"}),
            ),
            (
                json!({"ok": false, "error": {"category": "validation", "file": "C:\\proj\\m\\1_a.up.sql", "line": 2,
                       "what": "COMMIT", "message": "C:\\proj\\m\\1_a.up.sql:2: COMMIT is not allowed in a migration: x"}}),
                json!({"ok": false, "id": "label-4", "error": {"category": "validation", "file": "C:\\proj\\m\\1_a.up.sql",
                       "line": 2, "what": "COMMIT", "message": "C:\\proj\\m\\1_a.up.sql:2: COMMIT is not allowed in a migration: x"}}),
            ),
            (
                json!({"ok": false, "error": {"category": "dsn_invalid", "message": "open $ROOT/db/a.db: \"\\t\""}}),
                json!({"ok": false, "error": {"category": "dsn_invalid", "message": "open C:\\Temp\\case\\db\\a.db: \"\\t\""}}),
            ),
        ];
        for (expect, response) in &cases {
            let actual = project_with(response, &win_root, true);
            assert!(
                subset_match(expect, &actual).is_err(),
                "the raw expectation matched: {expect}"
            );
            assert_eq!(
                subset_match(&project_expect_with(expect, true), &actual),
                Ok(())
            );
            assert_eq!(&project_expect_with(expect, false), expect);
        }
        // Keys keep their backslashes, as in results.
        assert_eq!(
            project_expect_with(&json!({"k\\ey": ["a\\b", 1, null, true]}), true),
            json!({"k\\ey": ["a/b", 1, null, true]})
        );
        // `project_expect` applies the rule exactly on Windows.
        let e = json!({"m": "a\\b"});
        let want = if WINDOWS {
            json!({"m": "a/b"})
        } else {
            e.clone()
        };
        assert_eq!(project_expect(&e), want);
    }

    #[test]
    fn drops_inexact_messages() {
        let got = project(
            &json!({"ok": false, "error": {"category": "sql", "message": "exec up: boom", "sqlite_code": "SQLITE_ERROR"}}),
            &[],
        );
        assert_eq!(
            got,
            json!({"ok": false, "error": {"category": "sql", "sqlite_code": "SQLITE_ERROR"}})
        );
        for (cat, keep) in [
            ("migrations_dir", false),
            ("bookkeeping", false),
            ("usage", false),
            ("internal", false),
            ("no_such_category", false),
            ("validation", true),
            ("migration_pair", true),
            ("dsn_invalid", true),
            ("database_not_found", true),
            ("missing_files", true),
            ("newer_database", true),
            ("drift", true),
            ("atomic_unsupported", true),
            ("migration_order", true),
        ] {
            let got = project(&json!({"error": {"category": cat, "message": "m"}}), &[]);
            assert_eq!(got["error"].get("message").is_some(), keep, "{cat}");
        }
    }

    #[test]
    fn drops_schema_and_command_at_top_level_only() {
        let got = project(
            &json!({"schema": 1, "command": "up", "ok": true, "applied": [{"schema": 1, "command": "x"}]}),
            &[],
        );
        assert_eq!(
            got,
            json!({"ok": true, "applied": [{"schema": 1, "command": "x"}]})
        );
    }

    #[test]
    fn digest_line_format_and_sorting() {
        use crate::{CaseResult, canonical, digest_lines};
        let case = |kind: &str, id: &str, outcome: &str, v: Value| CaseResult {
            kind: kind.into(),
            id: id.into(),
            outcome: outcome.into(),
            hash: canonical::digest(&Value::Array(vec![v])),
            detail: "not in the digest".into(),
        };
        let a = case("validator", "b", "ok", json!({"ok": true, "id": "b"}));
        let b = case(
            "scenario",
            "z",
            "mismatch",
            json!({"assert": "table_exists", "pass": false}),
        );
        let c = case("validator", "a-1", "internal", json!({"ok": false}));
        let d = case("checksum", "x", "ok", json!({"ok": true}));
        // The hash is SHA-256 of the canonical encoding of the result list.
        assert_eq!(
            d.hash,
            canonical::digest(&serde_json::from_str::<Value>("[{\"ok\":true}]").unwrap())
        );
        assert_eq!(d.hash.len(), 64);
        assert!(
            d.hash
                .bytes()
                .all(|b| b.is_ascii_hexdigit() && !b.is_ascii_uppercase())
        );
        assert_eq!(a.digest_line(), format!("validator/b ok {}", a.hash));
        let out = digest_lines(&[a.clone(), b.clone(), c.clone(), d.clone()]);
        assert_eq!(
            out,
            format!(
                "checksum/x ok {}\nscenario/z mismatch {}\nvalidator/a-1 internal {}\nvalidator/b ok {}\n",
                d.hash, b.hash, c.hash, a.hash
            )
        );
        // Sorting is byte-wise on whole lines, independent of input order.
        assert_eq!(digest_lines(&[d, c, b, a]), out);
        assert_eq!(digest_lines(&[]), "");
    }

    #[test]
    fn subset_match_rules() {
        let actual = json!({"ok": false, "applied": [{"version": "1", "name": "a"}],
                            "error": {"category": "sql", "version": "2"}, "reverted": null});
        assert_eq!(subset_match(&json!({"ok": false}), &actual), Ok(()));
        assert_eq!(
            subset_match(&json!({"applied": [{"version": "1"}]}), &actual),
            Ok(())
        );
        assert_eq!(subset_match(&json!({"reverted": null}), &actual), Ok(()));
        assert_eq!(
            subset_match(&json!({"ok": true}), &actual),
            Err("$.ok: got false, want true".into())
        );
        assert_eq!(
            subset_match(&json!({"missing": null}), &actual),
            Err("$.missing: missing, want null".into())
        );
        assert!(
            subset_match(&json!({"applied": []}), &actual)
                .unwrap_err()
                .starts_with("$.applied: 1 elements, want 0")
        );
        assert_eq!(
            subset_match(&json!({"applied": [{"name": "b"}]}), &actual),
            Err("$.applied[0].name: got \"a\", want \"b\"".into())
        );
        assert_eq!(
            subset_match(
                &json!({"error": {"category": "sql", "version": 2}}),
                &actual
            ),
            Err("$.error.version: got \"2\", want 2".into())
        );
        assert!(subset_match(&json!({"error": "sql"}), &actual).is_err());
        assert!(subset_match(&json!({"ok": false}), &json!([])).is_err());
        assert_eq!(subset_match(&json!({}), &actual), Ok(()));
    }
}
