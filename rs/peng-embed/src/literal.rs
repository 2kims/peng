//! Reads the value of a string literal from its source text (what
//! `proc_macro::Literal::to_string` returns), without `syn`.
//!
//! Only plain string literals are accepted: `"…"` with any escape the
//! language allows, and raw strings `r"…"` / `r#"…"#`. Byte strings,
//! C strings, characters, numbers and suffixed literals are rejected.

/// The value of the string literal written as `src`, or why it is not one.
pub(crate) fn string_value(src: &str) -> Result<String, String> {
    if let Some(rest) = src.strip_prefix('"') {
        return cooked(rest);
    }
    if let Some(rest) = src.strip_prefix('r') {
        return raw(rest);
    }
    let kind = if src.starts_with("b\"") || src.starts_with("br") {
        "a byte string literal"
    } else if src.starts_with("c\"") || src.starts_with("cr") {
        "a C string literal"
    } else if src.starts_with("b'") || src.starts_with('\'') {
        "a character literal"
    } else {
        "a non-string literal"
    };
    Err(format!("expected a string literal, found {kind} `{src}`"))
}

/// Raw string body after the `r`: `#…#"…"#…#` with no escapes.
fn raw(rest: &str) -> Result<String, String> {
    let hashes = rest.bytes().take_while(|&b| b == b'#').count();
    let fence = &rest[..hashes];
    let body = rest[hashes..]
        .strip_prefix('"')
        .ok_or_else(|| format!("malformed raw string literal `r{rest}`"))?;
    let end = body
        .find(&format!("\"{fence}"))
        .ok_or_else(|| format!("malformed raw string literal `r{rest}`"))?;
    let suffix = &body[end + 1 + hashes..];
    no_suffix(suffix)?;
    Ok(body[..end].to_owned())
}

/// Cooked string body after the opening quote: unescapes up to the closing
/// quote, which must end the literal.
fn cooked(rest: &str) -> Result<String, String> {
    let mut out = String::new();
    let mut chars = rest.chars();
    while let Some(c) = chars.next() {
        match c {
            '"' => {
                no_suffix(chars.as_str())?;
                return Ok(out);
            }
            '\\' => escape(&mut chars, &mut out)?,
            c => out.push(c),
        }
    }
    Err("unterminated string literal".to_owned())
}

/// One escape, after its backslash.
fn escape(chars: &mut std::str::Chars<'_>, out: &mut String) -> Result<(), String> {
    match chars.next() {
        Some('n') => out.push('\n'),
        Some('r') => out.push('\r'),
        Some('t') => out.push('\t'),
        Some('\\') => out.push('\\'),
        Some('0') => out.push('\0'),
        Some('\'') => out.push('\''),
        Some('"') => out.push('"'),
        Some('x') => {
            let hex: String = chars.by_ref().take(2).collect();
            match u8::from_str_radix(&hex, 16) {
                Ok(b) if hex.len() == 2 && b <= 0x7f => out.push(char::from(b)),
                _ => return Err(format!("invalid escape `\\x{hex}` in string literal")),
            }
        }
        Some('u') => {
            let bad = || "invalid unicode escape in string literal".to_owned();
            if chars.next() != Some('{') {
                return Err(bad());
            }
            let mut hex = String::new();
            loop {
                match chars.next() {
                    Some('}') => break,
                    Some('_') => {}
                    Some(c) if c.is_ascii_hexdigit() => hex.push(c),
                    _ => return Err(bad()),
                }
            }
            if hex.is_empty() || hex.len() > 6 {
                return Err(bad());
            }
            let c = u32::from_str_radix(&hex, 16)
                .ok()
                .and_then(char::from_u32)
                .ok_or_else(bad)?;
            out.push(c);
        }
        Some('\n') => {
            // Line continuation: skip the newline and leading whitespace.
            let rest = chars.as_str();
            let trimmed = rest.trim_start_matches([' ', '\t', '\n', '\r']);
            *chars = trimmed.chars();
        }
        Some(c) => return Err(format!("unknown escape `\\{c}` in string literal")),
        None => return Err("unterminated string literal".to_owned()),
    }
    Ok(())
}

fn no_suffix(suffix: &str) -> Result<(), String> {
    if suffix.is_empty() {
        Ok(())
    } else {
        Err(format!(
            "string literal suffix `{suffix}` is not allowed here"
        ))
    }
}

#[cfg(test)]
mod tests {
    use super::string_value;

    #[test]
    fn plain_and_escaped() {
        assert_eq!(string_value(r#""migrations""#).unwrap(), "migrations");
        assert_eq!(string_value(r#""""#).unwrap(), "");
        assert_eq!(
            string_value(r#""a\tb\nc\rd\\e\0f\'g\"h""#).unwrap(),
            "a\tb\nc\rd\\e\0f'g\"h"
        );
        assert_eq!(string_value(r#""\x6d\x7F""#).unwrap(), "m\x7f");
        assert_eq!(string_value(r#""\u{6d}\u{1_F600}""#).unwrap(), "m\u{1F600}");
        assert_eq!(string_value("\"a\\\n   \t b\"").unwrap(), "ab");
        assert_eq!(string_value("\"é/ü\"").unwrap(), "é/ü");
    }

    #[test]
    fn raw_strings() {
        assert_eq!(string_value(r#"r"a\b""#).unwrap(), r"a\b");
        assert_eq!(string_value(r##"r#"a"b"#"##).unwrap(), r#"a"b"#);
        assert_eq!(string_value(r###"r##"x"#y"##"###).unwrap(), r##"x"#y"##);
    }

    #[test]
    fn rejects_non_strings() {
        for (src, needle) in [
            (r#"b"m""#, "byte string"),
            (r#"br"m""#, "byte string"),
            (r#"c"m""#, "C string"),
            (r#"cr"m""#, "C string"),
            ("'m'", "character"),
            ("b'm'", "character"),
            ("12", "non-string"),
            ("1.5f32", "non-string"),
        ] {
            let err = string_value(src).unwrap_err();
            assert!(err.contains(needle), "{src}: {err}");
        }
    }

    #[test]
    fn rejects_suffixes_and_bad_escapes() {
        for (src, needle) in [
            (r#""m"x"#, "suffix `x`"),
            (r##"r#"m"#x"##, "suffix `x`"),
            (r#""\x80""#, "\\x80"),
            (r#""\xg1""#, "\\xg1"),
            (r#""\u{110000}""#, "unicode"),
            (r#""\u{}""#, "unicode"),
            (r#""\u{1234567}""#, "unicode"),
            (r#""\u12""#, "unicode"),
            (r#""\q""#, "unknown escape `\\q`"),
            (r#""abc"#, "unterminated"),
            (r#""abc\"#, "unterminated"),
            (r#"r#"abc""#, "malformed raw"),
            ("r#abc", "malformed raw"),
        ] {
            let err = string_value(src).unwrap_err();
            assert!(err.contains(needle), "{src}: {err}");
        }
    }
}
