//! Machine-readable reporters: peng-lint JSON, GitLab Code Quality, SARIF.

use std::collections::BTreeMap;
use std::io::{self, Write};

use serde_json::{Value, json};

use crate::model::{Finding, Level, Run};
use crate::postgres::squawk_linter_version;

/// Bumped when a field changes meaning or is removed; adding a field is
/// not a breaking change.
pub const JSON_VERSION: u32 = 1;

/// Offsets are bytes into the file as it is on disk (a leading BOM
/// counts); lines and columns ignore the BOM.
fn finding_json(file: &str, bom: usize, f: &Finding) -> Value {
    json!({
        "file": file,
        "rule": f.rule,
        "level": f.level.as_str(),
        "message": f.message,
        "help": f.help,
        "docs_url": f.docs_url,
        "line": f.start_pos.line,
        "column": f.start_pos.column,
        "line_end": f.end_pos.line,
        "column_end": f.end_pos.column,
        "offset": bom + f.start,
        "offset_end": bom + f.end,
        "fix": f.fix.as_ref().map(|fix| json!({
            "title": fix.title,
            "safe": fix.safe,
            "edits": fix.edits.iter().map(|e| json!({
                "offset": bom + e.start,
                "offset_end": bom + e.end,
                "text": e.text,
            })).collect::<Vec<_>>(),
        })),
    })
}

pub fn json(out: &mut dyn Write, run: &Run) -> io::Result<()> {
    let violations: Vec<Value> = run
        .files
        .iter()
        .flat_map(|file| {
            file.findings
                .iter()
                .map(|f| finding_json(&file.path, file.bom_len, f))
        })
        .collect();
    let doc = json!({
        "version": JSON_VERSION,
        "tool": {
            "name": "peng-lint",
            "version": crate::version(),
            "squawk_linter": squawk_linter_version(),
        },
        "summary": {
            "files_checked": run.files.len(),
            "files_with_violations": run.files_with_findings(),
            "violations": run.total_findings(),
        },
        "violations": violations,
    });
    serde_json::to_writer(&mut *out, &doc)?;
    writeln!(out)
}

/// FNV-1a, 64-bit: a fingerprint that is stable across builds and Rust
/// versions (squawk's uses `DefaultHasher`, which is not).
fn fnv1a(parts: &[&str]) -> String {
    let mut h: u64 = 0xcbf2_9ce4_8422_2325;
    for (i, p) in parts.iter().enumerate() {
        if i > 0 {
            // A separator byte that UTF-8 text never contains.
            h ^= 0xff;
            h = h.wrapping_mul(0x0100_0000_01b3);
        }
        for b in p.bytes() {
            h ^= u64::from(b);
            h = h.wrapping_mul(0x0100_0000_01b3);
        }
    }
    format!("{h:016x}")
}

pub fn gitlab(out: &mut dyn Write, run: &Run) -> io::Result<()> {
    let mut issues = Vec::new();
    for file in &run.files {
        for f in &file.findings {
            let mut description = f.message.clone();
            if let Some(h) = f.help.as_deref().map(str::trim).filter(|h| !h.is_empty()) {
                description.push_str(" Suggestion: ");
                description.push_str(h);
            }
            let line = f.start_pos.line.to_string();
            let end = f.end_pos.line.max(f.start_pos.line);
            issues.push(json!({
                "description": description,
                "check_name": f.rule,
                "fingerprint": fnv1a(&[&file.path, &f.rule, &f.message, &line, &f.start_pos.column.to_string()]),
                "severity": match f.level { Level::Warning => "minor", Level::Error => "major" },
                "location": {
                    "path": file.path,
                    "lines": { "begin": f.start_pos.line, "end": end },
                },
            }));
        }
    }
    serde_json::to_writer(&mut *out, &issues)?;
    writeln!(out)
}

/// SARIF locations are URIs. A relative path stays a relative reference
/// (to the repository root when peng-lint runs there, as GitHub code
/// scanning expects); an absolute path becomes a `file://` URI, keeping a
/// Windows drive letter's colon. Each path segment is percent-encoded.
fn sarif_uri(path: &str) -> String {
    let path = path.replace('\\', "/");
    let b = path.as_bytes();
    let drive = b.len() >= 3 && b[0].is_ascii_alphabetic() && b[1] == b':' && b[2] == b'/';
    if drive {
        format!("file:///{}:{}", &path[..1], encode_path(&path[2..]))
    } else if path.starts_with('/') {
        format!("file://{}", encode_path(&path))
    } else {
        encode_path(&path)
    }
}

fn encode_path(path: &str) -> String {
    let mut s = String::with_capacity(path.len());
    for b in path.bytes() {
        match b {
            b'A'..=b'Z' | b'a'..=b'z' | b'0'..=b'9' | b'-' | b'.' | b'_' | b'~' | b'/' => {
                s.push(b as char);
            }
            _ => s.push_str(&format!("%{b:02X}")),
        }
    }
    s
}

