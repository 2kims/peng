//! Go's `strings.ToUpper` and `strings.ToLower`, as far as comparing their
//! result with an ASCII word needs.
//!
//! Go maps each rune with `unicode.ToUpper`/`ToLower` (simple case
//! mapping, Unicode 15.0.0 in Go 1.26) and turns every invalid UTF-8 byte
//! into U+FFFD. The result can only equal an ASCII word when every rune
//! maps to ASCII. Besides ASCII itself, exactly four runes do (checked over
//! every rune with Go 1.26): `ToUpper` maps `ı` (U+0131) to `I` and `ſ`
//! (U+017F) to `S`; `ToLower` maps `İ` (U+0130) to `i` and the Kelvin sign
//! `K` (U+212A) to `k`. So `commıt` is a `COMMIT` and `PRAGMA foreİgn_keys`
//! names `foreign_keys`, in Go and here.

/// Go's `strings.ToUpper(word) == upper`, for an ASCII `upper`.
pub(crate) fn upper_is(word: &[u8], upper: &str) -> bool {
    maps_to(word, upper.as_bytes(), go_upper)
}

/// Go's `strings.ToLower(word) == lower`, for an ASCII `lower`.
pub(crate) fn lower_is(word: &[u8], lower: &str) -> bool {
    maps_to(word, lower.as_bytes(), go_lower)
}

/// `unicode.ToUpper(c)` when it is ASCII.
fn go_upper(c: char) -> Option<u8> {
    match c {
        '\u{131}' => Some(b'I'),
        '\u{17F}' => Some(b'S'),
        _ => ascii(c).map(|b| b.to_ascii_uppercase()),
    }
}

/// `unicode.ToLower(c)` when it is ASCII.
fn go_lower(c: char) -> Option<u8> {
    match c {
        '\u{130}' => Some(b'i'),
        '\u{212A}' => Some(b'k'),
        _ => ascii(c).map(|b| b.to_ascii_lowercase()),
    }
}

fn ascii(c: char) -> Option<u8> {
    u8::try_from(c).ok().filter(u8::is_ascii)
}

/// Whether mapping every rune of `word` gives exactly `target` (ASCII).
/// Invalid UTF-8 never does: Go maps it to U+FFFD.
fn maps_to(word: &[u8], target: &[u8], map: fn(char) -> Option<u8>) -> bool {
    let Ok(word) = std::str::from_utf8(word) else {
        return false;
    };
    let mut want = target.iter();
    for c in word.chars() {
        match map(c) {
            Some(b) if want.next() == Some(&b) => {}
            _ => return false,
        }
    }
    want.next().is_none()
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn ascii_case_insensitive() {
        assert!(upper_is(b"commit", "COMMIT"));
        assert!(upper_is(b"CoMmIt", "COMMIT"));
        assert!(upper_is(b"COMMIT", "COMMIT"));
        assert!(!upper_is(b"COMMITS", "COMMIT"));
        assert!(!upper_is(b"COMMI", "COMMIT"));
        assert!(!upper_is(b"", "COMMIT"));
        assert!(upper_is(b"", ""));
        assert!(lower_is(b"FOREIGN_KEYS", "foreign_keys"));
        assert!(lower_is(b"on", "on"));
        assert!(!lower_is(b"onn", "on"));
        assert!(!lower_is(b"o", "on"));
    }

    #[test]
    fn go_maps_four_non_ascii_runes_to_ascii() {
        // strings.ToUpper("commıt") == "COMMIT", strings.ToUpper("ſavepoint") == "SAVEPOINT".
        assert!(upper_is("commıt".as_bytes(), "COMMIT"));
        assert!(upper_is("ſavepoint".as_bytes(), "SAVEPOINT"));
        // strings.ToLower("FOREİGN_KEYS") == "foreign_keys"; Kelvin sign → k.
        assert!(lower_is("FOREİGN_KEYS".as_bytes(), "foreign_keys"));
        assert!(lower_is("foreign_\u{212A}eys".as_bytes(), "foreign_keys"));
        // The other directions keep the rune: ToUpper(İ) = İ, ToUpper(K) = K,
        // ToLower(ı) = ı, ToLower(ſ) = ſ.
        assert!(!upper_is("BEGİN".as_bytes(), "BEGIN"));
        assert!(!upper_is("\u{212A}EY".as_bytes(), "KEY"));
        assert!(!lower_is("foreıgn_keys".as_bytes(), "foreign_keys"));
        assert!(!lower_is("ſynchronous".as_bytes(), "synchronous"));
        // Full case mapping is not used: ToUpper(ß) = ß, not "SS".
        assert!(!upper_is("ß".as_bytes(), "SS"));
        assert!(!upper_is("é".as_bytes(), "E"));
        assert!(!lower_is("É".as_bytes(), "e"));
    }

    #[test]
    fn invalid_utf8_never_matches() {
        assert!(!upper_is(b"COMMIT\xff", "COMMIT"));
        assert!(!upper_is(b"\xffCOMMIT", "COMMIT"));
        assert!(!lower_is(b"o\xc4", "on"));
        // A lone U+FFFD is valid UTF-8 and still not ASCII.
        assert!(!upper_is("\u{FFFD}".as_bytes(), "?"));
    }
}
