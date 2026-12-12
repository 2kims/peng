//! The migration validator (contract 5.6; Go `sqlite/validate.go`).
//!
//! It rejects statements that cannot run inside the transaction peng wraps
//! around every migration: a user `COMMIT` would end peng's transaction
//! underneath it. Lexing ([`lex`]), statement splitting ([`split`]) and the
//! Go case mapping the keyword comparisons use ([`fold`]) mirror the Go code
//! byte for byte.

pub(crate) mod fold;
mod lex;
mod split;
#[cfg(test)]
mod tests;

use std::borrow::Cow;

use crate::Error;
use crate::faults::{self, Fault};
use fold::{lower_is, upper_is};
use lex::{Kind, Tok};

pub(crate) use lex::BOM;

/// Contract 5.6. Planted faults: `ValidatorSkipped` accepts everything;
/// `BomNotWhitespace` lexes a BOM as a word.
pub(crate) fn validate_migration_sql(label: &str, sql: &[u8]) -> Result<(), Error> {
    if faults::active(Fault::ValidatorSkipped) {
        return Ok(());
    }
    let toks = lex::lex(label, sql)?;
    for st in split::split_statements(&toks) {
        check_statement(label, st)?;
    }
    Ok(())
}

/// Why each rejected PRAGMA is rejected: it has no effect, or fails, inside
/// a transaction, or its effect would silently not apply to the migration.
/// `defer_foreign_keys` is checked separately.
const REJECTED_PRAGMAS: [(&str, &str); 9] = [
    (
        "foreign_keys",
        "it is a no-op inside a transaction; put `-- peng:foreign_keys off` on the first line instead",
    ),
    (
        "journal_mode",
        "the journal mode cannot be changed inside a transaction",
    ),
    (
        "synchronous",
        "the safety level cannot be changed inside a transaction",
    ),
    (
        "locking_mode",
        "the locking mode cannot be changed safely inside a transaction",
    ),
    (
        "temp_store",
        "temp_store cannot be changed inside a transaction",
    ),
    (
        "legacy_alter_table",
        "it would change ALTER TABLE semantics for the rest of the connection",
    ),
    (
        "auto_vacuum",
        "it only takes effect after VACUUM, which cannot run inside a transaction",
    ),
    (
        "page_size",
        "it only takes effect after VACUUM, which cannot run inside a transaction",
    ),
    (
        "writable_schema",
        "editing sqlite_schema directly is not supported in migrations",
    ),
];

const TX_CONTROL: &str = "peng runs every migration in its own transaction (with its bookkeeping row); remove the transaction control";
const ATTACH: &str = "databases cannot be attached or detached inside a transaction";

/// First words that reject a statement (compared after Go's
/// `strings.ToUpper`), with the reason.
const REJECTED_FIRST_WORDS: [(&str, &str); 9] = [
    ("BEGIN", TX_CONTROL),
    ("COMMIT", TX_CONTROL),
    ("END", TX_CONTROL),
    ("ROLLBACK", TX_CONTROL),
    ("SAVEPOINT", TX_CONTROL),
    ("RELEASE", TX_CONTROL),
    ("VACUUM", "VACUUM cannot run inside a transaction"),
    ("ATTACH", ATTACH),
    ("DETACH", ATTACH),
];

/// The spellings of a true boolean PRAGMA value, lower-cased and unquoted.
const ON_VALUES: [&str; 4] = ["on", "1", "true", "yes"];

/// `<label>:<line>: <what> is not allowed in a migration: <why>`.
fn reject(label: &str, t: &Tok<'_>, what: String, why: &str) -> Error {
    lex::validation_error(
        label,
        t.line,
        &format!("{what} is not allowed in a migration: {why}"),
    )
    .with(|f| f.what = Some(what))
}

