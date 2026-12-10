//! `vectors --stdio` (contract section 7). Coordinator-owned (R-0): it is
//! thin glue from one JSON request per line to the `peng_core` functions,
//! written early so the wave 2b tasks can be graded on digest parity
//! before the CLI task lands.

use std::io::{BufRead, Write};
use std::path::Path;

use peng_core::{Category, Error, FkValue};
use serde_json::{Map, Value, json};

/// Runs the protocol on stdin/stdout. Returns the exit status.
pub(crate) fn main(args: &[String]) -> i32 {
    if args.len() != 1 || args[0] != "--stdio" {
        let e = Error::new(Category::Usage, "usage: peng-migrate vectors --stdio");
        println!("{}", peng_report::failure("vectors", &e));
        return 2;
    }
    let stdin = std::io::stdin();
    let stdout = std::io::stdout();
    let mut out = stdout.lock();
    for line in stdin.lock().split(b'\n') {
        let Ok(line) = line else { return 1 };
        let text = String::from_utf8_lossy(&line);
        if text.trim().is_empty() {
            continue;
        }
        let resp = match serde_json::from_str::<Value>(&text) {
            Ok(req) => respond(&req),
            Err(e) => usage(None, &format!("bad request: {e}")),
        };
        if serde_json::to_writer(&mut out, &resp).is_err()
            || out.write_all(b"\n").is_err()
            || out.flush().is_err()
        {
            return 1;
        }
    }
    0
}

/// The response to one request.
pub(crate) fn respond(req: &Value) -> Value {
    let id = req.get("id").cloned();
    let mut resp = match answer(req) {
        Ok(v) => v,
        Err(msg) => return usage(id, &msg),
    };
    if let (Some(id), Some(m)) = (id, resp.as_object_mut()) {
        m.insert("id".into(), id);
    }
    resp
}

fn usage(id: Option<Value>, msg: &str) -> Value {
    let mut m = Map::new();
    if let Some(id) = id {
        m.insert("id".into(), id);
    }
    m.insert("ok".into(), false.into());
    m.insert(
        "error".into(),
        peng_report::error_json(&Error::new(Category::Usage, msg)),
    );
    Value::Object(m)
}

fn result(r: Result<Map<String, Value>, Error>) -> Value {
    match r {
        Ok(mut m) => {
            m.insert("ok".into(), true.into());
            Value::Object(m)
        }
        Err(e) => json!({"ok": false, "error": peng_report::error_json(&e)}),
    }
}

fn ok(pairs: Vec<(&str, Value)>) -> Value {
    let mut m = Map::new();
    for (k, v) in pairs {
        m.insert(k.into(), v);
    }
    result(Ok(m))
}

fn str_field<'a>(req: &'a Value, key: &str) -> Result<&'a str, String> {
    req.get(key)
        .and_then(Value::as_str)
        .ok_or_else(|| format!("missing string field {key:?}"))
}

fn b64_field(req: &Value, key: &str) -> Result<Vec<u8>, String> {
    decode_b64(str_field(req, key)?).ok_or_else(|| format!("field {key:?} is not valid base64"))
}

fn answer(req: &Value) -> Result<Value, String> {
    let kind = str_field(req, "kind")?;
    Ok(match kind {
        "filename" => match peng_core::parse_filename(str_field(req, "input")?) {
            Some(m) => ok(vec![
                ("match", true.into()),
                ("version", m.version.into()),
                ("name", m.name.into()),
                ("direction", m.direction.as_str().into()),
            ]),
            None => ok(vec![("match", false.into())]),
        },
        "checksum" => ok(vec![(
            "checksum",
            peng_core::checksum(&b64_field(req, "input_b64")?).into(),
        )]),
        "applied_at" => result(
            peng_core::parse_applied_at(str_field(req, "input")?)
                .map(|v| Map::from_iter([("value".to_owned(), Value::from(v))])),
        ),
        "empty" => ok(vec![(
            "empty",
            peng_core::is_effectively_empty(&b64_field(req, "input_b64")?).into(),
        )]),
        "validator" => result(
            peng_core::validate_migration_sql(
                str_field(req, "label")?,
                &b64_field(req, "input_b64")?,
            )
            .map(|()| Map::new()),
        ),
        "directive" => result(
            peng_core::foreign_keys_directive(
                str_field(req, "label")?,
                &b64_field(req, "input_b64")?,
            )
            .map(|off| Map::from_iter([("fk_off".to_owned(), Value::from(off))])),
        ),
        "dsn" => {
            let base = match req.get("base_dir") {
                None | Some(Value::Null) => None,
                Some(Value::String(s)) => Some(Path::new(s.as_str())),
                Some(_) => return Err("field \"base_dir\" must be a string".into()),
            };
            result(
                peng_core::normalize_dsn(str_field(req, "input")?, base)
                    .map(|d| Map::from_iter([("dsn".to_owned(), Value::from(d))])),
            )
        }
        "fk_encode" => {
            let values = req
                .get("values")
                .and_then(Value::as_array)
                .ok_or("missing array field \"values\"")?
                .iter()
                .map(fk_value)
                .collect::<Result<Vec<_>, _>>()?;
            ok(vec![(
                "encoded",
                peng_core::encode_fk_values(&values).into(),
            )])
        }
        "collect" => result(
            peng_core::collect(Path::new(str_field(req, "dir")?)).map(|ms| {
                let list: Vec<Value> = ms
                    .iter()
                    .map(|m| {
                        json!({
                            "version": m.version,
                            "name": m.name,
                            "up_label": m.up_label,
                            "down_label": m.down_label,
                            "up_sha256": peng_core::checksum(&m.up),
                            "down_sha256": peng_core::checksum(&m.down),
                        })
                    })
                    .collect();
                Map::from_iter([("migrations".to_owned(), Value::from(list))])
            }),
        ),
        other => return Err(format!("unknown kind {other:?}")),
    })
}

