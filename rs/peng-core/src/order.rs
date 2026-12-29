//! The migration order file (contract 5.12), as Go's `internal/order`
//! reads it: the committed list that fixes the order every shared database
//! applies migrations in.

use std::collections::HashMap;
use std::path::Path;

use crate::{Category, Error, Migration, MigrationId};

/// The order file's name in a migrations directory.
pub const ORDER_FILE_NAME: &str = "order";

/// An order file as a source holds it.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct OrderFile {
    /// How messages name it: its path for a directory source.
    pub label: String,
    /// How messages name what holds the migrations.
    pub dir: String,
    pub content: Vec<u8>,
}

/// One line of an order file.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct OrderEntry {
    pub version: String,
    pub name: String,
    /// SHA-256 (hex) of the up body.
    pub checksum: String,
}

impl OrderEntry {
    /// `<version>_<name>`.
    pub fn id(&self) -> String {
        format!("{}_{}", self.version, self.name)
    }
}

/// A line that does not match the migrations.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct OrderMismatch {
    pub id: MigrationId,
    pub detail: &'static str,
}

fn fail(message: String) -> Error {
    Error::new(Category::MigrationOrder, message)
}

/// Reads `dir`'s order file. Something else with that name, such as a
/// directory, is not one.
pub(crate) fn read_dir(dir: &Path) -> Result<Option<OrderFile>, Error> {
    let (label, path) = crate::source::join_path(dir, ORDER_FILE_NAME);
    let err = |e: std::io::Error| {
        Error::new(
            Category::MigrationsDir,
            format!("read migration order file: {e}"),
        )
        .with(|f| f.path = Some(label.clone()))
    };
    match std::fs::metadata(&path) {
        Ok(md) if md.is_file() => {}
        Ok(_) => return Ok(None),
        Err(e) if crate::source::is_not_exist(&e) => return Ok(None),
        Err(e) => return Err(err(e)),
    }
    let content = std::fs::read(&path).map_err(err)?;
    Ok(Some(OrderFile {
        dir: crate::source::join_label(dir, "."),
        label,
        content,
    }))
}

/// Parses an order file (Go `order.Parse`): blank lines and lines starting
/// with `#` are ignored; anything else must be
/// `<version>_<name> sha256:<64 hex digits>`.
pub fn parse_order(label: &str, content: &[u8]) -> Result<Vec<OrderEntry>, Error> {
    let content = content.strip_prefix(b"\xef\xbb\xbf").unwrap_or(content);
    let mut out = Vec::new();
    let mut seen: HashMap<String, usize> = HashMap::new();
    for (i, line) in content.split(|&b| b == b'\n').enumerate() {
        let n = i + 1;
        let line = crate::empty::trim_space(line);
        if line.contains(&b'\r') {
            return Err(fail(format!(
                "{label}:{n}: carriage return inside a line; lines must end with a newline"
            )));
        }
        if line.is_empty() || line.starts_with(b"#") {
            continue;
        }
        let Some(e) = parse_line(line) else {
            return Err(fail(format!(
                "{label}:{n}: expected `<version>_<name> sha256:<64 hex digits>`, got {}",
                crate::gofmt::quote(line)
            )));
        };
        if let Some(first) = seen.insert(e.version.clone(), n) {
            return Err(fail(format!(
                "{label}:{n}: version {} is already on line {first}",
                e.version
            )));
        }
        out.push(e);
    }
    Ok(out)
}

fn parse_line(line: &[u8]) -> Option<OrderEntry> {
    let (id, checksum) = std::str::from_utf8(line).ok()?.split_once(" sha256:")?;
    let hex = |b: u8| matches!(b, b'0'..=b'9' | b'a'..=b'f');
    if checksum.len() != 64 || !checksum.bytes().all(hex) {
        return None;
    }
    let m = crate::filename::parse(&format!("{id}.up.sql"))?;
    Some(OrderEntry {
        version: m.version,
        name: m.name,
        checksum: checksum.to_owned(),
    })
}

