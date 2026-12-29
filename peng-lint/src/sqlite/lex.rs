//! A tokenizer and statement splitter for SQLite SQL.
//!
//! It follows SQLite's tokenizer where structure depends on it: `--` and
//! `/* */` comments, `'strings'`, quoted identifiers (`"x"`, `` `x` ``,
//! `[x]`), blob literals, parameters, and trigger bodies. A statement ends
//! at a top-level `;`; inside `CREATE [TEMP|TEMPORARY] TRIGGER`, semicolons
//! between the body's `BEGIN` and its `END` belong to the body, and
//! `CASE … END` inside the body nests, as in peng's validator
//! (`sqlite/validate.go`). Keywords fold ASCII only, as SQLite's do.

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Kind {
    Word,
    QuotedIdent,
    String,
    Number,
    Blob,
    Param,
    Punct,
    LineComment,
    BlockComment,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct Token {
    pub kind: Kind,
    pub start: usize,
    pub end: usize,
}

impl Token {
    pub fn text<'a>(&self, src: &'a str) -> &'a str {
        &src[self.start..self.end]
    }

    pub fn is_kw(&self, src: &str, kw: &str) -> bool {
        self.kind == Kind::Word && self.text(src).eq_ignore_ascii_case(kw)
    }

    pub fn is_punct(&self, src: &str, p: &str) -> bool {
        self.kind == Kind::Punct && self.text(src) == p
    }

    /// An identifier's value: quotes removed and doubled quotes undone.
    /// A single-quoted string counts, as SQLite accepts `'name'` where it
    /// expects a name in most places.
    pub fn name(&self, src: &str) -> Option<String> {
        let t = self.text(src);
        match self.kind {
            Kind::Word => Some(t.to_owned()),
            Kind::QuotedIdent | Kind::String => {
                let open = t.chars().next()?;
                let close = if open == '[' { ']' } else { open };
                let inner = t.strip_prefix(open)?.strip_suffix(close).unwrap_or(&t[1..]);
                Some(if open == '[' {
                    inner.to_owned()
                } else {
                    inner.replace(&format!("{close}{close}"), &close.to_string())
                })
            }
            _ => None,
        }
    }
}

#[derive(Debug, Clone)]
pub struct Statement {
    /// Byte span from the first significant token through the `;` (or the
    /// last token when the file ends without one).
    pub start: usize,
    pub end: usize,
    /// Significant tokens, without comments and without the final `;`.
    pub toks: Vec<Token>,
}

impl Statement {
    pub fn kw(&self, src: &str, i: usize, kw: &str) -> bool {
        self.toks.get(i).is_some_and(|t| t.is_kw(src, kw))
    }
}

#[derive(Debug, Default)]
pub struct Lexed {
    pub statements: Vec<Statement>,
    /// Every comment, in order: `(start, end)`.
    pub comments: Vec<Token>,
}

fn is_word_start(b: u8) -> bool {
    b.is_ascii_alphabetic() || b == b'_' || b >= 0x80
}

fn is_word_part(b: u8) -> bool {
    is_word_start(b) || b.is_ascii_digit() || b == b'$'
}

