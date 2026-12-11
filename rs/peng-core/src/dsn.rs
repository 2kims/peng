//! DSN normalization and parsing (task R-a2): a port of `NormalizeDSN` and
//! `Path` in `sqlite/dsn.go` (contract 5.9), and the parameters the Rust
//! engine honours itself (D-R8).
//!
//! Go strings are byte strings, so the work is done on bytes: a `file:`
//! path may percent-decode to bytes that are not UTF-8. The returned
//! `String` replaces each such byte with U+FFFD, as Go's `encoding/json`
//! does when the Go engine reports the DSN.

pub(crate) mod gopath;
mod goquery;

use std::path::Path;

use crate::{Category, Error, ParsedDsn, TxLock, gofmt};
use gopath::{NATIVE, Os};
use goquery::{Mode, Values};

/// Go `BusyTimeout.Milliseconds()`.
const BUSY_TIMEOUT_MS: u32 = 5000;

/// The accepted schemes, case-insensitive, tried in this order.
const SCHEMES: [&str; 6] = [
    "sqlite3://",
    "sqlite://",
    "sqlite3:",
    "sqlite:",
    "file://",
    "file:",
];

fn invalid(message: impl Into<String>) -> Error {
    Error::new(Category::DsnInvalid, message)
}

/// Contract 5.9, as reported: bytes that are not UTF-8 are replaced as
/// Go's `encoding/json` replaces them.
pub(crate) fn normalize(dsn: &str, base_dir: Option<&Path>) -> Result<String, Error> {
    normalize_bytes(dsn, base_dir).map(|b| crate::go_lossy_utf8(&b))
}

/// Contract 5.9, as Go's string holds it: on Unix a working directory or a
/// `%XX` escape that is not UTF-8 keeps its bytes, so the engine opens and
/// locks the file Go opens.
pub(crate) fn normalize_bytes(dsn: &str, base_dir: Option<&Path>) -> Result<Vec<u8>, Error> {
    let base = base_dir.filter(|b| !b.as_os_str().is_empty());
    let base = match base {
        Some(b) => gopath::from_path(b),
        None => getwd()?,
    };
    normalize_with(NATIVE, dsn, &base)
}

/// `NormalizeDSN` for a path flavor, with the base directory already
/// chosen (the working directory when the caller gave none).
fn normalize_with(os: Os, dsn: &str, base_dir: &[u8]) -> Result<Vec<u8>, Error> {
    let raw = dsn.trim_matches(is_go_space).as_bytes();
    if raw.is_empty() {
        return Err(invalid("peng/sqlite: empty DSN"));
    }
    let (path, query) = match raw.iter().position(|&c| c == b'?') {
        Some(i) => (&raw[..i], &raw[i + 1..]),
        None => (raw, &b""[..]),
    };
    let mut path = path.to_vec();
    if let Some(scheme) = SCHEMES
        .iter()
        .find(|s| go_lower_has_prefix(&path, s.as_bytes()))
    {
        let rest = &path[scheme.len()..];
        path = if scheme.starts_with("file:") {
            // file: DSNs are SQLite URIs, whose paths are percent-encoded.
            goquery::unescape(rest, Mode::PathSegment).map_err(|e| {
                invalid(format!(
                    "peng/sqlite: decode file: URI path {}: {e}",
                    gofmt::quote(rest)
                ))
            })?
        } else {
            rest.to_vec()
        };
    }
    if path.is_empty() {
        return Err(invalid(format!(
            "peng/sqlite: DSN {} has no database path",
            gofmt::quote(dsn.as_bytes())
        )));
    }
    if path.starts_with(b":memory:") {
        return Err(invalid(
            "peng/sqlite: in-memory databases are not supported (each connection would get its own empty database); use a file path",
        ));
    }
    let mut params = goquery::parse_query(query)
        .map_err(|e| invalid(format!("peng/sqlite: parse DSN parameters: {e}")))?;
    if goquery::get(&params, b"mode").eq_ignore_ascii_case(b"memory")
        || goquery::get(&params, b"vfs").eq_ignore_ascii_case(b"memdb")
    {
        return Err(invalid(
            "peng/sqlite: in-memory databases are not supported; use a file path",
        ));
    }
    params.remove(&b"mode"[..]);

    if !gopath::is_abs(os, &path) {
        path = gopath::join(os, &[base_dir, &path]);
    }
    path = gopath::clean(os, &path);
    // Resolve symlinks in the directory part; the file may not exist yet.
    if let Some(dir) = gopath::eval_symlinks(os, &gopath::dir(os, &path)) {
        path = gopath::join(os, &[&dir, &gopath::base(os, &path)]);
    }

    if !has_pragma(&params, b"busy_timeout") {
        add(
            &mut params,
            "_pragma",
            format!("busy_timeout({BUSY_TIMEOUT_MS})"),
        );
    }
    if !has_pragma(&params, b"foreign_keys") {
        add(&mut params, "_pragma", "foreign_keys(1)".to_owned());
    }
    if goquery::get(&params, b"_txlock").is_empty() {
        params.insert(b"_txlock".to_vec(), vec![b"immediate".to_vec()]);
    }
    let mut out = b"file:".to_vec();
    escape_path(&gopath::to_slash(os, &path), &mut out);
    out.push(b'?');
    out.extend_from_slice(&goquery::encode(&params));
    Ok(out)
}

/// Go `url.Values.Add`.
fn add(params: &mut Values, key: &str, value: String) {
    params
        .entry(key.as_bytes().to_vec())
        .or_default()
        .push(value.into_bytes());
}

/// Go `hasPragma`: a `_pragma` value whose trimmed, lower-cased text
/// starts with `name`.
fn has_pragma(params: &Values, name: &[u8]) -> bool {
    params.get(&b"_pragma"[..]).is_some_and(|vs| {
        vs.iter()
            .any(|v| go_lower_has_prefix(trim_space_start(v), name))
    })
}

