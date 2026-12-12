//! The `-- peng:foreign_keys` directive (contract 5.7; Go
//! `foreignKeysDirective` in `sqlite/foreign_keys.go`).

use crate::empty::trim_space;
use crate::faults::{self, Fault};
use crate::validate::BOM;
use crate::validate::fold::lower_is;
use crate::{Category, Error};

/// Contract 5.7, directive. Planted fault: `DirectiveLaterLine` accepts
/// the directive on any line.
///
/// The body, minus one leading BOM, is split on `\n`; each line is trimmed
/// with Go's `strings.TrimSpace` and blank lines are skipped. Only the first
/// non-blank line may hold the directive. `off` turns foreign keys off;
/// `on` is an explicit no-op and scanning continues for a misplaced
/// directive; any other value is an error.
pub(crate) fn foreign_keys_directive(label: &str, sql: &[u8]) -> Result<bool, Error> {
    Ok(foreign_keys_directive_mode(label, sql)? != FkMode::On)
}

/// What a body's `-- peng:foreign_keys` directive asks for (Go `fkMode`).
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum FkMode {
    /// No directive, or `on`.
    On,
    /// `off`: fail on new violations only.
    Off,
    /// `off-strict`: fail on any violation left before commit.
    OffStrict,
}

/// [`foreign_keys_directive`], telling `off` from `off-strict` (Go
/// `foreignKeysDirectiveMode`).
pub(crate) fn foreign_keys_directive_mode(label: &str, sql: &[u8]) -> Result<FkMode, Error> {
    let body = sql.strip_prefix(BOM).unwrap_or(sql);
    let mut first = true;
    for (i, line) in body.split(|&b| b == b'\n').enumerate() {
        let line = trim_space(line);
        if line.is_empty() {
            continue;
        }
        let Some(value) = directive_value(line) else {
            first = false;
            continue;
        };
        if !first && !faults::active(Fault::DirectiveLaterLine) {
            return Err(directive_error(
                label,
                i + 1,
                "the \"-- peng:foreign_keys off\" directive must be the first line of the file",
            ));
        }
        first = false;
        if lower_is(value, "off") {
            return Ok(FkMode::Off);
        }
        if lower_is(value, "off-strict") {
            return Ok(FkMode::OffStrict);
        }
        if !lower_is(value, "on") {
            return Err(directive_error(
                label,
                i + 1,
                &format!(
                    "unknown value {} in peng:foreign_keys directive (want off or off-strict)",
                    crate::go_quote(value)
                ),
            ));
        }
    }
    Ok(FkMode::On)
}

fn directive_error(label: &str, line: usize, message: &str) -> Error {
    Error::new(Category::Directive, format!("{label}:{line}: {message}")).with(|f| {
        f.file = Some(label.to_owned());
        f.line = Some(u32::try_from(line).unwrap_or(u32::MAX));
    })
}

/// Go RE2 `\s`: `[\t\n\f\r ]` (not `\v`).
fn is_re_space(b: u8) -> bool {
    matches!(b, b'\t' | b'\n' | 0x0C | b'\r' | b' ')
}

/// Go RE2 `\w` for `\b`: an ASCII letter, digit or `_`. Any non-ASCII rune,
/// and an invalid byte (decoded as U+FFFD), is not a word character.
fn is_re_word(b: u8) -> bool {
    b.is_ascii_alphanumeric() || b == b'_'
}

/// The captured value when `line` (already trimmed) matches Go's
/// `(?i)^--\s*peng:foreign_keys\b\s*(\S*)\s*$`, hand-written.
///
/// `(?i)` folds with Go's simple case folding: each literal letter matches
/// its ASCII pair, and also `k` matches the Kelvin sign U+212A and `s` the
/// long s U+017F. The literal ends in `s`, so `\b` after it depends on which
/// spelling matched: ASCII `s`/`S` is a word character (the next byte must
/// not be one), `ſ` is not (the next byte must be one), so
/// `-- peng:foreign_keyſoff` is a directive with value `off` and
/// `-- peng:foreign_keyſ off` is an ordinary comment, as in Go. `\s`, `\S`
/// and `\b` look at ASCII bytes only, so scanning bytes is exact: an ASCII
/// byte never occurs inside a multi-byte UTF-8 sequence. The trailing
/// `\s*$` needs no code: `TrimSpace` already removed every `\s` byte at the
/// end, so after the value (which stops at the first `\s` byte) only the
/// end of the line may follow.
fn directive_value(line: &[u8]) -> Option<&[u8]> {
    let mut rest = line.strip_prefix(b"--")?;
    rest = skip_re_space(rest);
    let mut word_before = false;
    for &c in b"peng:foreign_keys" {
        rest = if rest.first().map(u8::to_ascii_lowercase) == Some(c) {
            word_before = is_re_word(c);
            &rest[1..]
        } else if c == b'k' && rest.starts_with("\u{212A}".as_bytes()) {
            &rest[3..]
        } else if c == b's' && rest.starts_with("\u{17F}".as_bytes()) {
            word_before = false;
            &rest[2..]
        } else {
            return None;
        };
    }
    let word_after = rest.first().copied().is_some_and(is_re_word);
    if word_before == word_after {
        return None;
    }
    let value = skip_re_space(rest);
    if value.iter().any(|&b| is_re_space(b)) {
        return None;
    }
    Some(value)
}

