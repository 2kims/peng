//! The validator's lexer (Go `lexSQL`, `sqlite/validate.go`): byte-oriented,
//! dropping whitespace and comments.

use crate::faults::{self, Fault};
use crate::{Category, Error};

/// A UTF-8 byte order mark.
pub(crate) const BOM: &[u8] = b"\xEF\xBB\xBF";

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub(super) enum Kind {
    /// Keyword or bare identifier.
    Word,
    /// `"x"`, `[x]` or `` `x` ``.
    QuotedIdent,
    /// `'x'`.
    Str,
    /// `;`, `.`, `(`, `)` and other one-byte operators.
    Punct,
    /// Numbers, parameters, blobs.
    Other,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub(super) struct Tok<'a> {
    pub(super) kind: Kind,
    pub(super) text: &'a [u8],
    /// 1-based line of the token's first byte.
    pub(super) line: usize,
}

impl Tok<'_> {
    pub(super) fn is_punct(&self, p: u8) -> bool {
        self.kind == Kind::Punct && self.text == [p]
    }

    /// A bare word, a quoted identifier or a string literal (SQLite accepts
    /// one as a name in many places).
    pub(super) fn is_name(&self) -> bool {
        matches!(self.kind, Kind::Word | Kind::QuotedIdent | Kind::Str)
    }
}

/// `<label>:<line>: <message>` as a `validation` error.
pub(super) fn validation_error(label: &str, line: usize, message: &str) -> Error {
    Error::new(Category::Validation, format!("{label}:{line}: {message}")).with(|f| {
        f.file = Some(label.to_owned());
        f.line = Some(u32::try_from(line).unwrap_or(u32::MAX));
    })
}

pub(super) fn is_word_start(c: u8) -> bool {
    c == b'_' || c.is_ascii_alphabetic() || c >= 0x80
}

pub(super) fn is_word_part(c: u8) -> bool {
    is_word_start(c) || c.is_ascii_digit() || c == b'$'
}

fn count_newlines(s: &[u8]) -> usize {
    s.iter().filter(|&&b| b == b'\n').count()
}

/// Tokenizes `sql`. An unterminated string, quoted identifier or blob is an
/// error; an unterminated block comment runs to the end of the input.
pub(super) fn lex<'a>(label: &str, sql: &'a [u8]) -> Result<Vec<Tok<'a>>, Error> {
    let bom_is_space = !faults::active(Fault::BomNotWhitespace);
    let mut toks = Vec::new();
    let mut line = 1usize;
    let n = sql.len();
    let mut i = 0;
    while i < n {
        let c = sql[i];
        match c {
            b'\n' => {
                line += 1;
                i += 1;
            }
            b' ' | b'\t' | b'\r' | 0x0C | 0x0B => i += 1,
            // A byte order mark between tokens is whitespace (SQLite skips
            // it), so "\u{FEFF}COMMIT" is a COMMIT. Inside a word it is part
            // of the word.
            _ if bom_is_space && sql[i..].starts_with(BOM) => i += BOM.len(),
            b'-' if sql.get(i + 1) == Some(&b'-') => {
                while i < n && sql[i] != b'\n' {
                    i += 1;
                }
            }
            b'/' if sql.get(i + 1) == Some(&b'*') => {
                let stop = match sql[i + 2..].windows(2).position(|w| w == b"*/") {
                    Some(end) => i + 2 + end + 2,
                    None => n,
                };
                line += count_newlines(&sql[i..stop]);
                i = stop;
            }
            b'\'' | b'"' | b'`' | b'[' => {
                let closer = if c == b'[' { b']' } else { c };
                let (start, start_line) = (i, line);
                i += 1;
                let mut closed = false;
                while i < n {
                    if sql[i] == b'\n' {
                        line += 1;
                    }
                    if sql[i] == closer {
                        // A doubled quote is an escaped quote ([...] has no
                        // escape).
                        if closer != b']' && sql.get(i + 1) == Some(&closer) {
                            i += 2;
                            continue;
                        }
                        i += 1;
                        closed = true;
                        break;
                    }
                    i += 1;
                }
                if !closed {
                    let what = if c == b'\'' {
                        "string literal"
                    } else {
                        "quoted identifier"
                    };
                    return Err(validation_error(
                        label,
                        start_line,
                        &format!("unterminated {what}"),
                    ));
                }
                let kind = if c == b'\'' {
                    Kind::Str
                } else {
                    Kind::QuotedIdent
                };
                toks.push(Tok {
                    kind,
                    text: &sql[start..i],
                    line: start_line,
                });
            }
            _ if is_word_start(c) => {
                let start = i;
                while i < n && is_word_part(sql[i]) {
                    i += 1;
                }
                // x'..' / X'..' is a blob literal, not a word. Newlines in
                // it are not counted (as in Go).
                if i - start == 1 && (c == b'x' || c == b'X') && sql.get(i) == Some(&b'\'') {
                    let Some(end) = sql[i + 1..].iter().position(|&b| b == b'\'') else {
                        return Err(validation_error(label, line, "unterminated blob literal"));
                    };
                    i += end + 2;
                    toks.push(Tok {
                        kind: Kind::Other,
                        text: &sql[start..i],
                        line,
                    });
                    continue;
                }
                toks.push(Tok {
                    kind: Kind::Word,
                    text: &sql[start..i],
                    line,
                });
            }
            b'0'..=b'9' => {
                let start = i;
                while i < n && (is_word_part(sql[i]) || sql[i] == b'.') {
                    i += 1;
                }
                toks.push(Tok {
                    kind: Kind::Other,
                    text: &sql[start..i],
                    line,
                });
            }
            b'?' | b':' | b'@' | b'$' => {
                let start = i;
                i += 1;
                while i < n && is_word_part(sql[i]) {
                    i += 1;
                }
                toks.push(Tok {
                    kind: Kind::Other,
                    text: &sql[start..i],
                    line,
                });
            }
            _ => {
                toks.push(Tok {
                    kind: Kind::Punct,
                    text: &sql[i..i + 1],
                    line,
                });
                i += 1;
            }
        }
    }
    Ok(toks)
}

