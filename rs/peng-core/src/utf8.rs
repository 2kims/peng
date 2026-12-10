//! Byte-to-text conversion the way Go's `encoding/json` writes invalid
//! UTF-8 (contract section 2): one U+FFFD per byte that does not start a
//! valid sequence. Coordinator-owned.

/// Converts `b` to a `String`, replacing each byte that does not start a
/// valid UTF-8 sequence with U+FFFD, as Go's `utf8.DecodeRune` (size 1 on
/// error) and `encoding/json` do. `String::from_utf8_lossy` differs: it
/// replaces a whole maximal invalid subsequence with one U+FFFD.
pub fn go_lossy_utf8(b: &[u8]) -> String {
    let mut out = String::with_capacity(b.len());
    let mut rest = b;
    while !rest.is_empty() {
        match std::str::from_utf8(rest) {
            Ok(s) => {
                out.push_str(s);
                break;
            }
            Err(e) => {
                let (ok, bad) = rest.split_at(e.valid_up_to());
                // `ok` is valid UTF-8 by construction.
                out.push_str(std::str::from_utf8(ok).unwrap_or_default());
                out.push(char::REPLACEMENT_CHARACTER);
                rest = &bad[1..];
            }
        }
    }
    out
}

#[cfg(test)]
mod tests {
    use super::go_lossy_utf8;

    #[test]
    fn one_replacement_per_invalid_byte() {
        assert_eq!(go_lossy_utf8(b"a\xe2\x82x"), "a\u{fffd}\u{fffd}x");
        assert_eq!(go_lossy_utf8(b"\xed\xa0\x80"), "\u{fffd}\u{fffd}\u{fffd}");
        assert_eq!(go_lossy_utf8(b"\xc0\xaf"), "\u{fffd}\u{fffd}");
        assert_eq!(go_lossy_utf8("é€😀".as_bytes()), "é€😀");
        assert_eq!(go_lossy_utf8(b"\xf0\x9f\x98"), "\u{fffd}\u{fffd}\u{fffd}");
        assert_eq!(go_lossy_utf8(b""), "");
    }
}
