//! Migration sources (contract 5.2), owned by task R-a1: Go's
//! `CollectMigrations` (`collect.go`) for directories, and the same pairing,
//! checks and order for embedded and in-memory migrations.

use std::borrow::Cow;
use std::cmp::Ordering;
use std::collections::HashMap;
use std::fs::File;
use std::io::{self, Read};
use std::path::{Path, PathBuf};

use crate::faults::{self, Fault};
use crate::{Category, Direction, EmbeddedMigration, Error, Migration};

/// Contract 5.2: read, pair, check (duplicate versions, missing halves, in
/// (version, name) order) and sort a directory. Planted faults:
/// `NumericVersionOrder` sorts versions numerically;
/// `DuplicateVersionsAccepted` skips the duplicate-version check.
pub(crate) fn load_dir(dir: &Path) -> Result<Vec<Migration>, Error> {
    let dir_text = dir.to_string_lossy();
    // Contract 4.1: the OS error text is informational, so it is Rust's.
    let dir_err = |e: io::Error| {
        Error::new(
            Category::MigrationsDir,
            format!("read migrations dir {dir_text}: {e}"),
        )
        .with(|f| f.path = Some(dir_text.clone().into_owned()))
    };
    let entries = match std::fs::read_dir(dir) {
        Ok(entries) => entries,
        Err(e) if is_not_exist(&e) => return Ok(Vec::new()),
        Err(e) => return Err(dir_err(e)),
    };

    // Pairs keyed by `<version>_<name>`; the halves hold the joined paths.
    let mut pairs: Vec<Pair<PathLabel>> = Vec::new();
    let mut index: HashMap<String, usize> = HashMap::new();
    for entry in entries {
        let entry = entry.map_err(dir_err)?;
        let file_type = entry.file_type().map_err(dir_err)?;
        if file_type.is_dir() {
            continue;
        }
        // A name that is not UTF-8 holds a byte outside ASCII, which the
        // all-ASCII pattern can never match: Go skips it too.
        let file_name = entry.file_name();
        let Some(m) = file_name.to_str().and_then(crate::parse_filename) else {
            continue;
        };
        let full = join(dir, file_name.to_str().unwrap_or_default());
        let idx = *index
            .entry(format!("{}_{}", m.version, m.name))
            .or_insert_with(|| {
                pairs.push(Pair {
                    version: m.version,
                    name: m.name,
                    up: None,
                    down: None,
                });
                pairs.len() - 1
            });
        let p = &mut pairs[idx];
        match m.direction {
            Direction::Up => p.up = Some(full),
            Direction::Down => p.down = Some(full),
        }
    }

    collect_pairs(pairs, |up, down| {
        let up_body = read_file(&up)?;
        let down_body = read_file(&down)?;
        Ok((
            up_body.into(),
            down_body.into(),
            Some(up.label),
            Some(down.label),
        ))
    })
}

/// Embedded migrations: labels `<version>_<name>.up.sql` / `.down.sql`;
/// sorted and duplicate-checked like a directory.
pub(crate) fn load_static(migrations: &[EmbeddedMigration]) -> Result<Vec<Migration>, Error> {
    for m in migrations {
        check_id(m.version, m.name)?;
    }
    let pairs = migrations
        .iter()
        .map(|m| Pair {
            version: m.version.to_owned(),
            name: m.name.to_owned(),
            up: Some(m.up),
            down: Some(m.down),
        })
        .collect();
    collect_pairs(pairs, |up, down| {
        Ok((Cow::Borrowed(up), Cow::Borrowed(down), None, None))
    })
}

/// In-memory migrations: sorted and duplicate-checked like a directory.
pub(crate) fn load_memory(migrations: &[Migration]) -> Result<Vec<Migration>, Error> {
    for m in migrations {
        check_id(&m.version, &m.name)?;
    }
    let pairs = migrations
        .iter()
        .map(|m| Pair {
            version: m.version.clone(),
            name: m.name.clone(),
            up: Some((m.up.clone(), m.up_label.clone())),
            down: Some((m.down.clone(), m.down_label.clone())),
        })
        .collect();
    collect_pairs(pairs, |(up, up_label), (down, down_label)| {
        Ok((up, down, Some(up_label), Some(down_label)))
    })
}