fn fk_value(v: &Value) -> Result<FkValue, String> {
    let ty = str_field(v, "type")?;
    Ok(match ty {
        "null" => FkValue::Null,
        "integer" => FkValue::Integer(
            str_field(v, "value")?
                .parse()
                .map_err(|e| format!("bad integer: {e}"))?,
        ),
        "real" => FkValue::Real(parse_go_float(str_field(v, "value")?)?),
        "text" => FkValue::Text(b64_field(v, "value_b64")?),
        "blob" => FkValue::Blob(b64_field(v, "value_b64")?),
        other => return Err(format!("unknown value type {other:?}")),
    })
}

/// The float spellings the corpus uses: decimal, and Go's `Inf`, `+Inf`,
/// `-Inf`, `NaN`.
fn parse_go_float(s: &str) -> Result<f64, String> {
    match s {
        "Inf" | "+Inf" => Ok(f64::INFINITY),
        "-Inf" => Ok(f64::NEG_INFINITY),
        "NaN" => Ok(f64::NAN),
        _ if s
            .bytes()
            .all(|b| b.is_ascii_digit() || b"+-.eE".contains(&b)) =>
        {
            s.parse().map_err(|e| format!("bad real {s:?}: {e}"))
        }
        _ => Err(format!("bad real {s:?}")),
    }
}

/// Standard base64 with padding (RFC 4648 section 4).
pub(crate) fn decode_b64(s: &str) -> Option<Vec<u8>> {
    fn val(c: u8) -> Option<u32> {
        Some(match c {
            b'A'..=b'Z' => c - b'A',
            b'a'..=b'z' => c - b'a' + 26,
            b'0'..=b'9' => c - b'0' + 52,
            b'+' => 62,
            b'/' => 63,
            _ => return None,
        } as u32)
    }
    let b = s.as_bytes();
    if !b.len().is_multiple_of(4) {
        return None;
    }
    let mut out = Vec::with_capacity(b.len() / 4 * 3);
    for (i, chunk) in b.chunks(4).enumerate() {
        let last = i == b.len() / 4 - 1;
        let pad = chunk.iter().rev().take_while(|&&c| c == b'=').count();
        if pad > 2 || (pad > 0 && !last) {
            return None;
        }
        let mut n = 0u32;
        for &c in &chunk[..4 - pad] {
            n = (n << 6) | val(c)?;
        }
        n <<= 6 * pad as u32;
        let bytes = [(n >> 16) as u8, (n >> 8) as u8, n as u8];
        out.extend_from_slice(&bytes[..3 - pad]);
    }
    Some(out)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn base64_round_trips() {
        assert_eq!(decode_b64("").unwrap(), b"");
        assert_eq!(decode_b64("Zg==").unwrap(), b"f");
        assert_eq!(decode_b64("Zm8=").unwrap(), b"fo");
        assert_eq!(decode_b64("Zm9v").unwrap(), b"foo");
        assert_eq!(decode_b64("77u/LS0=").unwrap(), b"\xef\xbb\xbf--");
        assert!(decode_b64("Zm9").is_none());
        assert!(decode_b64("Zg==Zg==").is_none());
        assert!(decode_b64("Z!==").is_none());
    }

    #[test]
    fn id_is_echoed_and_unknown_kind_is_usage() {
        let r = respond(&json!({"id": "x1", "kind": "nope"}));
        assert_eq!(r["id"], "x1");
        assert_eq!(r["ok"], false);
        assert_eq!(r["error"]["category"], "usage");
    }

    #[test]
    fn every_response_has_ok() {
        let r = respond(&json!({"kind": "checksum", "input_b64": ""}));
        assert_eq!(r["ok"], true);
        assert!(r.get("checksum").is_some());
    }
}