/// Go `escapePath`: percent-encodes what SQLite's URI parser treats
/// specially in the path.
fn escape_path(p: &[u8], out: &mut Vec<u8>) {
    for &c in p {
        match c {
            b'%' => out.extend_from_slice(b"%25"),
            b'?' => out.extend_from_slice(b"%3F"),
            b'#' => out.extend_from_slice(b"%23"),
            _ => out.push(c),
        }
    }
}

/// Go `unicode.IsSpace` (what `strings.TrimSpace` trims).
fn is_go_space(c: char) -> bool {
    matches!(
        c,
        '\t' | '\n'
            | '\u{0b}'
            | '\u{0c}'
            | '\r'
            | ' '
            | '\u{85}'
            | '\u{a0}'
            | '\u{1680}'
            | '\u{2000}'
            ..='\u{200a}' | '\u{2028}' | '\u{2029}' | '\u{202f}' | '\u{205f}' | '\u{3000}'
    )
}

/// The runes of a Go string: `None` for each byte that is not part of
/// valid UTF-8 (Go decodes it as `RuneError`, width 1).
fn go_runes(s: &[u8]) -> impl Iterator<Item = Option<char>> + '_ {
    s.utf8_chunks().flat_map(|chunk| {
        chunk
            .valid()
            .chars()
            .map(Some)
            .chain(chunk.invalid().iter().map(|_| None))
    })
}

/// Go `strings.TrimLeftFunc(s, unicode.IsSpace)`.
fn trim_space_start(s: &[u8]) -> &[u8] {
    let mut rest = s;
    for r in go_runes(s) {
        match r {
            Some(c) if is_go_space(c) => rest = &rest[c.len_utf8()..],
            _ => break,
        }
    }
    rest
}

/// Whether Go's `strings.ToLower(s)` starts with the ASCII `prefix`. Go
/// lowers rune by rune with the simple case mapping, under which only
/// ASCII letters, U+0130 (to `i`) and U+212A, the Kelvin sign (to `k`),
/// become ASCII; every other rune stays non-ASCII and cannot match.
fn go_lower_has_prefix(s: &[u8], prefix: &[u8]) -> bool {
    let mut runes = go_runes(s);
    prefix.iter().all(|&want| {
        let lowered = match runes.next() {
            Some(Some('\u{130}')) => b'i',
            Some(Some('\u{212a}')) => b'k',
            Some(Some(c)) if c.is_ascii() => c.to_ascii_lowercase() as u8,
            _ => return false,
        };
        lowered == want
    })
}

/// Go `os.Getwd`. On Unix, Go returns `$PWD` when it is absolute and
/// names the working directory (so it may contain symlinks), else
/// `getcwd(3)`.
fn getwd() -> Result<Vec<u8>, Error> {
    let cwd = std::env::current_dir().map_err(|e| invalid(format!("getwd: {e}")))?;
    #[cfg(unix)]
    {
        use std::os::unix::fs::MetadataExt;
        if let Some(pwd) =
            std::env::var_os("PWD").filter(|p| p.as_encoded_bytes().starts_with(b"/"))
            && let (Ok(dot), Ok(d)) = (std::fs::metadata("."), std::fs::metadata(&pwd))
            && dot.dev() == d.dev()
            && dot.ino() == d.ino()
        {
            return Ok(gopath::from_path(Path::new(&pwd)));
        }
    }
    Ok(gopath::from_path(&cwd))
}

/// Contract 5.9, D-R8: the path as Go's `Path` returns it, the `_pragma`
/// values in the modernc driver's order and the `_txlock` mode.
pub(crate) fn parse_normalized(normalized: impl AsRef<[u8]>) -> Result<ParsedDsn, Error> {
    parse_normalized_with(NATIVE, normalized)
}

fn parse_normalized_with(os: Os, normalized: impl AsRef<[u8]>) -> Result<ParsedDsn, Error> {
    let normalized = normalized.as_ref();
    let Some(rest) = normalized.strip_prefix(b"file:") else {
        return Err(invalid(format!(
            "peng/sqlite: DSN is not normalized (want file:...): {}",
            gofmt::quote(normalized)
        )));
    };
    let (p, query) = match rest.iter().position(|&c| c == b'?') {
        Some(i) => (&rest[..i], &rest[i + 1..]),
        None => (rest, &b""[..]),
    };
    let decoded = goquery::unescape(p, Mode::PathSegment)
        .map_err(|e| invalid(format!("peng/sqlite: decode path: {e}")))?;
    let path = gopath::to_path(&gopath::from_slash(os, &decoded));

    let params = goquery::parse_query(query)
        .map_err(|e| invalid(format!("peng/sqlite: parse DSN parameters: {e}")))?;
    let mut pragmas = Vec::new();
    let mut later: Vec<(Vec<u8>, (String, String))> = Vec::new();
    let mut txlock = TxLock::Deferred;
    for (key, values) in &params {
        match key.as_slice() {
            b"_pragma" => {
                for v in values {
                    let pragma = parse_pragma(v)?;
                    let key = go_lower(v);
                    let key = trim_space_end(trim_space_start(&key)).to_vec();
                    if key.starts_with(b"busy_timeout") {
                        pragmas.push(pragma);
                    } else {
                        later.push((key, pragma));
                    }
                }
            }
            b"_txlock" => txlock = parse_txlock(goquery::get(&params, key))?,
            k if k.starts_with(b"_time_") => {}
            k if k.starts_with(b"_") => {
                return Err(invalid(format!(
                    "peng/sqlite: unsupported DSN parameter {}",
                    gofmt::quote(k)
                )));
            }
            // SQLite URI parameters (cache, immutable, vfs, ...): SQLite
            // reads them from the URI itself.
            _ => {}
        }
    }
    // modernc's applyQueryParams: busy_timeout values first, then the rest
    // sorted by their trimmed, lower-cased text. Go's sort.Slice is not
    // stable; here ties keep DSN order.
    later.sort_by(|a, b| a.0.cmp(&b.0));
    pragmas.extend(later.into_iter().map(|(_, p)| p));
    Ok(ParsedDsn {
        path,
        pragmas,
        txlock,
    })
}

