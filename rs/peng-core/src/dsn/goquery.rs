//! Ports of the Go `net/url` functions `NormalizeDSN` and `Path` use, on
//! byte strings: `ParseQuery`, `Values.Encode`, `QueryEscape`,
//! `QueryUnescape` and `PathUnescape`. Error texts are Go's.

use std::collections::BTreeMap;

use crate::gofmt;

/// Go `url.Values`: keys sorted byte-wise (as `Encode` writes them),
/// values in insertion order.
pub(crate) type Values = BTreeMap<Vec<u8>, Vec<Vec<u8>>>;

/// Go `net/url`'s `defaultMaxParams` (`GODEBUG=urlmaxqueryparams` unset).
const MAX_PARAMS: usize = 10000;

/// Which unescaping rules apply.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub(crate) enum Mode {
    /// `QueryUnescape`: `+` is a space.
    QueryComponent,
    /// `PathUnescape`: `+` is itself.
    PathSegment,
}

fn unhex(c: u8) -> Option<u8> {
    match c {
        b'0'..=b'9' => Some(c - b'0'),
        b'a'..=b'f' => Some(c - b'a' + 10),
        b'A'..=b'F' => Some(c - b'A' + 10),
        _ => None,
    }
}

/// Go `url.unescape` for the query-component and path-segment modes.
pub(crate) fn unescape(s: &[u8], mode: Mode) -> Result<Vec<u8>, String> {
    let mut out = Vec::with_capacity(s.len());
    let mut i = 0;
    while i < s.len() {
        match s[i] {
            b'%' => {
                let hi = s.get(i + 1).copied().and_then(unhex);
                let lo = s.get(i + 2).copied().and_then(unhex);
                let (Some(hi), Some(lo)) = (hi, lo) else {
                    let bad = &s[i..s.len().min(i + 3)];
                    return Err(format!("invalid URL escape {}", gofmt::quote(bad)));
                };
                out.push(hi << 4 | lo);
                i += 3;
            }
            b'+' if mode == Mode::QueryComponent => {
                out.push(b' ');
                i += 1;
            }
            c => {
                out.push(c);
                i += 1;
            }
        }
    }
    Ok(out)
}

/// Go `url.ParseQuery`. Like Go, every segment is parsed and the error
/// reported is the last semicolon error if there is one, else the first
/// unescaping error.
pub(crate) fn parse_query(query: &[u8]) -> Result<Values, String> {
    if query.iter().filter(|&&c| c == b'&').count() + 1 > MAX_PARAMS {
        return Err("number of URL query parameters exceeded limit".to_owned());
    }
    let mut values = Values::new();
    let mut semicolon = false;
    let mut first_err: Option<String> = None;
    for segment in query.split(|&c| c == b'&') {
        if segment.contains(&b';') {
            semicolon = true;
            continue;
        }
        if segment.is_empty() {
            continue;
        }
        let (key, value) = match segment.iter().position(|&c| c == b'=') {
            Some(i) => (&segment[..i], &segment[i + 1..]),
            None => (segment, &b""[..]),
        };
        let parsed = unescape(key, Mode::QueryComponent)
            .and_then(|k| Ok((k, unescape(value, Mode::QueryComponent)?)));
        match parsed {
            Ok((k, v)) => values.entry(k).or_default().push(v),
            Err(e) => {
                first_err.get_or_insert(e);
            }
        }
    }
    if semicolon {
        return Err("invalid semicolon separator in query".to_owned());
    }
    match first_err {
        Some(e) => Err(e),
        None => Ok(values),
    }
}

/// Go `url.QueryEscape`.
pub(crate) fn query_escape(s: &[u8], out: &mut Vec<u8>) {
    const UPPER_HEX: &[u8; 16] = b"0123456789ABCDEF";
    for &c in s {
        match c {
            b'A'..=b'Z' | b'a'..=b'z' | b'0'..=b'9' | b'-' | b'.' | b'_' | b'~' => out.push(c),
            b' ' => out.push(b'+'),
            _ => out.extend_from_slice(&[
                b'%',
                UPPER_HEX[usize::from(c >> 4)],
                UPPER_HEX[usize::from(c & 15)],
            ]),
        }
    }
}

/// Go `url.Values.Encode`.
pub(crate) fn encode(values: &Values) -> Vec<u8> {
    let mut out = Vec::new();
    for (key, vs) in values {
        let mut escaped_key = Vec::new();
        query_escape(key, &mut escaped_key);
        for v in vs {
            if !out.is_empty() {
                out.push(b'&');
            }
            out.extend_from_slice(&escaped_key);
            out.push(b'=');
            query_escape(v, &mut out);
        }
    }
    out
}

/// Go `url.Values.Get`: the first value, or empty.
pub(crate) fn get<'a>(values: &'a Values, key: &[u8]) -> &'a [u8] {
    values
        .get(key)
        .and_then(|vs| vs.first())
        .map_or(&b""[..], Vec::as_slice)
}

