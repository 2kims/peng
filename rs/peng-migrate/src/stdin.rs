//! `--stdin` (issue #17): migrations as one JSON array on standard input,
//! the shape of peng-node's `MigrationInput[]`:
//! `[{"version", "name", "up" | "up_b64", "down" | "down_b64"}]`, or an
//! object `{"migrations": [...], "order": "..."}` with the content of the
//! migration order file (contract 5.12). String
//! bodies are their UTF-8 bytes; `*_b64` bodies are standard padded base64
//! of any bytes (contract 5.5: bodies are bytes). The list then goes
//! through the in-memory source (`MemorySource`), so ids, pairing, order
//! and checksums follow contract 5.2 as they do for peng-node, and labels
//! are `<version>_<name>.up.sql` / `.down.sql`.
//!
//! Input that cannot be read, is not JSON or has the wrong shape fails
//! with category `migrations_dir` (as a directory that cannot be read),
//! without a `path`.

use std::borrow::Cow;
use std::io::Read;
use std::sync::mpsc;
use std::time::Duration;

use peng_core::{Category, Error, Migration};
use peng_sqlite::CancelToken;
use serde_json::{Map, Value};

/// The migrations, and the content of their order file if given.
type Input = (Vec<Migration>, Option<String>);

/// Reads standard input to the end and parses it. A stop signal
/// (`cancel`) ends the wait for input with category `cancelled`: the stop
/// handler replaces the signals' default action and a blocked read
/// restarts after one, so the read runs on its own thread, which the
/// process's exit ends.
pub(crate) fn read(cancel: Option<&CancelToken>) -> Result<Input, Error> {
    let input = match cancel {
        None => read_all(),
        Some(token) => {
            let (tx, rx) = mpsc::channel();
            std::thread::spawn(move || {
                let _ = tx.send(read_all());
            });
            loop {
                if token.is_cancelled() {
                    return Err(Error::new(
                        Category::Cancelled,
                        "read migrations from stdin: context canceled",
                    ));
                }
                match rx.recv_timeout(Duration::from_millis(20)) {
                    Ok(input) => break input,
                    Err(mpsc::RecvTimeoutError::Timeout) => {}
                    Err(mpsc::RecvTimeoutError::Disconnected) => {
                        break Err(fail(
                            "read migrations from stdin: the reader stopped".to_owned(),
                        ));
                    }
                }
            }
        }
    }?;
    parse(&input)
}

fn read_all() -> Result<Vec<u8>, Error> {
    let mut input = Vec::new();
    std::io::stdin()
        .lock()
        .read_to_end(&mut input)
        .map_err(|e| fail(format!("read migrations from stdin: {e}")))?;
    Ok(input)
}

fn fail(msg: String) -> Error {
    Error::new(Category::MigrationsDir, msg)
}

/// Parses the JSON. Ids are not checked here: the in-memory source
/// checks them when it loads, as for peng-node.
pub(crate) fn parse(input: &[u8]) -> Result<Input, Error> {
    let doc: Value = serde_json::from_slice(input)
        .map_err(|e| fail(format!("parse migrations from stdin: {e}")))?;
    let (doc, order) = match doc {
        Value::Object(mut o) => {
            if let Some(k) = o.keys().find(|k| *k != "migrations" && *k != "order") {
                return Err(fail(format!("migrations on stdin: unknown field {k:?}")));
            }
            let order = string(&o, "order")
                .map_err(|msg| fail(format!("migrations on stdin: {msg}")))?
                .map(str::to_owned);
            (o.remove("migrations").unwrap_or_default(), order)
        }
        doc => (doc, None),
    };
    let Value::Array(items) = doc else {
        return Err(fail(
            "migrations on stdin must be a JSON array of \
             {\"version\", \"name\", \"up\" or \"up_b64\", \"down\" or \"down_b64\"}, \
             or an object with such an array as \"migrations\" and an \"order\""
                .to_owned(),
        ));
    };
    let list = items
        .iter()
        .enumerate()
        .map(|(i, item)| {
            let Value::Object(o) = item else {
                return Err(fail(format!(
                    "migrations on stdin: [{i}] must be an object"
                )));
            };
            migration(o).map_err(|msg| fail(format!("migrations on stdin: [{i}]: {msg}")))
        })
        .collect::<Result<_, _>>()?;
    Ok((list, order))
}