/// A `_pragma` value `name(arg)`, as `(name, whole value)`: the name
/// trimmed and lower-cased, the value exactly as given (the engine runs
/// `pragma <whole value>`, as the Go driver does).
fn parse_pragma(v: &[u8]) -> Result<(String, String), Error> {
    let bad = || {
        invalid(format!(
            "peng/sqlite: unsupported _pragma value {} (want name(value))",
            gofmt::quote(v)
        ))
    };
    let text = std::str::from_utf8(v).map_err(|_| bad())?;
    let text = text.trim_matches(is_go_space);
    let (name, _) = text
        .strip_suffix(')')
        .and_then(|t| t.split_once('('))
        .ok_or_else(bad)?;
    let name = name.trim_matches(is_go_space);
    if name.is_empty()
        || !name
            .bytes()
            .all(|c| c.is_ascii_alphanumeric() || c == b'_' || c == b'.')
    {
        return Err(bad());
    }
    Ok((
        name.to_ascii_lowercase(),
        String::from_utf8_lossy(v).into_owned(),
    ))
}

/// Go `strings.ToLower`: rune by rune with the simple case mapping, so
/// U+0130 becomes `i` (one rune, not Rust's `i` + U+0307), and bytes that
/// are not UTF-8 become U+FFFD.
fn go_lower(s: &[u8]) -> Vec<u8> {
    let mut out = String::with_capacity(s.len());
    for r in go_runes(s) {
        match r {
            Some('\u{130}') => out.push('i'),
            Some(c) => out.extend(c.to_lowercase()),
            None => out.push('\u{fffd}'),
        }
    }
    out.into_bytes()
}

/// Go `strings.TrimRightFunc(s, unicode.IsSpace)` for valid UTF-8 (what
/// [`go_lower`] returns).
fn trim_space_end(s: &[u8]) -> &[u8] {
    match std::str::from_utf8(s) {
        Ok(t) => t.trim_end_matches(is_go_space).as_bytes(),
        Err(_) => s,
    }
}