#[cfg(test)]
mod tests {
    use super::*;

    fn kinds(sql: &[u8]) -> Vec<(Kind, Vec<u8>, usize)> {
        lex("m.sql", sql)
            .unwrap()
            .into_iter()
            .map(|t| (t.kind, t.text.to_vec(), t.line))
            .collect()
    }

    fn one(kind: Kind, text: &[u8], line: usize) -> (Kind, Vec<u8>, usize) {
        (kind, text.to_vec(), line)
    }

    fn err(sql: &[u8]) -> String {
        lex("m.sql", sql).unwrap_err().message
    }

    #[test]
    fn whitespace_and_lines() {
        assert_eq!(
            kinds(b" a\t\r\x0c\x0bb\nc\r\nd"),
            vec![
                one(Kind::Word, b"a", 1),
                one(Kind::Word, b"b", 1),
                one(Kind::Word, b"c", 2),
                one(Kind::Word, b"d", 3),
            ]
        );
        assert!(kinds(b"").is_empty());
        assert!(kinds(b" \n\t").is_empty());
    }

    #[test]
    fn bom_is_whitespace_between_tokens_and_part_of_a_word() {
        assert_eq!(
            kinds("\u{FEFF}a\u{FEFF}(\u{FEFF}\u{FEFF}b".as_bytes()),
            vec![
                one(Kind::Word, "a\u{FEFF}".as_bytes(), 1),
                one(Kind::Punct, b"(", 1),
                one(Kind::Word, b"b", 1),
            ]
        );
        // A truncated BOM is not a BOM: its bytes start a word.
        assert_eq!(
            kinds(b"\xEF\xBB a"),
            vec![one(Kind::Word, b"\xEF\xBB", 1), one(Kind::Word, b"a", 1)]
        );
    }

    #[test]
    fn comments() {
        assert_eq!(
            kinds(b"a -- x ' \" [\nb"),
            vec![one(Kind::Word, b"a", 1), one(Kind::Word, b"b", 2)]
        );
        assert_eq!(kinds(b"-- only"), vec![]);
        assert_eq!(
            kinds(b"a /* x\n\n */ b /**/ c"),
            vec![
                one(Kind::Word, b"a", 1),
                one(Kind::Word, b"b", 3),
                one(Kind::Word, b"c", 3),
            ]
        );
        // Unterminated block comment: runs to the end, no error.
        assert_eq!(kinds(b"a /* x\n COMMIT"), vec![one(Kind::Word, b"a", 1)]);
        // "/*/" does not close itself.
        assert_eq!(kinds(b"/*/ a */b"), vec![one(Kind::Word, b"b", 1)]);
        // A single '-' or '/' is punctuation.
        assert_eq!(
            kinds(b"- / -"),
            vec![
                one(Kind::Punct, b"-", 1),
                one(Kind::Punct, b"/", 1),
                one(Kind::Punct, b"-", 1),
            ]
        );
    }