/// Tokenizes `src`. Never fails: an unterminated string, identifier or
/// comment runs to the end of the input, and an unknown byte is a
/// one-byte punctuation token (replay reports what SQLite thinks of it).
pub fn tokens(src: &str) -> Vec<Token> {
    let b = src.as_bytes();
    let mut out = Vec::new();
    let mut i = 0;
    while i < b.len() {
        let c = b[i];
        let start = i;
        let kind;
        if c.is_ascii_whitespace() {
            i += 1;
            continue;
        } else if c == b'-' && b.get(i + 1) == Some(&b'-') {
            while i < b.len() && b[i] != b'\n' {
                i += 1;
            }
            kind = Kind::LineComment;
        } else if c == b'/' && b.get(i + 1) == Some(&b'*') {
            i += 2;
            while i < b.len() && !(b[i] == b'*' && b.get(i + 1) == Some(&b'/')) {
                i += 1;
            }
            i = (i + 2).min(b.len());
            kind = Kind::BlockComment;
        } else if c == b'\'' || c == b'"' || c == b'`' {
            i = quoted(b, i, c);
            kind = if c == b'\'' {
                Kind::String
            } else {
                Kind::QuotedIdent
            };
        } else if c == b'[' {
            i += 1;
            while i < b.len() && b[i] != b']' {
                i += 1;
            }
            i = (i + 1).min(b.len());
            kind = Kind::QuotedIdent;
        } else if (c == b'x' || c == b'X') && b.get(i + 1) == Some(&b'\'') {
            i = quoted(b, i + 1, b'\'');
            kind = Kind::Blob;
        } else if c.is_ascii_digit() || (c == b'.' && b.get(i + 1).is_some_and(u8::is_ascii_digit))
        {
            i += 1;
            while i < b.len() {
                let d = b[i];
                let exponent_sign = (d == b'+' || d == b'-')
                    && matches!(b[i - 1], b'e' | b'E')
                    && !src[start..i].starts_with("0x");
                if !(d.is_ascii_alphanumeric() || d == b'_' || d == b'.' || exponent_sign) {
                    break;
                }
                i += 1;
            }
            kind = Kind::Number;
        } else if c == b'?' {
            i += 1;
            while i < b.len() && b[i].is_ascii_digit() {
                i += 1;
            }
            kind = Kind::Param;
        } else if matches!(c, b':' | b'@' | b'$') && b.get(i + 1).is_some_and(|&n| is_word_part(n))
        {
            i += 1;
            while i < b.len()
                && (is_word_part(b[i])
                    || (c == b'$' && b[i] == b':' && b.get(i + 1) == Some(&b':')))
            {
                i += if b[i] == b':' { 2 } else { 1 };
            }
            kind = Kind::Param;
        } else if is_word_start(c) {
            i += 1;
            while i < b.len() && is_word_part(b[i]) {
                i += 1;
            }
            kind = Kind::Word;
        } else {
            let rest = &src[i..];
            let n = ["->>", "->", "||", "<<", ">>", "<=", ">=", "==", "!=", "<>"]
                .iter()
                .find(|op| rest.starts_with(**op))
                .map_or_else(
                    || rest.chars().next().map_or(1, char::len_utf8),
                    |op| op.len(),
                );
            i += n;
            kind = Kind::Punct;
        }
        out.push(Token {
            kind,
            start,
            end: i,
        });
    }
    out
}

/// The end of a quoted run starting at `i` (the opening quote), where a
/// doubled quote is an escaped one. Unterminated: the end of input.
fn quoted(b: &[u8], i: usize, q: u8) -> usize {
    let mut j = i + 1;
    while j < b.len() {
        if b[j] == q {
            if b.get(j + 1) == Some(&q) {
                j += 2;
                continue;
            }
            return j + 1;
        }
        j += 1;
    }
    b.len()
}

/// Splits `src` into statements and collects its comments, exactly as
/// peng's validator does (`splitStatements` in sqlite/validate.go): inside
/// `CREATE [TEMP] TRIGGER`, the body runs from a BEGIN (outside any CASE)
/// to an END that stands where a body statement would start; any other
/// END is a CASE's or a column named "end". A word next to a `.` is a
/// name, never a keyword.
pub fn lex(src: &str) -> Lexed {
    let mut out = Lexed::default();
    let mut sig: Vec<Token> = Vec::new();
    for t in tokens(src) {
        if matches!(t.kind, Kind::LineComment | Kind::BlockComment) {
            out.comments.push(t);
        } else {
            sig.push(t);
        }
    }
    let is_keyword = |i: usize| {
        sig[i].kind == Kind::Word
            && !(i > 0 && sig[i - 1].is_punct(src, "."))
            && !sig.get(i + 1).is_some_and(|n| n.is_punct(src, "."))
    };

    let mut cur: Vec<Token> = Vec::new();
    let mut trigger = false;
    let mut in_body = false;
    let mut stmt_start = false;
    let mut depth = 0usize;
    let flush = |cur: &mut Vec<Token>, out: &mut Lexed, end: usize| {
        if let Some(first) = cur.first() {
            out.statements.push(Statement {
                start: first.start,
                end,
                toks: std::mem::take(cur),
            });
        }
    };
    for (i, &t) in sig.iter().enumerate() {
        let semi = t.is_punct(src, ";");
        if semi && (!trigger || !in_body) {
            flush(&mut cur, &mut out, t.end);
            trigger = false;
            in_body = false;
            stmt_start = false;
            depth = 0;
            continue;
        }
        cur.push(t);
        if cur.len() <= 4 && !trigger && is_create_trigger(src, &cur) {
            trigger = true;
        }
        if !trigger {
            continue;
        }
        if semi {
            stmt_start = true;
            continue;
        }
        let at_start = stmt_start;
        stmt_start = false;
        if !is_keyword(i) {
            continue;
        }
        let w = t.text(src);
        if w.eq_ignore_ascii_case("CASE") {
            depth += 1;
        } else if w.eq_ignore_ascii_case("BEGIN") {
            if !in_body && depth == 0 {
                in_body = true;
                stmt_start = true;
            }
        } else if w.eq_ignore_ascii_case("END") {
            if in_body && at_start && depth == 0 {
                in_body = false;
            } else {
                depth = depth.saturating_sub(1);
            }
        }
    }
    let end = cur.last().map_or(0, |t| t.end);
    flush(&mut cur, &mut out, end);
    out
}