/// Contract 5.2: a migration that does not come from a file name must
/// still be one a directory could hold (`<version>_<name>.up.sql`), so
/// that both engines can read the database it leaves. Checked in the
/// order given, before anything else.
fn check_id(version: &str, name: &str) -> Result<(), Error> {
    let id = format!("{version}_{name}");
    match crate::filename::parse(&format!("{id}.up.sql")) {
        Some(m) if m.version == version && m.name == name => Ok(()),
        _ => Err(Error::new(
            Category::MigrationPair,
            format!(
                "migration {} is not a valid migration id: the version must be ASCII digits \
                 and the name ASCII letters, digits and underscores, as in <version>_<name>.up.sql",
                crate::gofmt::quote(id.as_bytes())
            ),
        )
        .with(|f| {
            f.version = Some(version.to_owned());
            f.name = Some(name.to_owned());
        })),
    }
}

/// Go `filepath.Join(dir, file)` (joins, then `filepath.Clean`).
pub(crate) fn join_label(dir: &Path, file: &str) -> String {
    join(dir, file).label
}

/// [`join_label`] with the path to open.
pub(crate) fn join_path(dir: &Path, file: &str) -> (String, PathBuf) {
    let p = join(dir, file);
    (p.label, p.path)
}

/// A migration being paired: each half is whatever the source needs to
/// load that body.
struct Pair<T> {
    version: String,
    name: String,
    up: Option<T>,
    down: Option<T>,
}

/// Up body, down body, and the labels (`None`: the embedded label).
type Loaded = (
    Cow<'static, [u8]>,
    Cow<'static, [u8]>,
    Option<String>,
    Option<String>,
);

/// The checks and order of `collect.go`: pairs sorted by (version, name);
/// for each in turn the duplicate-version check against the previous one,
/// the missing halves, then the bodies are loaded. The first problem wins.
fn collect_pairs<T>(
    mut pairs: Vec<Pair<T>>,
    mut load: impl FnMut(T, T) -> Result<Loaded, Error>,
) -> Result<Vec<Migration>, Error> {
    pairs.sort_by(|a, b| cmp_versions(&a.version, &b.version).then_with(|| a.name.cmp(&b.name)));
    let mut out = Vec::with_capacity(pairs.len());
    let mut prev: Option<(String, String)> = None;
    for p in pairs {
        if let Some((prev_version, prev_name)) = &prev
            && *prev_version == p.version
            && !faults::active(Fault::DuplicateVersionsAccepted)
        {
            return Err(Error::new(
                Category::MigrationPair,
                format!(
                    "migrations {prev_version}_{prev_name} and {}_{} share version {} (every migration needs its own version)",
                    p.version, p.name, p.version
                ),
            )
            .with(|f| {
                f.version = Some(p.version.clone());
                f.name = Some(prev_name.clone());
                f.other_name = Some(p.name.clone());
            }));
        }
        prev = Some((p.version.clone(), p.name.clone()));
        let missing = |dir: Direction, text: &str| {
            Error::new(
                Category::MigrationPair,
                format!("migration {}_{} is missing its {text}", p.version, p.name),
            )
            .with(|f| {
                f.version = Some(p.version.clone());
                f.name = Some(p.name.clone());
                f.missing = Some(dir.as_str().to_owned());
            })
        };
        let Some(up) = p.up else {
            return Err(missing(Direction::Up, ".up.sql file"));
        };
        let Some(down) = p.down else {
            return Err(missing(
                Direction::Down,
                ".down.sql file (every migration must have both files)",
            ));
        };
        let (up, down, up_label, down_label) = load(up, down)?;
        let stem = format!("{}_{}", p.version, p.name);
        out.push(Migration {
            up_label: up_label.unwrap_or_else(|| format!("{stem}.up.sql")),
            down_label: down_label.unwrap_or_else(|| format!("{stem}.down.sql")),
            version: p.version,
            name: p.name,
            up,
            down,
        });
    }
    Ok(out)
}

/// Byte-wise, as Go compares strings. Planted fault `NumericVersionOrder`
/// compares the digit strings as numbers instead.
fn cmp_versions(a: &str, b: &str) -> Ordering {
    if faults::active(Fault::NumericVersionOrder) {
        let (a, b) = (a.trim_start_matches('0'), b.trim_start_matches('0'));
        return a.len().cmp(&b.len()).then_with(|| a.cmp(b));
    }
    a.cmp(b)
}