const FIELDS: [&str; 6] = ["version", "name", "up", "up_b64", "down", "down_b64"];

fn migration(o: &Map<String, Value>) -> Result<Migration, String> {
    if let Some(k) = o.keys().find(|k| !FIELDS.contains(&k.as_str())) {
        return Err(format!("unknown field {k:?}"));
    }
    let version = string(o, "version")?.ok_or("\"version\" must be a string")?;
    let name = string(o, "name")?.ok_or("\"name\" must be a string")?;
    let up = body(o, "up")?;
    let down = body(o, "down")?;
    // As peng-node's in-memory migrations (contract 5.2).
    let stem = format!("{version}_{name}");
    Ok(Migration {
        up_label: format!("{stem}.up.sql"),
        down_label: format!("{stem}.down.sql"),
        version: version.to_owned(),
        name: name.to_owned(),
        up: Cow::Owned(up),
        down: Cow::Owned(down),
    })
}

/// The string at `key`: `None` when absent, an error when not a string.
fn string<'a>(o: &'a Map<String, Value>, key: &str) -> Result<Option<&'a str>, String> {
    match o.get(key) {
        None => Ok(None),
        Some(Value::String(s)) => Ok(Some(s)),
        Some(_) => Err(format!("{key:?} must be a string")),
    }
}

/// The body given as exactly one of `key` (UTF-8) and `<key>_b64`.
fn body(o: &Map<String, Value>, key: &str) -> Result<Vec<u8>, String> {
    let b64_key = format!("{key}_b64");
    match (string(o, key)?, string(o, &b64_key)?) {
        (Some(s), None) => Ok(s.as_bytes().to_vec()),
        (None, Some(s)) => crate::stdio::decode_b64(s)
            .ok_or_else(|| format!("{b64_key:?} is not valid base64 (standard alphabet, padded)")),
        _ => Err(format!("give exactly one of {key:?} and {b64_key:?}")),
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn string_and_b64_bodies_are_the_same_bytes() {
        let a =
            parse(b"[{\"version\":\"1\",\"name\":\"a\",\"up\":\"\\u00e9\",\"down_b64\":\"/w==\"}]")
                .unwrap()
                .0;
        assert_eq!(a.len(), 1);
        assert_eq!(&*a[0].up, "é".as_bytes());
        assert_eq!(&*a[0].down, b"\xff");
        assert_eq!(a[0].up_label, "1_a.up.sql");
        assert_eq!(a[0].down_label, "1_a.down.sql");
    }

    #[test]
    fn an_object_carries_the_order() {
        let (list, order) = parse(br##"{"migrations":[],"order":"# x\n"}"##).unwrap();
        assert!(list.is_empty());
        assert_eq!(order.as_deref(), Some("# x\n"));
        assert_eq!(parse(br#"{"migrations":[]}"#).unwrap().1, None);
        assert_eq!(parse(b"[]").unwrap().1, None);
    }

    #[test]
    fn ids_are_left_to_the_source() {
        let a = parse(br#"[{"version":"x","name":"-","up":"","down":""}]"#)
            .unwrap()
            .0;
        assert_eq!((a[0].version.as_str(), a[0].name.as_str()), ("x", "-"));
    }

    #[test]
    fn shape_errors_are_migrations_dir() {
        for bad in [
            &b"nope"[..],
            b"{}",
            b"[null]",
            br#"[{"version":"1"}]"#,
            br#"{"order":""}"#,
            br#"{"migrations":[],"order":1}"#,
            br#"{"migrations":[],"ordre":""}"#,
        ] {
            let e = parse(bad).unwrap_err();
            assert_eq!(e.category, Category::MigrationsDir, "{bad:?}");
        }
    }
}