/// The lines that do not match `migrations` (Go `Set.Mismatches`).
pub fn order_mismatches(entries: &[OrderEntry], migrations: &[Migration]) -> Vec<OrderMismatch> {
    let by_id: HashMap<(&str, &str), &Migration> = migrations
        .iter()
        .map(|m| ((m.version.as_str(), m.name.as_str()), m))
        .collect();
    let mut out = Vec::new();
    for e in entries {
        let detail = match by_id.get(&(e.version.as_str(), e.name.as_str())) {
            None => "in the order file, but its files are missing",
            Some(m) if m.up_checksum() == e.checksum => continue,
            Some(m) if crate::checksum(&crlf_to_lf(&m.up)) == e.checksum => {
                "its .up.sql has CRLF line endings, but had LF when it was added to the order file; if Git converts line endings at checkout, add `*.sql -text` to .gitattributes and check the files out again"
            }
            Some(_) => "its .up.sql changed after it was added to the order file",
        };
        out.push(OrderMismatch {
            id: MigrationId {
                version: e.version.clone(),
                name: e.name.clone(),
            },
            detail,
        });
    }
    out
}

fn crlf_to_lf(b: &[u8]) -> Vec<u8> {
    let mut out = Vec::with_capacity(b.len());
    for (i, &c) in b.iter().enumerate() {
        if c != b'\r' || b.get(i + 1) != Some(&b'\n') {
            out.push(c);
        }
    }
    out
}

/// The error for lines that do not match, `None` when all do.
pub fn order_mismatch_error(label: &str, mismatches: &[OrderMismatch]) -> Option<Error> {
    if mismatches.is_empty() {
        return None;
    }
    let ids: Vec<String> = mismatches
        .iter()
        .map(|m| format!("{}_{}", m.id.version, m.id.name))
        .collect();
    let parts: Vec<String> = ids
        .iter()
        .zip(mismatches)
        .map(|(id, m)| format!("{id}: {}", m.detail))
        .collect();
    Some(
        fail(format!(
            "the migrations do not match {label}: {}",
            parts.join("; ")
        ))
        .with(|f| f.migrations = ids),
    )
}

#[cfg(test)]
mod tests {
    use super::*;

    const SUM: &str = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855";

    fn message(content: &[u8]) -> String {
        let e = parse_order("m/order", content).unwrap_err();
        assert_eq!(e.category, Category::MigrationOrder);
        e.message
    }

    #[test]
    fn parses_like_go() {
        let text = format!("\u{feff}# c\r\n\n  2_b_c sha256:{SUM} \r\n1_a sha256:{SUM}");
        let got = parse_order("m/order", text.as_bytes()).unwrap();
        let ids: Vec<String> = got.iter().map(OrderEntry::id).collect();
        assert_eq!(ids, ["2_b_c", "1_a"]);
        assert_eq!(
            (got[0].version.as_str(), got[0].name.as_str()),
            ("2", "b_c")
        );
        assert!(parse_order("m/order", b"").unwrap().is_empty());
    }

    #[test]
    fn refuses_like_go() {
        for bad in [
            "<<<<<<< HEAD".to_owned(),
            "1_a".to_owned(),
            format!("1_a  sha256:{SUM}"),
            format!("1_a sha256:{}", SUM.to_uppercase()),
            format!("1_a sha256:{SUM}0"),
            format!("a sha256:{SUM}"),
        ] {
            assert_eq!(
                message(format!("\n{bad}\n").as_bytes()),
                format!(
                    "m/order:2: expected `<version>_<name> sha256:<64 hex digits>`, got {}",
                    crate::gofmt::quote(bad.as_bytes())
                )
            );
        }
        assert_eq!(
            message(format!("1_a sha256:{SUM}\n1_b sha256:{SUM}\n").as_bytes()),
            "m/order:2: version 1 is already on line 1"
        );
        assert_eq!(
            message(format!("1_a sha256:{SUM}\r2_b sha256:{SUM}\n").as_bytes()),
            "m/order:1: carriage return inside a line; lines must end with a newline"
        );
        assert!(message(b"\xff").ends_with(r#"got "\xff""#));
    }

    #[test]
    fn crlf_becomes_lf_only_in_pairs() {
        assert_eq!(crlf_to_lf(b"a\r\nb\rc\r\r\n"), b"a\nb\rc\r\n");
    }
}
