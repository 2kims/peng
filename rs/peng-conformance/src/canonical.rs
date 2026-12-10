//! Canonical JSON encoding and case digests (corpus/README.md, "Digests").
//! Coordinator-owned (R-0). The Go runner implements the same encoding;
//! `corpus/schema/canonical-vectors.json` pins both.

use serde_json::Value;
use sha2::{Digest, Sha256};
use std::fmt::Write;

/// The canonical encoding of `v`.
pub fn encode(v: &Value) -> String {
    let mut out = String::new();
    write_value(&mut out, v);
    out
}

fn write_value(out: &mut String, v: &Value) {
    match v {
        Value::Null => out.push_str("null"),
        Value::Bool(b) => out.push_str(if *b { "true" } else { "false" }),
        Value::Number(n) => {
            if let Some(i) = n.as_i64() {
                let _ = write!(out, "{i}");
            } else if let Some(u) = n.as_u64() {
                let _ = write!(out, "{u}");
            } else {
                // Floats never occur in projected results; encode them
                // visibly so a digest still differs.
                let _ = write!(out, "\"float:{n}\"");
            }
        }
        Value::String(s) => write_string(out, s),
        Value::Array(a) => {
            out.push('[');
            for (i, x) in a.iter().enumerate() {
                if i > 0 {
                    out.push(',');
                }
                write_value(out, x);
            }
            out.push(']');
        }
        Value::Object(m) => {
            let mut keys: Vec<&String> = m.keys().collect();
            keys.sort_by(|a, b| a.as_bytes().cmp(b.as_bytes()));
            out.push('{');
            for (i, k) in keys.iter().enumerate() {
                if i > 0 {
                    out.push(',');
                }
                write_string(out, k);
                out.push(':');
                write_value(out, &m[*k]);
            }
            out.push('}');
        }
    }
}

fn write_string(out: &mut String, s: &str) {
    out.push('"');
    for c in s.chars() {
        match c {
            '"' => out.push_str("\\\""),
            '\\' => out.push_str("\\\\"),
            ' '..='~' => out.push(c),
            _ => {
                let mut buf = [0u16; 2];
                for unit in c.encode_utf16(&mut buf) {
                    let _ = write!(out, "\\u{unit:04x}");
                }
            }
        }
    }
    out.push('"');
}

/// Lower-case hex SHA-256 of the canonical encoding of `v`.
pub fn digest(v: &Value) -> String {
    let h = Sha256::digest(encode(v).as_bytes());
    let mut s = String::with_capacity(64);
    for b in h {
        let _ = write!(s, "{b:02x}");
    }
    s
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn matches_the_shared_vectors() {
        let path = concat!(
            env!("CARGO_MANIFEST_DIR"),
            "/../../corpus/schema/canonical-vectors.json"
        );
        let text = std::fs::read_to_string(path).expect("read canonical vectors");
        let cases: Value = serde_json::from_str(&text).expect("parse");
        let cases = cases.as_array().expect("array");
        assert!(cases.len() >= 8);
        for c in cases {
            let got = encode(&c["value"]);
            assert_eq!(got, c["canonical"].as_str().unwrap(), "{}", c["name"]);
            assert_eq!(
                digest(&c["value"]),
                c["sha256"].as_str().unwrap(),
                "{}",
                c["name"]
            );
        }
    }
}