fn skip_re_space(s: &[u8]) -> &[u8] {
    let n = s.iter().take_while(|&&b| is_re_space(b)).count();
    &s[n..]
}

#[cfg(test)]
mod tests {
    use super::*;

    fn directive(body: &str) -> Result<bool, Error> {
        foreign_keys_directive("m.up.sql", body.as_bytes())
    }

    fn message(body: &[u8]) -> String {
        foreign_keys_directive("m.up.sql", body)
            .unwrap_err()
            .message
    }

    /// Ported from Go `TestForeignKeysDirective_Parsing`.
    #[test]
    fn go_parsing_cases() {
        assert_eq!(directive("-- peng:foreign_keys off\nSELECT 1;"), Ok(true));
        assert_eq!(
            directive("\n\n  -- PENG:FOREIGN_KEYS OFF  \nSELECT 1;"),
            Ok(true)
        );
        assert_eq!(directive("--peng:foreign_keys off\nSELECT 1;"), Ok(true));
        assert_eq!(directive("-- peng:foreign_keys on\nSELECT 1;"), Ok(false));
        assert_eq!(directive("SELECT 1;"), Ok(false));
        assert_eq!(directive("-- just a comment\nSELECT 1;"), Ok(false));
        let e = directive("SELECT 1;\n-- peng:foreign_keys off\n").unwrap_err();
        assert_eq!(
            e.message,
            "m.up.sql:2: the \"-- peng:foreign_keys off\" directive must be the first line of the file"
        );
        assert_eq!(e.category, Category::Directive);
        assert_eq!(e.fields.file.as_deref(), Some("m.up.sql"));
        assert_eq!(e.fields.line, Some(2));
        assert_eq!(e.fields.what, None);
        let e = directive("-- peng:foreign_keys of\nSELECT 1;").unwrap_err();
        assert_eq!(e.category, Category::Directive);
        assert_eq!(e.fields.line, Some(1));
        assert!(e.message.contains("unknown value"), "{}", e.message);
    }

    #[test]
    fn unknown_value_message_quotes_like_go() {
        // Needs crate::go_quote (R-a2).
        assert_eq!(
            message(b"-- peng:foreign_keys of\nSELECT 1;"),
            "m.up.sql:1: unknown value \"of\" in peng:foreign_keys directive (want off or off-strict)"
        );
        assert_eq!(
            message(b"-- peng:foreign_keys"),
            "m.up.sql:1: unknown value \"\" in peng:foreign_keys directive (want off or off-strict)"
        );
        assert_eq!(
            message(b"\n\n-- peng:foreign_keys\x0boff"),
            "m.up.sql:3: unknown value \"\\voff\" in peng:foreign_keys directive (want off or off-strict)"
        );
        assert_eq!(
            message("-- peng:foreign_keys\u{a0}off".as_bytes()),
            "m.up.sql:1: unknown value \"\\u00a0off\" in peng:foreign_keys directive (want off or off-strict)"
        );
        assert_eq!(
            message(b"-- peng:foreign_keys off\xff"),
            "m.up.sql:1: unknown value \"off\\xff\" in peng:foreign_keys directive (want off or off-strict)"
        );
        assert_eq!(
            message(b"-- peng:foreign_keys \"x\\"),
            "m.up.sql:1: unknown value \"\\\"x\\\\\" in peng:foreign_keys directive (want off or off-strict)"
        );
    }