/// `_txlock`, case-insensitive as the Go driver reads it; empty means the
/// driver's default, a plain (deferred) `BEGIN`.
fn parse_txlock(v: &[u8]) -> Result<TxLock, Error> {
    if v.is_empty() || v.eq_ignore_ascii_case(b"deferred") {
        Ok(TxLock::Deferred)
    } else if v.eq_ignore_ascii_case(b"immediate") {
        Ok(TxLock::Immediate)
    } else if v.eq_ignore_ascii_case(b"exclusive") {
        Ok(TxLock::Exclusive)
    } else {
        Err(invalid(format!(
            "peng/sqlite: unknown _txlock {}",
            gofmt::quote(v)
        )))
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::path::PathBuf;

    use proptest::prelude::*;

    /// A fresh directory under the system temp dir, removed on drop, with
    /// symlinks in its own path resolved (Go's tests do the same).
    struct TempDir(PathBuf);

    impl TempDir {
        fn new() -> TempDir {
            use std::sync::atomic::{AtomicU32, Ordering};
            static N: AtomicU32 = AtomicU32::new(0);
            let name = format!(
                "peng-core-dsn-{}-{}",
                std::process::id(),
                N.fetch_add(1, Ordering::Relaxed)
            );
            let dir = std::env::temp_dir().join(name);
            std::fs::create_dir_all(&dir).expect("create temp dir");
            let resolved =
                gopath::eval_symlinks(NATIVE, &gopath::from_path(&dir)).expect("resolve temp dir");
            TempDir(gopath::to_path(&resolved))
        }

        fn path(&self) -> &Path {
            &self.0
        }
    }

    impl Drop for TempDir {
        fn drop(&mut self) {
            let _ = std::fs::remove_dir_all(&self.0);
        }
    }

    fn native_symlink_dir(target: &Path, link: &Path) {
        #[cfg(unix)]
        std::os::unix::fs::symlink(target, link).expect("symlink");
        #[cfg(windows)]
        std::os::windows::fs::symlink_dir(target, link).expect("symlink");
    }

    fn norm(dsn: &str, base: &Path) -> String {
        normalize(dsn, Some(base)).unwrap_or_else(|e| panic!("normalize({dsn:?}): {e}"))
    }

    fn path_of(normalized: &str) -> PathBuf {
        parse_normalized(normalized).expect("parse").path
    }

    fn err(dsn: &str) -> Error {
        normalize(dsn, Some(Path::new("/b"))).expect_err(dsn)
    }

    /// Unix flavor, base `/nonexistent-peng-base` (so nothing resolves).
    fn unix(dsn: &str) -> Result<String, String> {
        normalize_with(Os::Unix, dsn, b"/nonexistent-peng-base")
            .map(|b| crate::go_lossy_utf8(&b))
            .map_err(|e| {
                assert_eq!(e.category, Category::DsnInvalid);
                e.message
            })
    }

    const DEFAULTS: &str =
        "_pragma=busy_timeout%285000%29&_pragma=foreign_keys%281%29&_txlock=immediate";

    // Go TestNormalizeDSN_Forms.
    #[test]
    fn normalize_forms_match_go() {
        let base = TempDir::new();
        let base = base.path();
        let abs = base.join("abs.db");
        let abs_slash =
            String::from_utf8(gopath::to_slash(NATIVE, &gopath::from_path(&abs))).expect("utf-8");
        let cases: Vec<(String, PathBuf)> = vec![
            ("sqlite:dev.db".into(), base.join("dev.db")),
            ("sqlite://dev.db".into(), base.join("dev.db")),
            ("sqlite3:dev.db".into(), base.join("dev.db")),
            ("file:dev.db".into(), base.join("dev.db")),
            ("dev.db".into(), base.join("dev.db")),
            ("./data/dev.db".into(), base.join("data").join("dev.db")),
            (format!("sqlite://{abs_slash}"), abs.clone()),
            (format!("file:{abs_slash}"), abs.clone()),
            (format!("file://{abs_slash}"), abs.clone()),
            (abs.to_str().expect("utf-8").to_owned(), abs.clone()),
        ];
        for (input, want) in cases {
            let got = norm(&input, base);
            assert_eq!(path_of(&got), want, "NormalizeDSN({input:?}) = {got}");
            for want in [
                "_pragma=foreign_keys%281%29",
                "_pragma=busy_timeout%285000%29",
                "_txlock=immediate",
            ] {
                assert!(
                    got.contains(want),
                    "NormalizeDSN({input:?}) = {got}, missing {want}"
                );
            }
        }
    }

    // Go TestNormalizeDSN_KeepsUserParams.
    #[test]
    fn normalize_keeps_user_params() {
        let base = TempDir::new();
        let got = norm(
            "sqlite:dev.db?_pragma=foreign_keys(0)&_txlock=deferred&_time_format=sqlite&mode=ro",
            base.path(),
        );
        assert_eq!(got.matches("foreign_keys").count(), 1, "{got}");
        assert!(
            got.contains("foreign_keys%280%29"),
            "user foreign_keys pragma should win: {got}"
        );
        assert!(
            got.contains("_txlock=deferred") && !got.contains("_txlock=immediate"),
            "{got}"
        );
        assert!(
            got.contains("_time_format=sqlite"),
            "unrelated params must be kept: {got}"
        );
        assert!(!got.contains("mode="), "mode must be dropped: {got}");
    }

    // Go TestNormalizeDSN_Rejects, with the exact messages.
    #[test]
    fn normalize_rejects_like_go() {
        let memory = "peng/sqlite: in-memory databases are not supported (each connection would get its own empty database); use a file path";
        let memory_param = "peng/sqlite: in-memory databases are not supported; use a file path";
        for (input, want) in [
            ("", "peng/sqlite: empty DSN"),
            ("  ", "peng/sqlite: empty DSN"),
            ("\u{3000}\t", "peng/sqlite: empty DSN"),
            (
                "sqlite:",
                r#"peng/sqlite: DSN "sqlite:" has no database path"#,
            ),
            (
                " FILE://?x=1",
                r#"peng/sqlite: DSN " FILE://?x=1" has no database path"#,
            ),
            ("?a=b", r#"peng/sqlite: DSN "?a=b" has no database path"#),
            ("sqlite::memory:", memory),
            (":memory:", memory),
            ("file::memory:?cache=shared", memory),
            (":memory:x.db", memory),
            ("file:x.db?mode=memory", memory_param),
            ("file:x.db?mode=MEMORY&mode=rw", memory_param),
            ("file:x.db?vfs=memdb", memory_param),
            ("file:x.db?vfs=MemDB", memory_param),
            (
                "file:a%zz.db",
                r#"peng/sqlite: decode file: URI path "a%zz.db": invalid URL escape "%zz""#,
            ),
            (
                "file:%",
                r#"peng/sqlite: decode file: URI path "%": invalid URL escape "%""#,
            ),
            (
                "x.db?a=1;b=2",
                "peng/sqlite: parse DSN parameters: invalid semicolon separator in query",
            ),
            (
                "x.db?a=%4",
                r#"peng/sqlite: parse DSN parameters: invalid URL escape "%4""#,
            ),
        ] {
            let e = err(input);
            assert_eq!(e.category, Category::DsnInvalid, "{input:?}");
            assert_eq!(e.message, want, "{input:?}");
        }
        // mode=memory is checked on the first value only, like Go's Get.
        assert!(unix("x.db?mode=rw&mode=memory").is_ok());
        assert!(unix("x.db?mode=memoryx").is_ok());
    }

    // Go TestNormalizeDSN_EscapesPath (the path round trip; opening the
    // file is the engine's job).
    #[test]
    fn normalize_escapes_path() {
        let base = TempDir::new();
        let want = base.path().join("we ird#na%me?.db");
        // A bare path takes the first '?' as the parameters, so give the
        // path in a file: URI, which is percent-decoded.
        let input = want
            .to_str()
            .expect("utf-8")
            .replace('%', "%25")
            .replace('?', "%3F");
        let got = normalize(&format!("file:{input}"), None).expect("normalize");
        assert!(got.contains("/we ird%23na%25me%3F.db?"), "{got}");
        assert_eq!(path_of(&got), want);
        let bare = base.path().join("we ird#na%me.db");
        let got = normalize(bare.to_str().expect("utf-8"), None).expect("normalize");
        assert_eq!(path_of(&got), bare);
    }

    // Go TestNormalizeDSN_FileURIIsPercentDecoded.
    #[test]
    fn normalize_percent_decodes_file_uris_only() {
        let base = TempDir::new();
        let got = norm("file:my%20app.db", base.path());
        assert_eq!(path_of(&got), base.path().join("my app.db"));
        let got = norm("sqlite:my%20app+x.db", base.path());
        assert_eq!(path_of(&got), base.path().join("my%20app+x.db"));
        let got = norm("FiLe:my+app.db", base.path());
        assert_eq!(path_of(&got), base.path().join("my+app.db"));
    }

    // Go TestNormalizeDSN_Idempotent.
    #[test]
    fn normalize_go_idempotent_cases() {
        let base = TempDir::new();
        let elsewhere = std::env::temp_dir().join("somewhere-else-peng");
        for input in [
            "dev.db",
            "sqlite:we ird#na%me.db",
            "file:sub/dir/app.db?_time_format=sqlite",
            "app#dev.db?_pragma=foreign_keys(0)",
        ] {
            let once = norm(input, base.path());
            let twice = norm(&once, &elsewhere);
            assert_eq!(once, twice, "not idempotent for {input:?}");
        }
    }

    #[test]
    fn normalize_exact_output_unix() {
        let b = "file:/nonexistent-peng-base";
        for (input, want) in [
            ("dev.db".to_owned(), format!("{b}/dev.db?{DEFAULTS}")),
            (
                "  sqlite3://a/../b/./c.db  ".to_owned(),
                format!("{b}/b/c.db?{DEFAULTS}"),
            ),
            (
                "SQLITE:/abs//x.db".to_owned(),
                format!("file:/abs/x.db?{DEFAULTS}"),
            ),
            ("sqlite3:x".to_owned(), format!("{b}/x?{DEFAULTS}")),
            (
                "file:///abs/x.db".to_owned(),
                format!("file:/abs/x.db?{DEFAULTS}"),
            ),
            ("file://x.db".to_owned(), format!("{b}/x.db?{DEFAULTS}")),
            (
                "a b#c%d.db".to_owned(),
                format!("{b}/a b%23c%25d.db?{DEFAULTS}"),
            ),
            (
                "file:a%3fb%23c%25d%2Fe+f".to_owned(),
                format!("{b}/a%3Fb%23c%25d/e+f?{DEFAULTS}"),
            ),
            (
                "http://x/y.db".to_owned(),
                format!("{b}/http:/x/y.db?{DEFAULTS}"),
            ),
            ("C:\\x.db".to_owned(), format!("{b}/C:\\x.db?{DEFAULTS}")),
            (
                "x.db?z=1&_pragma=journal_mode(WAL)&a=b+c&a=%7E&_txlock=&k".to_owned(),
                format!(
                    "{b}/x.db?_pragma=journal_mode%28WAL%29&_pragma=busy_timeout%285000%29\
                     &_pragma=foreign_keys%281%29&_txlock=immediate&a=b+c&a=~&k=&z=1"
                ),
            ),
            (
                "x.db?_pragma=%20BUSY_timeout%3D1&_pragma=Foreign_Keys=0".to_owned(),
                format!(
                    "{b}/x.db?_pragma=+BUSY_timeout%3D1&_pragma=Foreign_Keys%3D0&_txlock=immediate"
                ),
            ),
            (
                "x.db?_txlock=exclusive&_txlock=deferred".to_owned(),
                format!(
                    "{b}/x.db?_pragma=busy_timeout%285000%29&_pragma=foreign_keys%281%29\
                     &_txlock=exclusive&_txlock=deferred"
                ),
            ),
            (
                "x.db?_pragma=\u{212a}".to_owned(),
                format!(
                    "{b}/x.db?_pragma=%E2%84%AA&_pragma=busy_timeout%285000%29\
                     &_pragma=foreign_keys%281%29&_txlock=immediate"
                ),
            ),
            (
                "x.db?_pragma=foreign_\u{212a}eys(0)&_pragma=\u{3000}busy_t\u{130}meout(1)"
                    .to_owned(),
                format!(
                    "{b}/x.db?_pragma=foreign_%E2%84%AAeys%280%29\
                     &_pragma=%E3%80%80busy_t%C4%B0meout%281%29&_txlock=immediate"
                ),
            ),
            // Go lower-cases "fİle:" to "file:" (İ is two bytes, i one) and
            // then cuts five bytes, leaving ":x.db".
            (
                "f\u{130}le:x.db".to_owned(),
                format!("{b}/:x.db?{DEFAULTS}"),
            ),
            (
                "file:%ff.db".to_owned(),
                format!("{b}/\u{fffd}.db?{DEFAULTS}"),
            ),
        ] {
            assert_eq!(unix(&input), Ok(want), "{input:?}");
        }
    }

    #[test]
    fn normalize_exact_output_windows() {
        let base = br"C:\nonexistent-peng-base";
        let win = |dsn: &str| {
            normalize_with(Os::Windows, dsn, base)
                .map(|b| crate::go_lossy_utf8(&b))
                .map_err(|e| e.message)
        };
        let b = "file:C:/nonexistent-peng-base";
        for (input, want) in [
            ("dev.db", format!("{b}/dev.db?{DEFAULTS}")),
            (r"sub\dir/..\x.db", format!("{b}/sub/x.db?{DEFAULTS}")),
            (r"D:\data\x.db", format!("file:D:/data/x.db?{DEFAULTS}")),
            ("sqlite:///D:/x.db", format!("{b}/D:/x.db?{DEFAULTS}")),
            ("file:D:/a%23b.db", format!("file:D:/a%23b.db?{DEFAULTS}")),
            (r"\x.db", format!("{b}/x.db?{DEFAULTS}")),
            (
                r"\\host\share\x.db",
                format!("file://host/share/x.db?{DEFAULTS}"),
            ),
        ] {
            assert_eq!(win(input), Ok(want), "{input:?}");
        }
    }

    #[test]
    fn normalize_resolves_symlinks_in_the_directory_only() {
        let tmp = TempDir::new();
        let real = tmp.path().join("real");
        std::fs::create_dir(&real).expect("mkdir");
        let link = tmp.path().join("link");
        native_symlink_dir(&real, &link);
        // The directory exists through a symlink: resolved.
        let got = norm("link/app.db", tmp.path());
        assert_eq!(path_of(&got), real.join("app.db"));
        // The file itself is a symlink: kept, only its directory resolves.
        native_symlink_dir(&real, &real.join("dblink"));
        let got = norm("link/dblink", tmp.path());
        assert_eq!(path_of(&got), real.join("dblink"));
        // The directory does not exist: the cleaned path is kept as is.
        let got = norm("link/missing/../missing/app.db", tmp.path());
        assert_eq!(path_of(&got), link.join("missing").join("app.db"));
        // A file as the last directory component resolves (Go only checks
        // components before the last); deeper, it is ENOTDIR and the path
        // is kept as is.
        std::fs::write(real.join("file"), b"").expect("write");
        let got = norm("link/file/app.db", tmp.path());
        assert_eq!(path_of(&got), real.join("file").join("app.db"));
        let got = norm("link/file/sub/app.db", tmp.path());
        assert_eq!(path_of(&got), link.join("file").join("sub").join("app.db"));
    }

    /// The directory `getwd` returned names the process working directory.
    fn same_dir(a: &Path, b: &Path) -> bool {
        match (std::fs::canonicalize(a), std::fs::canonicalize(b)) {
            (Ok(a), Ok(b)) => a == b,
            _ => false,
        }
    }

    #[test]
    fn getwd_names_the_working_directory() {
        let got = gopath::to_path(&getwd().expect("getwd"));
        assert!(got.is_absolute(), "{got:?}");
        assert!(same_dir(&got, Path::new(".")), "{got:?}");
    }

    /// Run by `getwd_uses_pwd_only_when_it_names_the_working_directory` in
    /// a child process whose `$PWD` and working directory it chooses; a
    /// no-op in a normal run.
    #[test]
    fn getwd_child() {
        if let Some(want) = std::env::var_os("PENG_CORE_GETWD_WANT") {
            assert_eq!(
                gopath::to_path(&getwd().expect("getwd")),
                PathBuf::from(want)
            );
        }
    }

    #[cfg(unix)]
    #[test]
    fn getwd_uses_pwd_only_when_it_names_the_working_directory() {
        let tmp = TempDir::new();
        let real = tmp.path().join("real");
        let link = tmp.path().join("link");
        std::fs::create_dir(&real).expect("mkdir");
        std::os::unix::fs::symlink(&real, &link).expect("symlink");
        let child = |pwd: &Path, want: &Path| {
            let out = std::process::Command::new(std::env::current_exe().expect("exe"))
                .args(["--exact", "dsn::tests::getwd_child", "--nocapture"])
                .current_dir(&real)
                .env("PWD", pwd)
                .env("PENG_CORE_GETWD_WANT", want)
                .output()
                .expect("run child");
            assert!(
                out.status.success(),
                "PWD={pwd:?}: {}{}",
                String::from_utf8_lossy(&out.stdout),
                String::from_utf8_lossy(&out.stderr)
            );
        };
        // $PWD names the working directory through a symlink: Go keeps it.
        child(&link, &link);
        // $PWD names another directory: Go ignores it.
        child(tmp.path(), &real);
    }

    #[test]
    fn normalize_relative_to_the_working_directory_without_base() {
        let cwd = getwd().expect("getwd");
        for base in [None, Some(Path::new(""))] {
            let got = normalize("peng-nonexistent-dir/x.db", base).expect("normalize");
            let want = gopath::join(NATIVE, &[&cwd, b"peng-nonexistent-dir/x.db"]);
            assert_eq!(gopath::from_path(&path_of(&got)), want);
        }
    }

    #[test]
    fn reports_replace_each_bad_byte_of_a_path_like_go() {
        // Go: one U+FFFD per byte that does not start valid UTF-8, where
        // Rust's to_string_lossy would write one per bad sequence.
        let p = gopath::to_path(b"/tmp/x\xe2\x82/a\xff.db");
        assert_eq!(
            crate::go_path_string(&p),
            "/tmp/x\u{fffd}\u{fffd}/a\u{fffd}.db"
        );
        #[cfg(unix)]
        assert_ne!(p.to_string_lossy(), crate::go_path_string(&p));
    }

    #[test]
    fn normalized_bytes_keep_a_path_that_is_not_utf8() {
        // Go's string keeps a %XX escape's byte and a working directory's
        // bytes; only the reported DSN is lossy.
        let got = normalize_with(Os::Unix, "file:%ff.db", b"/srv/caf\xe9").expect("normalize");
        assert!(got.starts_with(b"file:/srv/caf\xe9/\xff.db?"), "{got:?}");
        assert!(crate::go_lossy_utf8(&got).starts_with("file:/srv/caf\u{fffd}/\u{fffd}.db?"));
        let p = parse_normalized_with(Os::Unix, b"file:/srv/caf\xe9/\xff.db?_txlock=immediate")
            .expect("parse");
        // On Windows Go converts the path to UTF-16 byte by byte, each bad
        // byte becoming U+FFFD; elsewhere the path is the bytes themselves.
        let want: &[u8] = if cfg!(windows) {
            "/srv/caf\u{fffd}/\u{fffd}.db".as_bytes()
        } else {
            b"/srv/caf\xe9/\xff.db"
        };
        assert_eq!(gopath::from_path(&p.path), want);

        // The public entry points the engine opens through. (On Windows
        // `/x` is joined to the working directory, so only the file name is
        // compared.)
        let raw = crate::normalize_dsn_bytes("file:/x/%ff.db", None).expect("normalize");
        assert!(raw.windows(8).any(|w| w == b"\xff.db?_pr"), "{raw:?}");
        assert_eq!(
            crate::go_lossy_utf8(&raw),
            crate::normalize_dsn("file:/x/%ff.db", None).expect("normalize")
        );
        let parsed = crate::parse_normalized_dsn_bytes(&raw).expect("parse");
        let name = gopath::from_path(Path::new(parsed.path.file_name().expect("file name")));
        let want: &[u8] = if cfg!(windows) {
            "\u{fffd}.db".as_bytes()
        } else {
            b"\xff.db"
        };
        assert_eq!(name, want);
        let mut a = b"a".to_vec();
        a.extend_from_slice(if cfg!(windows) {
            "\u{fffd}".as_bytes()
        } else {
            b"\xff"
        });
        assert_eq!(gopath::from_path(&crate::path_from_go_bytes(b"a\xff")), a);
    }

    #[test]
    fn parse_normalized_takes_the_path_like_go() {
        let p = parse_normalized_with(Os::Unix, "file:/a/b%20c%3F%23%25.db?_txlock=immediate")
            .expect("parse");
        assert_eq!(p.path, gopath::to_path(b"/a/b c?#%.db"));
        assert_eq!(p.txlock, TxLock::Immediate);
        assert!(p.pragmas.is_empty());
        let p = parse_normalized_with(Os::Windows, "file:C:/a/b.db").expect("parse");
        assert_eq!(p.path, gopath::to_path(br"C:\a\b.db"));
        let p = parse_normalized_with(Os::Unix, "file:/x+y.db").expect("parse");
        assert_eq!(p.path, gopath::to_path(b"/x+y.db"));
        for (input, want) in [
            (
                "sqlite:/x.db",
                r#"peng/sqlite: DSN is not normalized (want file:...): "sqlite:/x.db""#,
            ),
            (
                "/x.db",
                r#"peng/sqlite: DSN is not normalized (want file:...): "/x.db""#,
            ),
            (
                "file:/x%2.db",
                r#"peng/sqlite: decode path: invalid URL escape "%2.""#,
            ),
            (
                "file:/x.db?a;b",
                "peng/sqlite: parse DSN parameters: invalid semicolon separator in query",
            ),
        ] {
            let e = parse_normalized(input).expect_err(input);
            assert_eq!(
                (e.category, e.message.as_str()),
                (Category::DsnInvalid, want),
                "{input:?}"
            );
        }
    }

    #[test]
    fn pragma_order_busy_timeout_first_then_sorted() {
        let p = parse_normalized(
            "file:/x.db?_pragma=journal_mode%28WAL%29&_pragma=foreign_keys(1)\
             &_pragma=+Busy_Timeout%285000%29&_pragma=cache_size(-2000)&_pragma=busy_timeout(1)\
             &_pragma=%20Auto_Vacuum(1)&_pragma=Cache_size(1)",
        )
        .expect("parse");
        let pragmas: Vec<(&str, &str)> = p
            .pragmas
            .iter()
            .map(|(n, v)| (n.as_str(), v.as_str()))
            .collect();
        assert_eq!(
            pragmas,
            [
                ("busy_timeout", " Busy_Timeout(5000)"),
                ("busy_timeout", "busy_timeout(1)"),
                ("auto_vacuum", " Auto_Vacuum(1)"),
                ("cache_size", "cache_size(-2000)"),
                ("cache_size", "Cache_size(1)"),
                ("foreign_keys", "foreign_keys(1)"),
                ("journal_mode", "journal_mode(WAL)"),
            ]
        );
    }

    #[test]
    fn pragma_order_of_a_normalized_dsn() {
        let base = TempDir::new();
        let dsn = norm(
            "x.db?_pragma=synchronous(NORMAL)&_pragma=journal_mode(wal)",
            base.path(),
        );
        let p = parse_normalized(&dsn).expect("parse");
        assert_eq!(p.path, base.path().join("x.db"));
        assert_eq!(p.txlock, TxLock::Immediate);
        let names: Vec<&str> = p.pragmas.iter().map(|(n, _)| n.as_str()).collect();
        assert_eq!(
            names,
            [
                "busy_timeout",
                "foreign_keys",
                "journal_mode",
                "synchronous"
            ]
        );
        assert_eq!(p.pragmas[0].1, "busy_timeout(5000)");
        assert_eq!(p.pragmas[1].1, "foreign_keys(1)");
    }

    #[test]
    fn malformed_pragma_rejected() {
        for v in [
            "foreign_keys",
            "foreign_keys=1",
            "(1)",
            "a b(1)",
            "x(1",
            "%ff(1)",
            "x(1)y",
        ] {
            let dsn = format!("file:/x.db?_pragma={v}");
            let e = parse_normalized(&dsn).expect_err(&dsn);
            assert_eq!(e.category, Category::DsnInvalid);
            assert!(
                e.message
                    .starts_with("peng/sqlite: unsupported _pragma value \""),
                "{}",
                e.message
            );
        }
        let p = parse_normalized("file:/x.db?_pragma=%20main.Journal_Mode%20(%20wal%20)%20")
            .expect("parse");
        assert_eq!(
            p.pragmas,
            [(
                "main.journal_mode".to_owned(),
                " main.Journal_Mode ( wal ) ".to_owned()
            )]
        );
    }

    #[test]
    fn txlock_modes() {
        for (v, want) in [
            ("deferred", TxLock::Deferred),
            ("immediate", TxLock::Immediate),
            ("exclusive", TxLock::Exclusive),
            ("IMMEDIATE", TxLock::Immediate),
            ("Exclusive", TxLock::Exclusive),
            ("", TxLock::Deferred),
        ] {
            let p = parse_normalized(format!("file:/x.db?_txlock={v}")).expect(v);
            assert_eq!(p.txlock, want, "{v:?}");
        }
        assert_eq!(
            parse_normalized("file:/x.db").expect("parse").txlock,
            TxLock::Deferred
        );
        // The first value counts, like the Go driver's Get.
        let p = parse_normalized("file:/x.db?_txlock=exclusive&_txlock=bogus").expect("parse");
        assert_eq!(p.txlock, TxLock::Exclusive);
        let e = parse_normalized("file:/x.db?_txlock=later").expect_err("later");
        assert_eq!(
            (e.category, e.message.as_str()),
            (
                Category::DsnInvalid,
                r#"peng/sqlite: unknown _txlock "later""#
            )
        );
    }

    #[test]
    fn unknown_underscore_key_rejected() {
        for key in [
            "_foo",
            "_busy_timeout",
            "_fk",
            "_journal_mode",
            "_timezone",
            "_time",
            "_",
        ] {
            let e =
                parse_normalized(format!("file:/x.db?{key}=1&_txlock=immediate")).expect_err(key);
            assert_eq!(e.category, Category::DsnInvalid, "{key}");
            assert_eq!(
                e.message,
                format!("peng/sqlite: unsupported DSN parameter \"{key}\"")
            );
        }
        // _time_* keys are ignored; keys without '_' are SQLite's.
        let p = parse_normalized(
            "file:/x.db?_time_format=sqlite&_time_integer_format=unix&cache=shared&immutable=1&vfs=unix-dotfile&mode=ro",
        )
        .expect("parse");
        assert_eq!(p.pragmas, []);
        assert_eq!(p.txlock, TxLock::Deferred);
    }

    #[test]
    fn go_string_helpers() {
        assert_eq!(
            crate::go_lossy_utf8(b"a\xe2\x82b\xff"),
            "a\u{fffd}\u{fffd}b\u{fffd}"
        );
        assert_eq!(
            go_lower("A\u{130}\u{212a}\u{3a3}\u{3a3}".as_bytes()),
            "aik\u{3c3}\u{3c3}".as_bytes()
        );
        assert_eq!(go_lower(b"X\xff"), "x\u{fffd}".as_bytes());
        assert_eq!(trim_space_end("a \u{3000}".as_bytes()), b"a");
        assert_eq!(trim_space_end(b"a \xff "), b"a \xff ");
        assert_eq!(trim_space_start(" \u{a0}\u{2000}x ".as_bytes()), b"x ");
        assert_eq!(trim_space_start(b" \xff "), b"\xff ");
        assert_eq!(trim_space_start(b""), b"");
        assert!(go_lower_has_prefix(b"SQLite3://", b"sqlite3:"));
        assert!(!go_lower_has_prefix(b"sqlite", b"sqlite:"));
        assert!(!go_lower_has_prefix(b"sql\xffite:", b"sqlite:"));
        assert!(!go_lower_has_prefix("sql\u{131}te:".as_bytes(), b"sqlite:"));
        // A non-ASCII rune whose low byte is an ASCII letter (U+0173 ends
        // in 0x73, `s`) is not that letter.
        assert!(!go_lower_has_prefix("\u{173}qlite:".as_bytes(), b"sqlite:"));
        for c in ['\u{1c}', '\u{1f}', '\u{200b}', '\u{feff}', 'x'] {
            assert!(!is_go_space(c), "{c:?}");
        }
        for c in [
            '\u{85}', '\u{2007}', '\u{200a}', '\u{205f}', '\u{3000}', '\u{0b}',
        ] {
            assert!(is_go_space(c), "{c:?}");
        }
    }

    /// DSN inputs: an optional scheme, path segments with the characters
    /// that need escaping, and optional parameters. Percent escapes in
    /// file: paths stay ASCII, so the decoded path is valid UTF-8 (a path
    /// of other bytes is not representable in the returned `String`).
    fn dsn_strategy() -> impl Strategy<Value = String> {
        let scheme = prop::sample::select(vec![
            "",
            "",
            "sqlite:",
            "sqlite://",
            "sqlite3:",
            "SQLite3://",
            "file:",
            "file://",
            "FILE:",
        ]);
        let segment = prop::sample::select(vec![
            "a", "dev.db", "..", ".", "", "we ird", "x#y", "p%q", "%20", "%41", "+", "é", "日本",
            "a:b", "\\", "%zz",
        ]);
        let path = prop::collection::vec(segment, 1..5).prop_map(|s| s.join("/"));
        let key = prop::sample::select(vec![
            "_pragma",
            "_txlock",
            "_time_format",
            "mode",
            "cache",
            "a b",
            "k%2B",
            "",
            "x",
        ]);
        let value = prop::sample::select(vec![
            "",
            "busy_timeout(10)",
            "foreign_keys(0)",
            "FOREIGN_KEYS=1",
            "journal_mode(WAL)",
            "deferred",
            "x+y",
            "%26",
            "ro",
            "rw",
            "a=b",
            "é",
            "#",
        ]);
        let params = prop::collection::vec((key, value), 0..5).prop_map(|kv| {
            kv.iter()
                .map(|(k, v)| format!("{k}={v}"))
                .collect::<Vec<_>>()
                .join("&")
        });
        let lead = prop::sample::select(vec!["", " ", "\t", "/"]);
        (lead, scheme, path, prop::option::of(params)).prop_map(|(lead, scheme, path, params)| {
            let mut s = format!("{scheme}{lead}{path}");
            if let Some(p) = params {
                s.push('?');
                s.push_str(&p);
            }
            s
        })
    }

    /// Normalizing a normalized DSN returns it unchanged. The one
    /// exception is Go's too: on Windows a UNC path normalizes to
    /// `file://host/share/...`, which reads back as the `file://` scheme
    /// followed by a relative path.
    fn check_idempotent(
        os: Os,
        dsn: &str,
        once: &str,
        twice: Result<String, Error>,
    ) -> Result<(), TestCaseError> {
        let twice = twice.map_err(|e| e.message);
        if os == Os::Windows && once.starts_with("file://") {
            prop_assert_ne!(Ok(once.to_owned()), twice, "UNC input {:?}", dsn);
        } else {
            prop_assert_eq!(Ok(once.to_owned()), twice, "{:?} input {:?}", os, dsn);
        }
        Ok(())
    }

    proptest! {
        #![proptest_config(ProptestConfig {
            cases: 512,
            failure_persistence: None,
            ..ProptestConfig::default()
        })]

        #[test]
        fn normalize_is_idempotent(dsn in dsn_strategy()) {
            let base = TempDir::new();
            std::fs::create_dir_all(base.path().join("a")).expect("mkdir");
            if let Ok(once) = normalize(&dsn, Some(base.path())) {
                let twice = normalize(&once, Some(Path::new("/elsewhere")));
                check_idempotent(NATIVE, &dsn, &once, twice)?;
            }
            for (os, base) in [(Os::Unix, &b"/nonexistent-peng-base"[..]), (Os::Windows, br"C:\nonexistent-peng-base")] {
                if let Ok(once) = normalize_with(os, &dsn, base) {
                    let once = crate::go_lossy_utf8(&once);
                    let twice = normalize_with(os, &once, b"").map(|b| crate::go_lossy_utf8(&b));
                    check_idempotent(os, &dsn, &once, twice)?;
                }
            }
        }
    }
}