#[cfg(test)]
mod tests {
    use super::*;

    fn values(pairs: &[(&str, &[&str])]) -> Values {
        pairs
            .iter()
            .map(|(k, vs)| {
                (
                    k.as_bytes().to_vec(),
                    vs.iter().map(|v| v.as_bytes().to_vec()).collect(),
                )
            })
            .collect()
    }

    #[test]
    fn unescape_matches_go() {
        let q = Mode::QueryComponent;
        let p = Mode::PathSegment;
        assert_eq!(unescape(b"a%20b+c", q).as_deref(), Ok(&b"a b c"[..]));
        assert_eq!(unescape(b"a%20b+c", p).as_deref(), Ok(&b"a b+c"[..]));
        assert_eq!(unescape(b"%41%2a%2A", p).as_deref(), Ok(&b"A**"[..]));
        assert_eq!(unescape(b"%ff", p).as_deref(), Ok(&b"\xff"[..]));
        assert_eq!(unescape(b"", p).as_deref(), Ok(&b""[..]));
        assert_eq!(
            unescape(b"%", p),
            Err(r#"invalid URL escape "%""#.to_owned())
        );
        assert_eq!(
            unescape(b"a%4", q),
            Err(r#"invalid URL escape "%4""#.to_owned())
        );
        assert_eq!(
            unescape(b"%zz", q),
            Err(r#"invalid URL escape "%zz""#.to_owned())
        );
        assert_eq!(
            unescape(b"%4g%", q),
            Err(r#"invalid URL escape "%4g""#.to_owned())
        );
        assert_eq!(
            unescape(b"%g4", q),
            Err(r#"invalid URL escape "%g4""#.to_owned())
        );
        assert_eq!(
            unescape("%€".as_bytes(), q),
            Err(r#"invalid URL escape "%\xe2\x82""#.to_owned())
        );
        // The first bad escape is reported even after a good one.
        assert_eq!(
            unescape(b"%20%2", q),
            Err(r#"invalid URL escape "%2""#.to_owned())
        );
    }

    #[test]
    fn parse_query_matches_go() {
        assert_eq!(parse_query(b""), Ok(Values::new()));
        assert_eq!(
            parse_query(b"b=2&a=1&b=3&&c&=x&d=&e=f=g&h+i=j%20k"),
            Ok(values(&[
                ("a", &["1"]),
                ("b", &["2", "3"]),
                ("c", &[""]),
                ("", &["x"]),
                ("d", &[""]),
                ("e", &["f=g"]),
                ("h i", &["j k"]),
            ]))
        );
        assert_eq!(
            parse_query(b"a=1;b=2"),
            Err("invalid semicolon separator in query".to_owned())
        );
        // A semicolon error wins over an earlier escape error.
        assert_eq!(
            parse_query(b"a=%zz&b;c"),
            Err("invalid semicolon separator in query".to_owned())
        );
        assert_eq!(
            parse_query(b"a=%zz&b=%y"),
            Err(r#"invalid URL escape "%zz""#.to_owned())
        );
        assert_eq!(
            parse_query(b"%x=1"),
            Err(r#"invalid URL escape "%x""#.to_owned())
        );
        let max = vec![b'&'; MAX_PARAMS - 1];
        assert_eq!(parse_query(&max), Ok(Values::new()));
        let over = vec![b'&'; MAX_PARAMS];
        assert_eq!(
            parse_query(&over),
            Err("number of URL query parameters exceeded limit".to_owned())
        );
    }

    #[test]
    fn encode_matches_go() {
        assert_eq!(encode(&Values::new()), b"");
        let v = values(&[
            ("_pragma", &["busy_timeout(5000)", "foreign_keys(1)"]),
            ("_txlock", &["immediate"]),
            ("a b", &["x y", "~-._*/?&=%"]),
            ("é", &["\u{0}"]),
        ]);
        assert_eq!(
            String::from_utf8(encode(&v)).expect("ascii"),
            "_pragma=busy_timeout%285000%29&_pragma=foreign_keys%281%29&_txlock=immediate\
             &a+b=x+y&a+b=~-._%2A%2F%3F%26%3D%25&%C3%A9=%00"
        );
        assert_eq!(get(&v, b"_txlock"), b"immediate");
        assert_eq!(get(&v, b"_pragma"), b"busy_timeout(5000)");
        assert_eq!(get(&v, b"missing"), b"");
        let mut every = Vec::new();
        query_escape(&(0..=255).collect::<Vec<u8>>(), &mut every);
        let unreserved = every.iter().filter(|&&c| c != b'%').count();
        // 66 unreserved bytes kept, space as '+', 189 escapes of two hex digits.
        assert_eq!(every.len(), 66 + 1 + 189 * 3);
        assert_eq!(unreserved, 66 + 1 + 189 * 2);
    }
}