    #[test]
    fn first_non_blank_line_only() {
        // Blank and space-only lines before it are skipped; line numbers
        // count them.
        assert_eq!(
            directive(" \n\t\r\n\u{a0}\n-- peng:foreign_keys off"),
            Ok(true)
        );
        // "on" keeps scanning, so a later directive is still an error.
        let e = directive("-- peng:foreign_keys on\n\n-- peng:foreign_keys off").unwrap_err();
        assert_eq!(e.fields.line, Some(3));
        assert!(e.message.starts_with("m.up.sql:3: the "), "{}", e.message);
        let e = directive("-- x\n-- peng:foreign_keys on").unwrap_err();
        assert_eq!(e.fields.line, Some(2));
        // A later bad value is reported as misplaced, not as a bad value.
        let e = directive("SELECT 1;\n-- peng:foreign_keys maybe").unwrap_err();
        assert!(
            e.message.contains("must be the first line"),
            "{}",
            e.message
        );
        // After "off", later lines are not looked at.
        assert_eq!(
            directive("-- peng:foreign_keys off\n-- peng:foreign_keys x"),
            Ok(true)
        );
        // "on" then a later "on" is still misplaced.
        assert!(directive("-- peng:foreign_keys on\n-- peng:foreign_keys on").is_err());
        assert_eq!(directive("-- peng:foreign_keys ON\nSELECT 1;"), Ok(false));
        assert_eq!(directive(""), Ok(false));
        assert_eq!(directive("\n\n"), Ok(false));
    }

    #[test]
    fn bom_and_line_numbers() {
        // One leading BOM is stripped; a second one is part of the line
        // (not space for TrimSpace), so the line is not a directive.
        assert_eq!(directive("\u{feff}-- peng:foreign_keys off"), Ok(true));
        assert_eq!(
            directive("\u{feff}\u{feff}-- peng:foreign_keys off"),
            Ok(false)
        );
        assert_eq!(directive("\u{feff}\n-- peng:foreign_keys off"), Ok(true));
        let e = directive("\u{feff}\u{feff}\n-- peng:foreign_keys off").unwrap_err();
        assert_eq!(e.fields.line, Some(2));
        // Only "\n" ends a line: "\r" is trimmed, a lone "\r" is not a break.
        assert_eq!(directive("-- peng:foreign_keys off\r\nSELECT 1;"), Ok(true));
        assert_eq!(directive("SELECT 1;\r-- peng:foreign_keys off"), Ok(false));
    }

    #[test]
    fn regex_corners_match_go() {
        // Results checked against Go's regexp on these exact lines.
        let fk_off = |s: &[u8]| foreign_keys_directive("m", s);
        assert_eq!(fk_off(b"-- PENG:FOREIGN_KEYS OFF"), Ok(true));
        assert_eq!(fk_off(b"--\t\x0c\r peng:foreign_keys\t\x0c\roff"), Ok(true));
        assert_eq!(
            fk_off("-- peng:foreign_\u{212A}eys off".as_bytes()),
            Ok(true)
        );
        assert_eq!(fk_off("-- peng:foreign_keyſoff".as_bytes()), Ok(true));
        // Kelvin and long s fold only with k and s, nowhere else.
        assert_eq!(
            fk_off("-- \u{212A}eng:foreign_keys off".as_bytes()),
            Ok(false)
        );
        assert_eq!(
            fk_off("-- peng:\u{212A}oreign_keys off".as_bytes()),
            Ok(false)
        );
        assert_eq!(fk_off("-- ſeng:foreign_keys off".as_bytes()), Ok(false));
        assert_eq!(fk_off("-- peng:foreign_ſeys off".as_bytes()), Ok(false));
        assert_eq!(fk_off("-- peng:foreign_keyſ off".as_bytes()), Ok(false));
        assert_eq!(fk_off("-- peng:foreign_keyſ".as_bytes()), Ok(false));
        assert_eq!(fk_off(b"-- peng:foreign_keysoff"), Ok(false));
        assert_eq!(fk_off(b"-- peng:foreign_keys_off"), Ok(false));
        assert_eq!(fk_off(b"-- peng:foreign_keys9"), Ok(false));
        assert_eq!(fk_off("-- peng:foreİgn_keys off".as_bytes()), Ok(false));
        assert_eq!(fk_off("-- peng:foreıgn_keys off".as_bytes()), Ok(false));
        assert_eq!(fk_off(b"--\x0bpeng:foreign_keys off"), Ok(false));
        assert_eq!(fk_off(b"-- peng:foreign_keys off please"), Ok(false));
        assert_eq!(fk_off(b"- peng:foreign_keys off"), Ok(false));
        assert_eq!(fk_off(b"-- peng: foreign_keys off"), Ok(false));
        assert_eq!(fk_off(b"-- peng:foreign_key off"), Ok(false));
        assert_eq!(fk_off(b"-- peng:foreign_keyz off"), Ok(false));
        assert_eq!(fk_off(b"-- peng;foreign_keys off"), Ok(false));
        assert_eq!(fk_off(b"x-- peng:foreign_keys off"), Ok(false));
        // Trailing Unicode space and \v are trimmed first.
        assert_eq!(
            fk_off("-- peng:foreign_keys off\u{a0}\x0b".as_bytes()),
            Ok(true)
        );
        // A punctuation or non-ASCII byte right after the literal is a
        // boundary; the value takes it.
        assert!(fk_off(b"--peng:foreign_keys:off").is_err());
        assert!(fk_off(b"-- peng:foreign_keys\xc5").is_err());
        assert!(fk_off("-- peng:foreign_keys ſ".as_bytes()).is_err());
        assert!(fk_off(b"-- peng:foreign_keys\x00").is_err());
        assert!(fk_off(b"-- peng:foreign_keys\x0boff").is_err());
        assert!(fk_off("-- peng:foreign_keys\u{a0}off".as_bytes()).is_err());
        // The value folds with Go's ToLower: no non-ASCII rune lowers to
        // o, f or n.
        assert_eq!(fk_off(b"-- peng:foreign_keys oFf"), Ok(true));
        assert!(fk_off("-- peng:foreign_keys oﬀ".as_bytes()).is_err());
    }