    #[test]
    fn quoted() {
        assert_eq!(
            kinds(b"'a''b' \"c\"\"d\" `e``f` [g]]"),
            vec![
                one(Kind::Str, b"'a''b'", 1),
                one(Kind::QuotedIdent, b"\"c\"\"d\"", 1),
                one(Kind::QuotedIdent, b"`e``f`", 1),
                one(Kind::QuotedIdent, b"[g]", 1),
                one(Kind::Punct, b"]", 1),
            ]
        );
        // [ has no escape; ' inside " is plain.
        assert_eq!(kinds(b"[a'b]"), vec![one(Kind::QuotedIdent, b"[a'b]", 1)]);
        // Lines inside a literal are counted; the token keeps its start.
        assert_eq!(
            kinds(b"'a\nb' x"),
            vec![one(Kind::Str, b"'a\nb'", 1), one(Kind::Word, b"x", 2)]
        );
        // A doubled quote at the very end closes the literal once.
        assert_eq!(kinds(b"''"), vec![one(Kind::Str, b"''", 1)]);
    }

    #[test]
    fn unterminated() {
        assert_eq!(err(b"x\n'abc"), "m.sql:2: unterminated string literal");
        assert_eq!(err(b"'a''"), "m.sql:1: unterminated string literal");
        assert_eq!(err(b"\"a\n\nb"), "m.sql:1: unterminated quoted identifier");
        assert_eq!(err(b"`a"), "m.sql:1: unterminated quoted identifier");
        assert_eq!(err(b"\n[a"), "m.sql:2: unterminated quoted identifier");
        assert_eq!(err(b"\n\nx'ab"), "m.sql:3: unterminated blob literal");
        assert_eq!(err(b"X'"), "m.sql:1: unterminated blob literal");
        let e = lex("m.sql", b"\n'").unwrap_err();
        assert_eq!(e.category, Category::Validation);
        assert_eq!(e.fields.file.as_deref(), Some("m.sql"));
        assert_eq!(e.fields.line, Some(2));
        assert_eq!(e.fields.what, None);
    }

    #[test]
    fn words_numbers_params_blobs() {
        assert_eq!(
            kinds(b"_a$1 \x80\xff z9 1.5e3x.y 7 ?1 :a$ @b $c ? x'0\n1' X'' xy'a' x 'q'"),
            vec![
                one(Kind::Word, b"_a$1", 1),
                one(Kind::Word, b"\x80\xff", 1),
                one(Kind::Word, b"z9", 1),
                one(Kind::Other, b"1.5e3x.y", 1),
                one(Kind::Other, b"7", 1),
                one(Kind::Other, b"?1", 1),
                one(Kind::Other, b":a$", 1),
                one(Kind::Other, b"@b", 1),
                one(Kind::Other, b"$c", 1),
                one(Kind::Other, b"?", 1),
                // Blob newlines are not counted.
                one(Kind::Other, b"x'0\n1'", 1),
                one(Kind::Other, b"X''", 1),
                one(Kind::Word, b"xy", 1),
                one(Kind::Str, b"'a'", 1),
                one(Kind::Word, b"x", 1),
                one(Kind::Str, b"'q'", 1),
            ]
        );
        // The blob's uncounted newline shifts later lines (Go does the same).
        assert_eq!(
            kinds(b"x'\n' a\nb"),
            vec![
                one(Kind::Other, b"x'\n'", 1),
                one(Kind::Word, b"a", 1),
                one(Kind::Word, b"b", 2),
            ]
        );
        // A blob has no '' escape.
        assert_eq!(
            kinds(b"x'a''b'"),
            vec![one(Kind::Other, b"x'a'", 1), one(Kind::Str, b"'b'", 1)]
        );
        assert_eq!(
            kinds(b"a.b;(*)"),
            vec![
                one(Kind::Word, b"a", 1),
                one(Kind::Punct, b".", 1),
                one(Kind::Word, b"b", 1),
                one(Kind::Punct, b";", 1),
                one(Kind::Punct, b"(", 1),
                one(Kind::Punct, b"*", 1),
                one(Kind::Punct, b")", 1),
            ]
        );
    }

    #[test]
    fn token_predicates() {
        let t = |kind, text: &'static [u8]| Tok {
            kind,
            text,
            line: 1,
        };
        assert!(t(Kind::Punct, b";").is_punct(b';'));
        assert!(!t(Kind::Punct, b";").is_punct(b'.'));
        assert!(!t(Kind::Word, b";").is_punct(b';'));
        assert!(t(Kind::Word, b"a").is_name());
        assert!(t(Kind::QuotedIdent, b"[a]").is_name());
        assert!(t(Kind::Str, b"'a'").is_name());
        assert!(!t(Kind::Other, b"1").is_name());
        assert!(!t(Kind::Punct, b"(").is_name());
        assert!(is_word_start(b'_') && is_word_start(b'a') && is_word_start(b'Z'));
        assert!(is_word_start(0x80) && is_word_start(0xFF));
        assert!(!is_word_start(b'1') && !is_word_start(b'$') && !is_word_start(0x7F));
        assert!(is_word_part(b'1') && is_word_part(b'$') && is_word_part(b'a'));
        assert!(!is_word_part(b'.') && !is_word_part(b'-'));
    }
}