pub fn sarif(out: &mut dyn Write, run: &Run) -> io::Result<()> {
    // Rules that occur in this run, in a stable order, for ruleIndex.
    let mut rules: BTreeMap<&str, &str> = BTreeMap::new();
    for file in &run.files {
        for f in &file.findings {
            rules.insert(&f.rule, &f.docs_url);
        }
    }
    let index: BTreeMap<&str, usize> = rules.keys().enumerate().map(|(i, r)| (*r, i)).collect();
    let rule_docs: Vec<Value> = rules
        .iter()
        .map(|(id, url)| json!({ "id": id, "helpUri": url }))
        .collect();

    let mut results = Vec::new();
    for file in &run.files {
        for f in &file.findings {
            let mut text = f.message.clone();
            if let Some(h) = &f.help {
                text.push_str("\nhelp: ");
                text.push_str(h);
            }
            results.push(json!({
                "ruleId": f.rule,
                "ruleIndex": index[f.rule.as_str()],
                "level": match f.level { Level::Warning => "warning", Level::Error => "error" },
                "message": { "text": text },
                "locations": [{
                    "physicalLocation": {
                        "artifactLocation": { "uri": sarif_uri(&file.repo_path) },
                        "region": {
                            "startLine": f.start_pos.line,
                            "startColumn": f.start_pos.column,
                            "endLine": f.end_pos.line,
                            "endColumn": f.end_pos.column,
                        },
                    },
                }],
            }));
        }
    }

    let doc = json!({
        "$schema": "https://json.schemastore.org/sarif-2.1.0.json",
        "version": "2.1.0",
        "runs": [{
            "tool": {
                "driver": {
                    "name": "peng-lint",
                    "version": crate::version(),
                    "informationUri": "https://github.com/2kims/peng",
                    "rules": rule_docs,
                },
            },
            "columnKind": "unicodeCodePoints",
            "results": results,
        }],
    });
    serde_json::to_writer(&mut *out, &doc)?;
    writeln!(out)
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::report::tests::sample;

    fn parse(f: fn(&mut dyn Write, &Run) -> io::Result<()>) -> Value {
        let mut buf = Vec::new();
        f(&mut buf, &sample()).unwrap();
        serde_json::from_slice(&buf).unwrap()
    }

    #[test]
    fn json_document() {
        let v = parse(json);
        assert_eq!(v["version"], 1);
        assert_eq!(v["tool"]["squawk_linter"], squawk_linter_version());
        assert_eq!(v["summary"]["violations"], 1);
        let f = &v["violations"][0];
        assert_eq!(f["rule"], "require-concurrent-index-creation");
        assert_eq!(f["line"], 2);
        assert_eq!(f["column"], 1);
        assert_eq!(f["column_end"], 25);
        assert_eq!(f["offset"], 10);
        assert_eq!(f["fix"], Value::Null);
    }

    #[test]
    fn gitlab_report() {
        let v = parse(gitlab);
        let i = &v[0];
        assert_eq!(i["check_name"], "require-concurrent-index-creation");
        assert_eq!(i["severity"], "minor");
        assert_eq!(i["location"]["lines"]["begin"], 2);
        assert_eq!(i["fingerprint"].as_str().unwrap().len(), 16);
        assert!(
            i["description"]
                .as_str()
                .unwrap()
                .ends_with("Suggestion: Use `concurrently`.")
        );
        // Stable: the same input gives the same fingerprint.
        assert_eq!(parse(gitlab)[0]["fingerprint"], i["fingerprint"]);
    }

    #[test]
    fn sarif_document() {
        let v = parse(sarif);
        assert_eq!(v["version"], "2.1.0");
        let run = &v["runs"][0];
        assert_eq!(
            run["tool"]["driver"]["rules"][0]["id"],
            "require-concurrent-index-creation"
        );
        let r = &run["results"][0];
        assert_eq!(r["ruleIndex"], 0);
        let loc = &r["locations"][0]["physicalLocation"];
        assert_eq!(loc["artifactLocation"]["uri"], "db/m%2C1%3Ax.sql");
        assert_eq!(loc["region"]["startLine"], 2);
    }

    #[test]
    fn sarif_uris() {
        assert_eq!(sarif_uri("db/a b.sql"), "db/a%20b.sql");
        assert_eq!(sarif_uri("/repo/db/a.sql"), "file:///repo/db/a.sql");
        assert_eq!(sarif_uri("C:\\repo\\db\\a.sql"), "file:///C:/repo/db/a.sql");
        assert_eq!(sarif_uri("C:/repo/a:b.sql"), "file:///C:/repo/a%3Ab.sql");
    }

    #[test]
    fn json_offsets_count_the_bom() {
        let mut run = sample();
        run.files[0].bom_len = 3;
        let mut buf = Vec::new();
        json(&mut buf, &run).unwrap();
        let v: Value = serde_json::from_slice(&buf).unwrap();
        assert_eq!(v["violations"][0]["offset"], 13);
        assert_eq!(v["violations"][0]["column"], 1);
    }

    #[test]
    fn fingerprint_separates_parts() {
        assert_ne!(fnv1a(&["ab", "c"]), fnv1a(&["a", "bc"]));
    }
}