/// A joined path: the label Go's `filepath.Join` returns, and the path to
/// open (the same bytes; on Unix a directory name that is not UTF-8 keeps
/// its bytes here and is replaced lossily in the label).
struct PathLabel {
    label: String,
    path: PathBuf,
}

fn join(dir: &Path, file: &str) -> PathLabel {
    #[cfg(unix)]
    {
        use std::os::unix::ffi::{OsStrExt, OsStringExt};
        let joined = join_bytes(dir.as_os_str().as_bytes(), file.as_bytes());
        PathLabel {
            label: String::from_utf8_lossy(&joined).into_owned(),
            path: PathBuf::from(std::ffi::OsString::from_vec(joined)),
        }
    }
    #[cfg(not(unix))]
    {
        let joined = join_bytes(dir.to_string_lossy().as_bytes(), file.as_bytes());
        let label = String::from_utf8_lossy(&joined).into_owned();
        PathLabel {
            path: PathBuf::from(&label),
            label,
        }
    }
}

#[cfg(not(windows))]
fn join_bytes(dir: &[u8], file: &[u8]) -> Vec<u8> {
    unix_path::join(dir, file)
}

#[cfg(windows)]
fn join_bytes(dir: &[u8], file: &[u8]) -> Vec<u8> {
    windows_path::join(dir, file)
}

/// Go `os.ReadFile`, wrapped as `read <path>: %w` (the OS error text is
/// Rust's, contract 4.1).
fn read_file(p: &PathLabel) -> Result<Vec<u8>, Error> {
    let fail = |e: io::Error| {
        Error::new(Category::MigrationsDir, format!("read {}: {e}", p.label))
            .with(|f| f.path = Some(p.label.clone()))
    };
    let mut body = Vec::new();
    File::open(&p.path)
        .and_then(|mut file| file.read_to_end(&mut body))
        .map_err(fail)?;
    Ok(body)
}

/// Whether `dir` does not exist, as Go's `os.Stat` reports
/// `fs.ErrNotExist` (symlinks followed): the "missing" case of
/// `require_migrations` (contract 5.2).
pub(crate) fn dir_is_missing(dir: &Path) -> bool {
    matches!(std::fs::metadata(dir), Err(e) if is_not_exist(&e))
}

/// Go's `errors.Is(err, fs.ErrNotExist)` for an OS error: `ENOENT` on
/// Unix; `ERROR_FILE_NOT_FOUND`, `ERROR_PATH_NOT_FOUND` and
/// `ERROR_BAD_NETPATH` on Windows.
pub(crate) fn is_not_exist(e: &io::Error) -> bool {
    if cfg!(windows) {
        matches!(e.raw_os_error(), Some(2 | 3 | 53))
    } else {
        e.kind() == io::ErrorKind::NotFound
    }
}

/// Go's `filepath.Join` and `Clean` on Unix (`path/filepath/path_unix.go`,
/// `internal/filepathlite/path.go`).
#[cfg(any(not(windows), test))]
mod unix_path {
    pub(super) fn join(dir: &[u8], file: &[u8]) -> Vec<u8> {
        if !dir.is_empty() {
            let mut joined = dir.to_vec();
            joined.push(b'/');
            joined.extend_from_slice(file);
            return clean(&joined);
        }
        if !file.is_empty() {
            return clean(file);
        }
        Vec::new()
    }

    pub(super) fn clean(path: &[u8]) -> Vec<u8> {
        super::clean_with(path, 0, b'/', |c| c == b'/', |_| 0)
    }
}

/// Go's `filepath.Join` and `Clean` on Windows (`path/filepath/path_windows.go`,
/// `internal/filepathlite/path_windows.go`): `\` and `/` are both
/// separators, volume names and UNC prefixes are kept, the result uses `\`.
#[cfg(any(windows, test))]
mod windows_path {
    fn is_sep(c: u8) -> bool {
        c == b'\\' || c == b'/'
    }

