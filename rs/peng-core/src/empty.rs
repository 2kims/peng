//! The empty-body check (contract 5.5 step 1; Go `isEffectivelyEmpty` in
//! `sqlite/migrate.go`) and Go's `strings.TrimSpace`, which the directive
//! uses too.

/// Contract 5.5 step 1: every line (split on `\n`) is blank or starts with
/// `--` after Go's `strings.TrimSpace`. A BOM is not space, so a file
/// holding only a BOM is not empty; neither is one holding only a block
/// comment.
pub(crate) fn is_effectively_empty(sql: &[u8]) -> bool {
    sql.split(|&b| b == b'\n').all(|line| {
        let line = trim_space(line);
        line.is_empty() || line.starts_with(b"--")
    })
}

/// The UTF-8 encodings of the runes Go's `unicode.IsSpace` accepts
/// (checked over every rune with Go 1.26, Unicode 15.0.0).
const SPACES: [&str; 25] = [
    " ", "\t", "\n", "\u{B}", "\u{C}", "\r", "\u{85}", "\u{A0}", "\u{1680}", "\u{2000}",
    "\u{2001}", "\u{2002}", "\u{2003}", "\u{2004}", "\u{2005}", "\u{2006}", "\u{2007}", "\u{2008}",
    "\u{2009}", "\u{200A}", "\u{2028}", "\u{2029}", "\u{202F}", "\u{205F}", "\u{3000}",
];

/// Go's `strings.TrimSpace`: drops leading and trailing runes for which
/// `unicode.IsSpace` holds. Invalid UTF-8 is never space; a space rune's
/// encoding always decodes as that rune in Go, at either end, so matching
/// encodings byte-wise is the same as Go's rune decoding.
pub(crate) fn trim_space(mut s: &[u8]) -> &[u8] {
    while let Some(sp) = SPACES.iter().find(|sp| s.starts_with(sp.as_bytes())) {
        s = &s[sp.len()..];
    }
    while let Some(sp) = SPACES.iter().find(|sp| s.ends_with(sp.as_bytes())) {
        s = &s[..s.len() - sp.len()];
    }
    s
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn empty_bodies() {
        for body in [
            &b""[..],
            b"\n",
            b"   \n\t\r\n",
            b"-- only a comment",
            b"-- a\n--b\n  -- c  \n\n",
            b"\x0b\x0c-- vertical tab and form feed are space",
            b"--",
            "\u{a0}-- after NBSP\n\u{3000}\u{2028}".as_bytes(),
            "\u{85}--\u{2000}".as_bytes(),
            b"-- \xff invalid UTF-8 inside a comment",
        ] {
            assert!(is_effectively_empty(body), "{body:?}");
        }
    }

    #[test]
    fn non_empty_bodies() {
        for body in [
            &b"SELECT 1;"[..],
            b"-- a\nSELECT 1;",
            b"/* only a block comment */",
            b"\xEF\xBB\xBF",
            b"\xEF\xBB\xBF-- BOM then comment",
            b"-",
            b"- - x",
            b";",
            b"\xff",
            "\u{200B}".as_bytes(), // ZERO WIDTH SPACE is not White_Space
            "\u{FEFF}\n".as_bytes(),
            "\u{180E}".as_bytes(), // MONGOLIAN VOWEL SEPARATOR: not space since Unicode 6.3
            b"\x00",
            b"\x1c", // ASCII FS: Go's IsSpace says no
        ] {
            assert!(!is_effectively_empty(body), "{body:?}");
        }
    }

    #[test]
    fn trim_space_like_go() {
        assert_eq!(trim_space(b"  a b  "), b"a b");
        assert_eq!(trim_space(b"\t\n\x0b\x0c\r a\r\x0c\x0b\n\t "), b"a");
        assert_eq!(trim_space(b""), b"");
        assert_eq!(trim_space(b" \t "), b"");
        assert_eq!(trim_space("\u{3000}\u{85}x\u{a0}\u{2029}".as_bytes()), b"x");
        assert_eq!(
            trim_space("\u{1680}\u{202f}\u{205f}x\u{2028}".as_bytes()),
            b"x"
        );
        for sp in SPACES {
            let s = format!("{sp}x{sp}");
            assert_eq!(trim_space(s.as_bytes()), b"x", "{sp:?}");
            assert_eq!(trim_space(sp.as_bytes()), b"", "{sp:?}");
        }
        // Invalid UTF-8 stops trimming, at either end; a truncated space
        // encoding is not a space.
        assert_eq!(trim_space(b" \xff a \xff "), b"\xff a \xff");
        assert_eq!(trim_space(b"\xc2 a \xc2"), b"\xc2 a \xc2");
        assert_eq!(trim_space(b"\x85a\x85"), b"\x85a\x85");
        assert_eq!(trim_space(b"\xe2\x80 a"), b"\xe2\x80 a");
        // Interior spaces are kept; BOM and ZWSP are not space.
        assert_eq!(
            trim_space("\u{feff} a\u{a0}b \u{200b}".as_bytes()),
            "\u{feff} a\u{a0}b \u{200b}".as_bytes()
        );
        // A space encoding after an invalid lead byte still decodes (Go's
        // DecodeLastRuneInString backs up to the lead byte).
        assert_eq!(trim_space(b"a\xe2\xc2\xa0"), b"a\xe2");
    }
}