/// Rejects one top-level statement if it is not allowed.
fn check_statement(label: &str, st: &[Tok<'_>]) -> Result<(), Error> {
    let Some(first) = st.first().filter(|t| t.kind == Kind::Word) else {
        return Ok(());
    };
    if let Some((kw, why)) = REJECTED_FIRST_WORDS
        .into_iter()
        .find(|(kw, _)| upper_is(first.text, kw))
    {
        return Err(reject(label, first, kw.to_owned(), why));
    }
    if !upper_is(first.text, "PRAGMA") {
        return Ok(());
    }
    let Some((name, idx)) = pragma_name(st) else {
        return Ok(());
    };
    let name_tok = &st[idx];
    if let Some((key, why)) = REJECTED_PRAGMAS
        .into_iter()
        .find(|(k, _)| lower_is(&name, k))
    {
        return Err(reject(label, name_tok, format!("PRAGMA {key}"), why));
    }
    if lower_is(&name, "defer_foreign_keys") {
        let on = pragma_value(&st[idx + 1..])
            .is_some_and(|v| ON_VALUES.into_iter().any(|on| lower_is(&v, on)));
        if !on {
            let text: Vec<u8> = st[idx + 1..].iter().flat_map(|t| t.text).copied().collect();
            return Err(reject(
                label,
                name_tok,
                format!("PRAGMA defer_foreign_keys {}", go_json_string(&text)),
                "only `PRAGMA defer_foreign_keys = ON` is allowed (it lasts until the migration's transaction ends)",
            ));
        }
    }
    Ok(())
}

/// The unquoted (not yet lower-cased) name of a PRAGMA statement and its
/// token's index, skipping a schema qualifier (`PRAGMA main.foreign_keys`)
/// when the third token is `.` and there are at least four tokens. `None`
/// when there is no name token or it cannot be a name (Go's `""`, which
/// matches nothing).
fn pragma_name<'a>(st: &[Tok<'a>]) -> Option<(Cow<'a, [u8]>, usize)> {
    let idx = if st.len() >= 4 && st[2].is_punct(b'.') {
        3
    } else {
        1
    };
    let t = st.get(idx).filter(|t| t.is_name())?;
    Some((value(t), idx))
}

/// The value of a PRAGMA whose tokens after the name are `rest`: the `v` of
/// `= v` or `(v)`, unquoted, when `v` is a name, a string, a number, a
/// parameter or a blob. `None` for any other shape, including no value.
fn pragma_value<'a>(rest: &[Tok<'a>]) -> Option<Cow<'a, [u8]>> {
    let v = match rest {
        [eq, v] if eq.is_punct(b'=') => v,
        [open, v, close] if open.is_punct(b'(') && close.is_punct(b')') => v,
        _ => return None,
    };
    (v.is_name() || v.kind == Kind::Other).then(|| value(v))
}

/// A quoted identifier or string literal without its quotes, doubled quotes
/// unescaped (`[x]` has no escape); any other token's text as it is.
fn value<'a>(t: &Tok<'a>) -> Cow<'a, [u8]> {
    if !matches!(t.kind, Kind::QuotedIdent | Kind::Str) {
        return Cow::Borrowed(t.text);
    }
    // A closed literal is at least its two quotes.
    let quote = t.text[0];
    let inner = &t.text[1..t.text.len() - 1];
    if quote == b'[' {
        return Cow::Borrowed(inner);
    }
    // Go strings.ReplaceAll(inner, qq, q): left to right, non-overlapping.
    let mut out = Vec::with_capacity(inner.len());
    let mut i = 0;
    while i < inner.len() {
        out.push(inner[i]);
        i += if inner[i] == quote && inner.get(i + 1) == Some(&quote) {
            2
        } else {
            1
        };
    }
    Cow::Owned(out)
}

/// The text Go's `encoding/json` writes for a Go string holding these
/// bytes: valid UTF-8 as is, each invalid byte as U+FFFD. Messages are
/// byte strings in Go; this is what the oracle's JSON (and so the corpus)
/// holds for one with invalid UTF-8.
fn go_json_string(bytes: &[u8]) -> String {
    let mut s = String::with_capacity(bytes.len());
    for chunk in bytes.utf8_chunks() {
        s.push_str(chunk.valid());
        s.extend(chunk.invalid().iter().map(|_| char::REPLACEMENT_CHARACTER));
    }
    s
}