    pub(super) fn join(dir: &[u8], file: &[u8]) -> Vec<u8> {
        let mut b: Vec<u8> = Vec::new();
        let mut last = 0u8;
        for e in [dir, file] {
            let mut e = e;
            if b.is_empty() {
                // The first non-empty element is added unchanged.
            } else if is_sep(last) {
                while let Some((&c, rest)) = e.split_first() {
                    if !is_sep(c) {
                        break;
                    }
                    e = rest;
                }
                if b.len() == 1 && e.starts_with(b"??") && (e.len() == 2 || is_sep(e[2])) {
                    b.extend_from_slice(b".\\");
                }
            } else if last == b':' {
                // `C:` + `f` stays relative to the drive's directory.
            } else {
                b.push(b'\\');
                last = b'\\';
            }
            if let Some(&c) = e.last() {
                b.extend_from_slice(e);
                last = c;
            }
        }
        if b.is_empty() {
            return b;
        }
        clean(&b)
    }

    pub(super) fn clean(path: &[u8]) -> Vec<u8> {
        let vol = volume_name_len(path);
        let mut out = super::clean_with(path, vol, b'\\', is_sep, post_clean);
        if vol == path.len() && !(vol > 1 && is_sep(path[0]) && is_sep(path[1])) {
            // Go returns a bare non-UNC volume plus `.` without FromSlash:
            // `/??` cleans to `/??.`.
            return out;
        }
        for c in &mut out {
            if *c == b'/' {
                *c = b'\\';
            }
        }
        out
    }

    /// Go's `postClean`: on a path without a volume that Clean changed,
    /// `a:b` becomes `.\a:b` and `\??\x` becomes `\.\??\x`. Like Go it
    /// scans the whole buffer, including bytes past the output left over
    /// from elements a `..` removed. Returns how many bytes it prepended.
    fn post_clean(buf: &mut Vec<u8>) -> usize {
        for &c in buf.iter() {
            if is_sep(c) {
                break;
            }
            if c == b':' {
                buf.splice(0..0, [b'.', b'\\']);
                return 2;
            }
        }
        if buf.len() >= 3 && is_sep(buf[0]) && buf[1] == b'?' && buf[2] == b'?' {
            buf.splice(0..0, [b'\\', b'.']);
            return 2;
        }
        0
    }

    pub(super) fn volume_name_len(path: &[u8]) -> usize {
        if path.len() >= 2 && path[1] == b':' {
            return 2;
        }
        if path.is_empty() || !is_sep(path[0]) {
            return 0;
        }
        if has_prefix_fold(path, b"\\\\.\\UNC") {
            return unc_len(path, b"\\\\.\\UNC\\".len());
        }
        if has_prefix_fold(path, b"\\\\.")
            || has_prefix_fold(path, b"\\\\?")
            || has_prefix_fold(path, b"\\??")
        {
            if path.len() == 3 {
                return 3;
            }
            let rest = &path[4..];
            return match rest.iter().position(|&c| is_sep(c)) {
                None => path.len(),
                Some(i) => 4 + i,
            };
        }
        if path.len() >= 2 && is_sep(path[1]) {
            return unc_len(path, 2);
        }
        0
    }

    fn has_prefix_fold(s: &[u8], prefix: &[u8]) -> bool {
        if s.len() < prefix.len() {
            return false;
        }
        for (&p, &c) in prefix.iter().zip(s) {
            if is_sep(p) {
                if !is_sep(c) {
                    return false;
                }
            } else if !p.eq_ignore_ascii_case(&c) {
                return false;
            }
        }
        s.len() == prefix.len() || is_sep(s[prefix.len()])
    }

    fn unc_len(path: &[u8], prefix_len: usize) -> usize {
        let mut count = 0;
        for (i, &c) in path.iter().enumerate().skip(prefix_len) {
            if is_sep(c) {
                count += 1;
                if count == 2 {
                    return i;
                }
            }
        }
        path.len()
    }
}