/// `CREATE [TEMP|TEMPORARY] TRIGGER` at the start of `toks`, which are all
/// words (the engine's `isCreateTrigger`).
fn is_create_trigger(src: &str, toks: &[Token]) -> bool {
    if toks.iter().any(|t| t.kind != Kind::Word) {
        return false;
    }
    let w = |i: usize| toks.get(i).map(|t| t.text(src).to_ascii_uppercase());
    matches!(
        (w(0).as_deref(), w(1).as_deref(), w(2).as_deref()),
        (Some("CREATE"), Some("TRIGGER"), _)
            | (Some("CREATE"), Some("TEMP" | "TEMPORARY"), Some("TRIGGER"))
    )
}

#[cfg(test)]
mod tests {
    use super::*;

    fn stmts(src: &str) -> Vec<&str> {
        lex(src)
            .statements
            .iter()
            .map(|s| &src[s.start..s.end])
            .collect()
    }

    #[test]
    fn splits_at_top_level_semicolons() {
        let src = "CREATE TABLE a (x TEXT DEFAULT ';');\n-- c; d\nINSERT INTO a VALUES ('it''s;');/* ; */SELECT \"a;b\" FROM [x;y]";
        assert_eq!(
            stmts(src),
            [
                "CREATE TABLE a (x TEXT DEFAULT ';');",
                "INSERT INTO a VALUES ('it''s;');",
                "SELECT \"a;b\" FROM [x;y]"
            ]
        );
        assert_eq!(lex(src).comments.len(), 2);
    }

    #[test]
    fn trigger_bodies_with_case() {
        let src = "CREATE TEMP TRIGGER t AFTER INSERT ON a BEGIN\n  UPDATE a SET x = CASE WHEN 1 THEN 2 END;\n  DELETE FROM b;\nEND;\nCOMMIT;";
        let s = stmts(src);
        assert_eq!(s.len(), 2, "{s:?}");
        assert!(s[0].ends_with("END;"));
        assert_eq!(s[1], "COMMIT;");
    }

    #[test]
    fn tokens_and_names() {
        let src = "x'00ff' 1.5e-3 0x1F ?1 :name @n $v \"a\"\"b\" [c d] `e` 'f' ->> é";
        let toks = tokens(src);
        let kinds: Vec<Kind> = toks.iter().map(|t| t.kind).collect();
        assert_eq!(
            kinds,
            [
                Kind::Blob,
                Kind::Number,
                Kind::Number,
                Kind::Param,
                Kind::Param,
                Kind::Param,
                Kind::Param,
                Kind::QuotedIdent,
                Kind::QuotedIdent,
                Kind::QuotedIdent,
                Kind::String,
                Kind::Punct,
                Kind::Word
            ]
        );
        assert_eq!(toks[7].name(src).unwrap(), "a\"b");
        assert_eq!(toks[8].name(src).unwrap(), "c d");
    }

    #[test]
    fn unterminated_runs_to_end() {
        for src in ["SELECT 'abc", "SELECT \"x", "SELECT [x"] {
            let l = lex(src);
            assert_eq!(l.statements.len(), 1, "{src}");
            assert_eq!(l.statements[0].end, src.len(), "{src}");
        }
    }
}