    #[test]
    fn directive_value_captures() {
        assert_eq!(
            directive_value(b"-- peng:foreign_keys off"),
            Some(&b"off"[..])
        );
        assert_eq!(directive_value(b"--peng:foreign_keys"), Some(&b""[..]));
        assert_eq!(
            directive_value(b"-- peng:foreign_keys \xff"),
            Some(&b"\xff"[..])
        );
        assert_eq!(
            directive_value("-- peng:foreign_keyſoff".as_bytes()),
            Some(&b"off"[..])
        );
        assert_eq!(directive_value(b"-- peng:foreign_keys a b"), None);
        assert_eq!(directive_value(b"-- peng:foreign_keys a\tb"), None);
        assert_eq!(directive_value(b"-- peng:foreign_keys a\rb"), None);
        assert_eq!(directive_value(b"-- peng:foreign_keys a\x0cb"), None);
        assert_eq!(directive_value(b"-- peng:foreign_keys a\nb"), None);
        assert_eq!(directive_value(b"--"), None);
        assert_eq!(directive_value(b"-- peng:foreign_k"), None);
        assert!(is_re_word(b'a') && is_re_word(b'Z') && is_re_word(b'0') && is_re_word(b'_'));
        assert!(!is_re_word(b':') && !is_re_word(0xC5) && !is_re_word(b'$'));
        assert!(!is_re_space(0x0B) && is_re_space(0x0C) && is_re_space(b'\r'));
    }

    /// Contract 5.7: `off-strict` is accepted exactly as `off` is.
    #[test]
    fn off_strict() {
        let mode = |s: &str| foreign_keys_directive_mode("m", s.as_bytes());
        assert_eq!(
            mode("-- peng:foreign_keys off-strict\nSELECT 1;"),
            Ok(FkMode::OffStrict)
        );
        assert_eq!(
            mode("-- PENG:FOREIGN_KEYS OFF-STRICT"),
            Ok(FkMode::OffStrict)
        );
        assert_eq!(
            mode("\n  --peng:foreign_keys\tOff-Strict  \n"),
            Ok(FkMode::OffStrict)
        );
        assert_eq!(
            mode("\u{feff}-- peng:foreign_keys off-strict"),
            Ok(FkMode::OffStrict)
        );
        assert_eq!(
            mode("-- peng:foreign_keys off-str\u{130}ct"),
            Ok(FkMode::OffStrict)
        );
        assert_eq!(mode("-- peng:foreign_keys off"), Ok(FkMode::Off));
        assert_eq!(mode("-- peng:foreign_keys on"), Ok(FkMode::On));
        assert_eq!(mode("-- peng:foreign_keys off strict"), Ok(FkMode::On));
        assert_eq!(
            mode("-- peng:foreign_keys off-strict please"),
            Ok(FkMode::On)
        );
        assert_eq!(
            foreign_keys_directive("m", b"-- peng:foreign_keys off-strict"),
            Ok(true)
        );
        for v in [
            "off-strict2",
            "offstrict",
            "off_strict",
            "off-",
            "strict",
            "off-ſtrict",
        ] {
            let e = mode(&format!("-- peng:foreign_keys {v}")).unwrap_err();
            assert_eq!(
                e.message,
                format!(
                    "m:1: unknown value {} in peng:foreign_keys directive (want off or off-strict)",
                    crate::go_quote(v.as_bytes())
                )
            );
        }
        let e = mode("SELECT 1;\n-- peng:foreign_keys off-strict").unwrap_err();
        assert!(
            e.message.contains("must be the first line"),
            "{}",
            e.message
        );
    }
}