/// Go's `filepathlite.Clean`, before `FromSlash`, given the length of the
/// volume name (kept as is). `post_clean` runs, as Go's does, only when
/// there is no volume and the output is not a prefix of the input (Go's
/// `lazybuf` allocated); it sees the whole buffer and returns how many
/// bytes it prepended.
fn clean_with(
    original: &[u8],
    vol: usize,
    separator: u8,
    is_sep: impl Fn(u8) -> bool,
    post_clean: impl FnOnce(&mut Vec<u8>) -> usize,
) -> Vec<u8> {
    let (volume, path) = original.split_at(vol);
    if path.is_empty() {
        if vol > 1 && is_sep(original[0]) && is_sep(original[1]) {
            // A UNC volume alone stays as it is.
            return original.to_vec();
        }
        let mut out = original.to_vec();
        out.push(b'.');
        return out;
    }
    let rooted = is_sep(path[0]);
    let n = path.len();
    let mut out = LazyBuf {
        path,
        buf: None,
        w: 0,
    };
    let (mut r, mut dotdot) = (0, 0);
    if rooted {
        out.append(separator);
        r = 1;
        dotdot = 1;
    }
    while r < n {
        if is_sep(path[r]) || (path[r] == b'.' && (r + 1 == n || is_sep(path[r + 1]))) {
            // An empty or `.` element.
            r += 1;
        } else if path[r] == b'.' && path[r + 1] == b'.' && (r + 2 == n || is_sep(path[r + 2])) {
            r += 2;
            if out.w > dotdot {
                out.w -= 1;
                while out.w > dotdot && !is_sep(out.index(out.w)) {
                    out.w -= 1;
                }
            } else if !rooted {
                if out.w > 0 {
                    out.append(separator);
                }
                out.append(b'.');
                out.append(b'.');
                dotdot = out.w;
            }
        } else {
            if (rooted && out.w != 1) || (!rooted && out.w != 0) {
                out.append(separator);
            }
            while r < n && !is_sep(path[r]) {
                out.append(path[r]);
                r += 1;
            }
        }
    }
    if out.w == 0 {
        out.append(b'.');
    }
    let mut w = out.w;
    let mut result = match out.buf {
        Some(mut buf) => {
            if vol == 0 {
                w += post_clean(&mut buf);
            }
            buf.truncate(w);
            buf
        }
        None => path[..w].to_vec(),
    };
    result.splice(0..0, volume.iter().copied());
    result
}

/// Go's `lazybuf`: writes go to the input until they diverge from it.
struct LazyBuf<'a> {
    path: &'a [u8],
    buf: Option<Vec<u8>>,
    w: usize,
}

impl LazyBuf<'_> {
    fn index(&self, i: usize) -> u8 {
        match &self.buf {
            Some(buf) => buf[i],
            None => self.path[i],
        }
    }

    fn append(&mut self, c: u8) {
        let buf = match &mut self.buf {
            Some(buf) => buf,
            None => {
                if self.w < self.path.len() && self.path[self.w] == c {
                    self.w += 1;
                    return;
                }
                let mut buf = vec![0; self.path.len().max(self.w + 1)];
                buf[..self.w].copy_from_slice(&self.path[..self.w]);
                self.buf.insert(buf)
            }
        };
        if self.w < buf.len() {
            buf[self.w] = c;
        } else {
            buf.push(c);
        }
        self.w += 1;
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    // `require_migrations`' "missing" case (contract 5.2): only a path that
    // does not exist is missing; an existing directory or file is not.
    #[test]
    fn dir_is_missing_only_when_nothing_is_there() {
        let root = std::env::temp_dir().join(format!("peng-core-missing-{}", std::process::id()));
        std::fs::create_dir_all(&root).unwrap();
        let file = root.join("f");
        std::fs::write(&file, b"x").unwrap();
        for (p, want) in [
            (root.clone(), false),
            (file.clone(), false),
            (root.join("nope"), true),
            (root.join("nope").join("deeper"), true),
        ] {
            assert_eq!(dir_is_missing(&p), want, "{}", p.display());
            assert_eq!(crate::dir_is_missing(&p), want, "{}", p.display());
        }
        std::fs::remove_dir_all(&root).unwrap();
    }

    #[test]
    fn a_dir_source_reports_its_directory() {
        use crate::MigrationSource as _;
        let p = std::path::PathBuf::from("some/migrations");
        assert_eq!(crate::DirSource(p.clone()).dir(), Some(p.as_path()));
    }

    // Contract 5.2: in-memory and hand-built embedded migrations must be
    // ids a directory could hold, or Go could not read the database after.
    #[test]
    fn memory_and_static_ids_follow_the_file_name_rule() {
        let mem = |v: &str, n: &str| Migration {
            version: v.to_owned(),
            name: n.to_owned(),
            up: Cow::Borrowed(b"SELECT 1;"),
            down: Cow::Borrowed(b"SELECT 1;"),
            up_label: String::new(),
            down_label: String::new(),
        };
        for (v, n) in [
            ("1", "a"),
            ("007", "add_col_2"),
            ("1", "2_a"),
            ("20260101", "X"),
        ] {
            assert!(load_memory(&[mem(v, n)]).is_ok(), "{v}_{n}");
        }
        for (v, n) in [
            ("v2", "a"),
            ("", "a"),
            ("1", ""),
            ("1_2", "a"),
            ("1", "add-col"),
            ("\u{663}", "a"),
            ("1", "caf\u{e9}"),
            ("1 ", "a"),
        ] {
            let e = load_memory(&[mem("1", "ok"), mem(v, n)]).expect_err(&format!("{v:?} {n:?}"));
            assert_eq!(e.category, Category::MigrationPair);
            assert_eq!(e.fields.version.as_deref(), Some(v));
            assert_eq!(e.fields.name.as_deref(), Some(n));
            assert!(
                e.message.ends_with("as in <version>_<name>.up.sql"),
                "{}",
                e.message
            );
        }
        let e = load_memory(&[mem("v2", "add-col")]).unwrap_err();
        assert_eq!(
            e.message,
            "migration \"v2_add-col\" is not a valid migration id: the version must be ASCII \
             digits and the name ASCII letters, digits and underscores, as in \
             <version>_<name>.up.sql"
        );
        let st = |v: &'static str, n: &'static str| EmbeddedMigration {
            version: v,
            name: n,
            up: b"SELECT 1;",
            down: b"SELECT 1;",
        };
        assert!(load_static(&[st("1", "a")]).is_ok());
        assert_eq!(
            load_static(&[st("x", "a")]).unwrap_err().category,
            Category::MigrationPair
        );
    }

    fn clean_unix(p: &str) -> String {
        String::from_utf8(unix_path::clean(p.as_bytes())).unwrap_or_default()
    }

    fn join_unix(d: &str, f: &str) -> String {
        String::from_utf8(unix_path::join(d.as_bytes(), f.as_bytes())).unwrap_or_default()
    }

    fn clean_windows(p: &str) -> String {
        String::from_utf8(windows_path::clean(p.as_bytes())).unwrap_or_default()
    }

    fn join_windows(d: &str, f: &str) -> String {
        String::from_utf8(windows_path::join(d.as_bytes(), f.as_bytes())).unwrap_or_default()
    }

    #[test]
    fn version_order_is_byte_wise() {
        assert_eq!(cmp_versions("10", "9"), Ordering::Less);
        assert_eq!(cmp_versions("01", "1"), Ordering::Less);
        assert_eq!(cmp_versions("1", "1"), Ordering::Equal);
        assert_eq!(cmp_versions("2", "10"), Ordering::Greater);
    }

    // Expected values from Go 1.26 `filepath.Clean` / `filepath.Join` on
    // darwin, and from a verbatim copy of the Windows `filepathlite` and
    // `filepath.join` code (pure functions) run on darwin.
    #[test]
    fn labels_are_cleaned_like_go_on_unix() {
        let clean: &[(&str, &str)] = &[
            ("", "."),
            (".", "."),
            ("..", ".."),
            ("/", "/"),
            ("//", "/"),
            ("///a", "/a"),
            ("a", "a"),
            ("a/", "a"),
            ("a//b", "a/b"),
            ("./a", "a"),
            ("a/.", "a"),
            ("a/./b", "a/b"),
            ("a/..", "."),
            ("a/../..", ".."),
            ("../a", "../a"),
            ("../../a/b", "../../a/b"),
            ("/..", "/"),
            ("/../a", "/a"),
            ("/a/../../b", "/b"),
            ("a/b/../c", "a/c"),
            ("a/b/c/../../d", "a/d"),
            ("./m//x", "m/x"),
            ("m/", "m"),
            ("...", "..."),
            ("a/.../b", "a/.../b"),
            (".a/..b/", ".a/..b"),
            ("C:\\x", "C:\\x"),
            ("a\\b", "a\\b"),
            ("a/b/..", "a"),
            ("a/../b/../c/..", "."),
            ("abc/def/../../..", ".."),
            ("x:y/../z", "z"),
            ("./x:y/../z", "z"),
            ("/??/x", "/??/x"),
            ("a/../??/x", "??/x"),
        ];
        for &(input, want) in clean {
            assert_eq!(clean_unix(input), want, "Clean({input:?})");
        }
        let join: &[(&str, &str, &str)] = &[
            ("m", "1_a.up.sql", "m/1_a.up.sql"),
            ("m/", "1_a.up.sql", "m/1_a.up.sql"),
            ("./m", "1_a.up.sql", "m/1_a.up.sql"),
            ("./m//", "1_a.up.sql", "m/1_a.up.sql"),
            ("", "1_a.up.sql", "1_a.up.sql"),
            (".", "1_a.up.sql", "1_a.up.sql"),
            ("/", "1_a.up.sql", "/1_a.up.sql"),
            ("//", "1_a.up.sql", "/1_a.up.sql"),
            ("../m", "1_a.up.sql", "../m/1_a.up.sql"),
            ("a/../m", "1_a.up.sql", "m/1_a.up.sql"),
            ("/abs/dir/", "1_a.up.sql", "/abs/dir/1_a.up.sql"),
            ("m/..", "1_a.up.sql", "1_a.up.sql"),
            ("m/.", "1_a.up.sql", "m/1_a.up.sql"),
            ("m", "", "m"),
            ("", "", ""),
            ("a b/c", "1_a.up.sql", "a b/c/1_a.up.sql"),
            ("..", "1_a.up.sql", "../1_a.up.sql"),
            ("m\\n", "1_a.up.sql", "m\\n/1_a.up.sql"),
            ("C:", "1_a.up.sql", "C:/1_a.up.sql"),
            ("/tmp/x/./m/../m", "1_a.up.sql", "/tmp/x/m/1_a.up.sql"),
        ];
        for &(dir, file, want) in join {
            assert_eq!(join_unix(dir, file), want, "Join({dir:?}, {file:?})");
        }
    }

    #[test]
    fn labels_are_cleaned_like_go_on_windows() {
        let clean: &[(&str, &str)] = &[
            ("", "."),
            (".", "."),
            ("..", ".."),
            ("\\", "\\"),
            ("/", "\\"),
            ("//", "\\\\"),
            ("a/b", "a\\b"),
            ("a\\b", "a\\b"),
            ("a\\\\b", "a\\b"),
            ("a\\.\\b", "a\\b"),
            ("a\\..\\b", "b"),
            ("a/../../b", "..\\b"),
            (".\\m\\\\x", "m\\x"),
            ("./m//x", "m\\x"),
            ("m\\", "m"),
            ("m/", "m"),
            ("C:", "C:."),
            ("C:.", "C:."),
            ("C:..", "C:.."),
            ("C:\\", "C:\\"),
            ("C:/", "C:\\"),
            ("C:\\a\\..\\..\\b", "C:\\b"),
            ("C:a\\..\\..\\b", "C:..\\b"),
            ("c:\\x/y", "c:\\x\\y"),
            ("\\\\host\\share", "\\\\host\\share"),
            ("\\\\host\\share\\", "\\\\host\\share\\"),
            ("\\\\host\\share\\a\\..\\..", "\\\\host\\share\\"),
            ("//host/share/x", "\\\\host\\share\\x"),
            ("\\\\host", "\\\\host"),
            ("\\\\.\\C:\\a\\..\\b", "\\\\.\\C:\\b"),
            ("\\\\?\\C:\\a\\..\\b", "\\\\?\\C:\\b"),
            ("\\??\\C:\\a", "\\??\\C:\\a"),
            (
                "\\\\.\\UNC\\host\\share\\a\\..",
                "\\\\.\\UNC\\host\\share\\",
            ),
            ("\\\\.", "\\\\."),
            ("\\\\.\\", "\\\\.\\"),
            ("x:y\\..\\z", "x:z"),
            (".\\x:y\\..\\z", ".\\z"),
            ("./x:y/../z", ".\\z"),
            ("a\\..\\x:y", ".\\x:y"),
            ("a/../x:y", ".\\x:y"),
            ("\\??\\x", "\\??\\x."),
            ("\\a\\..\\??\\x", "\\.\\??\\x"),
            ("a\\..\\??\\x", "??\\x"),
            ("\\\\a", "\\\\a"),
            ("\\\\\\a", "\\\\\\a"),
            ("a\\...\\b", "a\\...\\b"),
            ("..\\..\\a", "..\\..\\a"),
            ("\\..\\a", "\\a"),
            ("C:\\..", "C:\\"),
            ("x:y", "x:y"),
            ("ab\\..\\c:d", ".\\c:d"),
            ("\\\\?\\UNC\\h\\s\\x", "\\\\?\\UNC\\h\\s\\x"),
            ("\\\\.\\pipe\\x\\..\\y", "\\\\.\\pipe\\y"),
            ("\\??", "\\??."),
            ("\\\\?", "\\\\?"),
            ("/??", "/??."),
            ("\\??\\", "\\??\\."),
        ];
        for &(input, want) in clean {
            assert_eq!(clean_windows(input), want, "Clean({input:?})");
        }
        let join: &[(&str, &str, &str)] = &[
            ("m", "1_a.up.sql", "m\\1_a.up.sql"),
            ("m\\", "1_a.up.sql", "m\\1_a.up.sql"),
            ("m/", "1_a.up.sql", "m\\1_a.up.sql"),
            (".\\m", "1_a.up.sql", "m\\1_a.up.sql"),
            ("./m//", "1_a.up.sql", "m\\1_a.up.sql"),
            ("", "1_a.up.sql", "1_a.up.sql"),
            (".", "1_a.up.sql", "1_a.up.sql"),
            ("\\", "1_a.up.sql", "\\1_a.up.sql"),
            ("\\", "\\1_a.up.sql", "\\1_a.up.sql"),
            ("C:", "1_a.up.sql", "C:1_a.up.sql"),
            ("C:\\", "1_a.up.sql", "C:\\1_a.up.sql"),
            ("C:\\m\\..\\n", "1_a.up.sql", "C:\\n\\1_a.up.sql"),
            (
                "\\\\host\\share",
                "1_a.up.sql",
                "\\\\host\\share\\1_a.up.sql",
            ),
            (
                "\\\\host\\share\\",
                "1_a.up.sql",
                "\\\\host\\share\\1_a.up.sql",
            ),
            ("\\\\host", "share", "\\\\host\\share"),
            ("\\", "??", "\\.\\??"),
            ("\\", "??\\x", "\\.\\??\\x"),
            ("/", "??", "\\.\\??"),
            ("m", "", "m"),
            ("", "", ""),
            ("a:b", "c", "a:b\\c"),
            ("..", "1_a.up.sql", "..\\1_a.up.sql"),
            ("C:m", "1_a.up.sql", "C:m\\1_a.up.sql"),
            ("m/../x:y", "1_a.up.sql", ".\\x:y\\1_a.up.sql"),
            ("m\\", "x", "m\\x"),
            ("\\", "x", "\\x"),
            ("\\", "ab", "\\ab"),
            ("m/", "?", "m\\?"),
        ];
        for &(dir, file, want) in join {
            assert_eq!(join_windows(dir, file), want, "Join({dir:?}, {file:?})");
        }
    }

    // Paths Clean leaves unchanged keep a colon before the first
    // separator as it is (postClean only runs on a rewritten path), and
    // Join adds `.\` only before a bare `??` element. Expected values from
    // a verbatim copy of the Windows filepathlite and filepath.join code
    // run on darwin.
    #[test]
    fn unchanged_windows_paths_are_not_post_cleaned() {
        assert_eq!(clean_windows("foo:bar"), "foo:bar");
        assert_eq!(clean_windows("ab:c\\d"), "ab:c\\d");
        assert_eq!(join_windows("\\", "??a"), "\\??a");
    }

    #[test]
    fn labels_are_cleaned_by_join_label() {
        let sep = std::path::MAIN_SEPARATOR;
        assert_eq!(
            join_label(Path::new("./m//"), "1_a.up.sql"),
            format!("m{sep}1_a.up.sql")
        );
        assert_eq!(join_label(Path::new(""), "1_a.up.sql"), "1_a.up.sql");
        assert_eq!(join_label(Path::new("a/b/.."), "x"), format!("a{sep}x"));
    }
}
