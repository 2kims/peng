//! Ports of Go's `path/filepath` (`internal/filepathlite`) functions that
//! `NormalizeDSN` and `Path` use, on byte strings, for both path flavors:
//! `IsAbs`, `Clean`, `Join`, `Dir`, `Base`, `ToSlash`, `FromSlash` and
//! `EvalSymlinks`. The engine uses [`NATIVE`], the flavor Go has on the
//! platform it is compiled for; the other flavor is still compiled and
//! tested, against the tables of Go's own `path/filepath` tests.

use std::path::{Path, PathBuf};

/// A path flavor: Go's `path/filepath` on Unix or on Windows.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub(crate) enum Os {
    Unix,
    Windows,
}

/// The flavor of the platform the engine is compiled for.
pub(crate) const NATIVE: Os = if cfg!(windows) { Os::Windows } else { Os::Unix };

impl Os {
    /// `filepath.Separator`.
    pub(crate) fn sep(self) -> u8 {
        match self {
            Os::Unix => b'/',
            Os::Windows => b'\\',
        }
    }

    /// `os.IsPathSeparator`.
    pub(crate) fn is_sep(self, c: u8) -> bool {
        c == b'/' || (self == Os::Windows && c == b'\\')
    }
}

/// `filepathlite.volumeNameLen`.
pub(crate) fn volume_name_len(os: Os, path: &[u8]) -> usize {
    if os == Os::Unix {
        return 0;
    }
    if path.len() >= 2 && path[1] == b':' {
        // A drive letter.
        return 2;
    }
    if path.is_empty() || !os.is_sep(path[0]) {
        return 0;
    }
    if has_prefix_fold(os, path, br"\\.\UNC") {
        return unc_len(os, path, br"\\.\UNC\".len());
    }
    if has_prefix_fold(os, path, br"\\.")
        || has_prefix_fold(os, path, br"\\?")
        || has_prefix_fold(os, path, br"\??")
    {
        // A Local Device or Root Local Device path: the next component is
        // part of the volume.
        if path.len() == 3 {
            return 3;
        }
        return match cut_path(os, &path[4..]) {
            Some((_, rest)) => path.len() - rest.len() - 1,
            None => path.len(),
        };
    }
    if path.len() >= 2 && os.is_sep(path[1]) {
        // UNC.
        return unc_len(os, path, 2);
    }
    0
}

/// `filepathlite.pathHasPrefixFold`.
fn has_prefix_fold(os: Os, s: &[u8], prefix: &[u8]) -> bool {
    if s.len() < prefix.len() {
        return false;
    }
    for (&p, &c) in prefix.iter().zip(s) {
        if os.is_sep(p) {
            if !os.is_sep(c) {
                return false;
            }
        } else if !p.eq_ignore_ascii_case(&c) {
            return false;
        }
    }
    s.len() == prefix.len() || os.is_sep(s[prefix.len()])
}

/// `filepathlite.uncLen`.
fn unc_len(os: Os, path: &[u8], prefix_len: usize) -> usize {
    let mut count = 0;
    for (i, &c) in path.iter().enumerate().skip(prefix_len) {
        if os.is_sep(c) {
            count += 1;
            if count == 2 {
                return i;
            }
        }
    }
    path.len()
}

/// `filepathlite.cutPath`.
fn cut_path(os: Os, path: &[u8]) -> Option<(&[u8], &[u8])> {
    let i = path.iter().position(|&c| os.is_sep(c))?;
    Some((&path[..i], &path[i + 1..]))
}

/// `filepath.IsAbs`.
pub(crate) fn is_abs(os: Os, path: &[u8]) -> bool {
    match os {
        Os::Unix => path.first() == Some(&b'/'),
        Os::Windows => {
            let l = volume_name_len(os, path);
            if l == 0 {
                return false;
            }
            if os.is_sep(path[0]) && os.is_sep(path[1]) {
                return true;
            }
            path.get(l).is_some_and(|&c| os.is_sep(c))
        }
    }
}

/// `filepath.ToSlash`.
pub(crate) fn to_slash(os: Os, path: &[u8]) -> Vec<u8> {
    replace_byte(os, path, b'\\', b'/')
}

/// `filepath.FromSlash`.
pub(crate) fn from_slash(os: Os, path: &[u8]) -> Vec<u8> {
    replace_byte(os, path, b'/', b'\\')
}

fn replace_byte(os: Os, path: &[u8], old: u8, new: u8) -> Vec<u8> {
    match os {
        Os::Unix => path.to_vec(),
        Os::Windows => path
            .iter()
            .map(|&c| if c == old { new } else { c })
            .collect(),
    }
}

/// Go's `lazybuf`, kept exact: `buf` is allocated at the input's length
/// on the first divergence and keeps stale bytes past `w`, which
/// `postClean` reads.
struct LazyBuf<'a> {
    path: &'a [u8],
    buf: Option<Vec<u8>>,
    w: usize,
}

impl LazyBuf<'_> {
    fn index(&self, i: usize) -> u8 {
        match &self.buf {
            Some(b) => b[i],
            None => self.path[i],
        }
    }

    fn append(&mut self, c: u8) {
        let w = self.w;
        let buf = match &mut self.buf {
            Some(b) => b,
            None => {
                if w < self.path.len() && self.path[w] == c {
                    self.w += 1;
                    return;
                }
                let mut b = vec![0; self.path.len()];
                b[..w].copy_from_slice(&self.path[..w]);
                self.buf.insert(b)
            }
        };
        if w < buf.len() {
            buf[w] = c;
        } else {
            buf.push(c);
        }
        self.w += 1;
    }

    fn prepend(&mut self, prefix: &[u8]) {
        if let Some(b) = &mut self.buf {
            b.splice(0..0, prefix.iter().copied());
            self.w += prefix.len();
        }
    }

    fn finish(self, original: &[u8], vol_len: usize) -> Vec<u8> {
        match self.buf {
            None => original[..vol_len + self.w].to_vec(),
            Some(b) => [&original[..vol_len], &b[..self.w]].concat(),
        }
    }
}

/// `filepath.Clean`.
pub(crate) fn clean(os: Os, original: &[u8]) -> Vec<u8> {
    let vol_len = volume_name_len(os, original);
    let path = &original[vol_len..];
    if path.is_empty() {
        if vol_len > 1 && os.is_sep(original[0]) && os.is_sep(original[1]) {
            // UNC.
            return from_slash(os, original);
        }
        return [original, b"."].concat();
    }
    let rooted = os.is_sep(path[0]);
    let n = path.len();
    let mut out = LazyBuf {
        path,
        buf: None,
        w: 0,
    };
    let (mut r, mut dotdot) = (0, 0);
    if rooted {
        out.append(os.sep());
        r = 1;
        dotdot = 1;
    }
    while r < n {
        if os.is_sep(path[r]) {
            // Empty element.
            r += 1;
        } else if path[r] == b'.' && (r + 1 == n || os.is_sep(path[r + 1])) {
            // "." element.
            r += 1;
        } else if path[r] == b'.' && path[r + 1] == b'.' && (r + 2 == n || os.is_sep(path[r + 2])) {
            // ".." element: remove to the last separator.
            r += 2;
            if out.w > dotdot {
                out.w -= 1;
                while out.w > dotdot && !os.is_sep(out.index(out.w)) {
                    out.w -= 1;
                }
            } else if !rooted {
                if out.w > 0 {
                    out.append(os.sep());
                }
                out.append(b'.');
                out.append(b'.');
                dotdot = out.w;
            }
        } else {
            // A real element.
            if (rooted && out.w != 1) || (!rooted && out.w != 0) {
                out.append(os.sep());
            }
            while r < n && !os.is_sep(path[r]) {
                out.append(path[r]);
                r += 1;
            }
        }
    }
    if out.w == 0 {
        out.append(b'.');
    }
    if os == Os::Windows {
        post_clean(os, &mut out, vol_len);
    }
    from_slash(os, &out.finish(original, vol_len))
}

/// `filepathlite.postClean` (Windows): keeps a relative path from
/// becoming a drive-relative (`a/../c:` → `.\c:`) or Root Local Device
/// (`\??\`) path.
fn post_clean(os: Os, out: &mut LazyBuf<'_>, vol_len: usize) {
    if vol_len != 0 {
        return;
    }
    let Some(buf) = &out.buf else { return };
    for &c in buf {
        if os.is_sep(c) {
            break;
        }
        if c == b':' {
            out.prepend(&[b'.', os.sep()]);
            return;
        }
    }
    if buf.len() >= 3 && os.is_sep(buf[0]) && buf[1] == b'?' && buf[2] == b'?' {
        out.prepend(&[os.sep(), b'.']);
    }
}

/// `filepath.Join`.
pub(crate) fn join(os: Os, elems: &[&[u8]]) -> Vec<u8> {
    match os {
        Os::Unix => match elems.iter().position(|e| !e.is_empty()) {
            Some(i) => clean(os, &elems[i..].join(&b'/')),
            None => Vec::new(),
        },
        Os::Windows => {
            let mut b: Vec<u8> = Vec::new();
            let mut last = 0u8;
            for &e in elems {
                let mut e = e;
                if b.is_empty() {
                    // The first non-empty element is added unchanged.
                } else if os.is_sep(last) {
                    // Don't turn a non-UNC path into a UNC one.
                    while let Some((&c, rest)) = e.split_first() {
                        if !os.is_sep(c) {
                            break;
                        }
                        e = rest;
                    }
                    // `\` + `??` must not become a Root Local Device path.
                    if b.len() == 1 && e.starts_with(b"??") && (e.len() == 2 || os.is_sep(e[2])) {
                        b.extend_from_slice(br".\");
                    }
                } else if last == b':' {
                    // `C:` + `f` is `C:f`, relative to the drive's directory.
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
            clean(os, &b)
        }
    }
}

/// `filepath.Dir`.
pub(crate) fn dir(os: Os, path: &[u8]) -> Vec<u8> {
    let vol = volume_name_len(os, path);
    let mut i = path.len();
    while i > vol && !os.is_sep(path[i - 1]) {
        i -= 1;
    }
    let d = clean(os, &path[vol..i]);
    let vol = from_slash(os, &path[..vol]);
    if d == b"." && vol.len() > 2 {
        // UNC.
        return vol;
    }
    [vol, d].concat()
}

/// `filepath.Base`.
pub(crate) fn base(os: Os, path: &[u8]) -> Vec<u8> {
    if path.is_empty() {
        return b".".to_vec();
    }
    let mut path = path;
    while let Some((&c, rest)) = path.split_last() {
        if !os.is_sep(c) {
            break;
        }
        path = rest;
    }
    path = &path[volume_name_len(os, path)..];
    if let Some(i) = path.iter().rposition(|&c| os.is_sep(c)) {
        path = &path[i + 1..];
    }
    if path.is_empty() {
        return vec![os.sep()];
    }
    path.to_vec()
}

/// A Go path string as a native path.
pub(crate) fn to_path(bytes: &[u8]) -> PathBuf {
    #[cfg(unix)]
    {
        use std::os::unix::ffi::OsStrExt;
        PathBuf::from(std::ffi::OsStr::from_bytes(bytes))
    }
    // Go converts a path string to UTF-16 rune by rune, so each byte that
    // does not start valid UTF-8 becomes its own U+FFFD.
    #[cfg(not(unix))]
    {
        PathBuf::from(crate::go_lossy_utf8(bytes))
    }
}

/// A native path as a Go path string.
pub(crate) fn from_path(path: &Path) -> Vec<u8> {
    path.as_os_str().as_encoded_bytes().to_vec()
}

/// `filepath.EvalSymlinks`: `None` where Go returns an error.
pub(crate) fn eval_symlinks(os: Os, path: &[u8]) -> Option<Vec<u8>> {
    let walked = walk_symlinks(os, path)?;
    match os {
        Os::Unix => Some(walked),
        Os::Windows => to_norm(os, &walked),
    }
}

/// `filepath.walkSymlinks`.
fn walk_symlinks(os: Os, path: &[u8]) -> Option<Vec<u8>> {
    let mut path = path.to_vec();
    let mut vol_len = volume_name_len(os, &path);
    if vol_len < path.len() && os.is_sep(path[vol_len]) {
        vol_len += 1;
    }
    let mut vol = path[..vol_len].to_vec();
    let mut dest = vol.clone();
    let mut links_walked = 0;
    let mut start = vol_len;
    while start < path.len() {
        while start < path.len() && os.is_sep(path[start]) {
            start += 1;
        }
        let mut end = start;
        while end < path.len() && !os.is_sep(path[end]) {
            end += 1;
        }
        // On Windows, "." can be a symlink; its target is used when it is
        // absolute.
        let is_windows_dot = os == Os::Windows && &path[volume_name_len(os, &path)..] == b".";
        let component = &path[start..end];
        if end == start {
            break;
        } else if component == b"." && !is_windows_dot {
            start = end;
            continue;
        } else if component == b".." {
            // Back up to the previous component if possible; vol_len
            // includes any leading slash.
            match last_sep_after(os, &dest, vol_len) {
                Some(r) if &dest[r + 1..] != b".." => dest.truncate(r),
                _ => {
                    if dest.len() > vol_len {
                        dest.push(os.sep());
                    }
                    dest.extend_from_slice(b"..");
                }
            }
            start = end;
            continue;
        }

        // An ordinary component.
        if dest.len() > volume_name_len(os, &dest) && !os.is_sep(dest[dest.len() - 1]) {
            dest.push(os.sep());
        }
        dest.extend_from_slice(component);

        let meta = std::fs::symlink_metadata(to_path(&dest)).ok()?;
        if !meta.file_type().is_symlink() {
            if !meta.is_dir() && end < path.len() {
                // ENOTDIR.
                return None;
            }
            start = end;
            continue;
        }

        links_walked += 1;
        if links_walked > 255 {
            return None;
        }
        let link = from_path(&std::fs::read_link(to_path(&dest)).ok()?);
        if is_windows_dot && !is_abs(os, &link) {
            break;
        }
        path = [link.as_slice(), &path[end..]].concat();

        let v = volume_name_len(os, &link);
        if v > 0 {
            // A symlink to a drive name is an absolute path.
            let v = if v < link.len() && os.is_sep(link[v]) {
                v + 1
            } else {
                v
            };
            vol = link[..v].to_vec();
            dest = vol.clone();
            end = vol.len();
        } else if link.first().is_some_and(|&c| os.is_sep(c)) {
            // A symlink to an absolute path.
            dest = link[..1].to_vec();
            end = 1;
            vol = link[..1].to_vec();
            vol_len = 1;
        } else {
            // A relative symlink replaces the last component of dest.
            match last_sep_after(os, &dest, vol_len) {
                Some(r) => dest.truncate(r),
                None => dest.clone_from(&vol),
            }
            end = 0;
        }
        start = end;
    }
    Some(clean(os, &dest))
}

/// The index of the last separator in `s` at or after `min`.
fn last_sep_after(os: Os, s: &[u8], min: usize) -> Option<usize> {
    (min..s.len()).rev().find(|&i| os.is_sep(s[i]))
}

/// `filepath.toNorm` (Windows): the drive letter upper-cased and every
/// component in its on-disk case. Go asks `FindFirstFile` for each
/// component's name; this looks the name up in its directory listing,
/// preferring an exact match, then an ASCII case-insensitive one.
fn to_norm(os: Os, path: &[u8]) -> Option<Vec<u8>> {
    if path.is_empty() {
        return Some(Vec::new());
    }
    let vol_len = volume_name_len(os, path);
    let mut volume = from_slash(os, &path[..vol_len]);
    if volume.len() <= 2 {
        volume.make_ascii_uppercase();
    }
    let mut rest = &path[vol_len..];
    if rest.is_empty() || rest == b"." || rest == b"\\" {
        return Some([volume.as_slice(), rest].concat());
    }
    let mut norm: Vec<u8> = Vec::new();
    loop {
        let last = rest.iter().rposition(|&c| c == b'\\');
        if &rest[last.map_or(0, |i| i + 1)..] == b".." {
            norm = [rest, b"\\", &norm].concat();
            break;
        }
        let name = norm_base(&[volume.as_slice(), rest].concat())?;
        norm = [name.as_slice(), b"\\", &norm].concat();
        match last {
            None => break,
            Some(0) => {
                norm.insert(0, b'\\');
                break;
            }
            Some(i) => rest = &rest[..i],
        }
    }
    norm.pop();
    Some([volume, norm].concat())
}

/// The last element of `path` in its on-disk case (Go's `normBase`).
fn norm_base(path: &[u8]) -> Option<Vec<u8>> {
    let full = to_path(path);
    let name = full.file_name()?.to_owned();
    std::fs::symlink_metadata(&full).ok()?;
    let parent = full.parent().filter(|p| !p.as_os_str().is_empty());
    let entries = std::fs::read_dir(parent.unwrap_or(Path::new("."))).ok()?;
    let mut folded = None;
    for entry in entries.flatten() {
        let found = entry.file_name();
        if found == name {
            return Some(from_path(Path::new(&found)));
        }
        if found.eq_ignore_ascii_case(&name) {
            folded = Some(from_path(Path::new(&found)));
        }
    }
    // No entry by that name: an 8.3 short name (`RUNNER~1`), which a
    // listing does not show but FindFirstFile resolves to the long name.
    // canonicalize gives the long name too; symlinks were already
    // resolved by walk_symlinks, so it names the same entry.
    Some(
        folded
            .or_else(|| long_name(&full))
            .unwrap_or_else(|| from_path(Path::new(&name))),
    )
}

#[cfg(windows)]
fn long_name(full: &Path) -> Option<Vec<u8>> {
    let c = std::fs::canonicalize(full).ok()?;
    Some(from_path(Path::new(c.file_name()?)))
}

#[cfg(not(windows))]
fn long_name(_: &Path) -> Option<Vec<u8>> {
    None
}

#[cfg(test)]
mod tests {
    use super::*;

    fn s(b: Vec<u8>) -> String {
        String::from_utf8(b).expect("utf-8")
    }

    // Go's cleantests, nonwincleantests and wincleantests.
    const CLEAN: &[(&str, &str)] = &[
        ("abc", "abc"),
        ("abc/def", "abc/def"),
        ("a/b/c", "a/b/c"),
        (".", "."),
        ("..", ".."),
        ("../..", "../.."),
        ("../../abc", "../../abc"),
        ("/abc", "/abc"),
        ("/", "/"),
        ("", "."),
        ("abc/", "abc"),
        ("abc/def/", "abc/def"),
        ("a/b/c/", "a/b/c"),
        ("./", "."),
        ("../", ".."),
        ("../../", "../.."),
        ("/abc/", "/abc"),
        ("abc//def//ghi", "abc/def/ghi"),
        ("abc//", "abc"),
        ("abc/./def", "abc/def"),
        ("/./abc/def", "/abc/def"),
        ("abc/.", "abc"),
        ("abc/def/ghi/../jkl", "abc/def/jkl"),
        ("abc/def/../ghi/../jkl", "abc/jkl"),
        ("abc/def/..", "abc"),
        ("abc/def/../..", "."),
        ("/abc/def/../..", "/"),
        ("abc/def/../../..", ".."),
        ("/abc/def/../../..", "/"),
        ("abc/def/../../../ghi/jkl/../../../mno", "../../mno"),
        ("/../abc", "/abc"),
        ("a/../b:/../../c", "../c"),
        ("abc/./../def", "def"),
        ("abc//./../def", "def"),
        ("abc/../../././../def", "../../def"),
    ];
    const UNIX_CLEAN: &[(&str, &str)] =
        &[("//abc", "/abc"), ("///abc", "/abc"), ("//abc//", "/abc")];
    const WIN_CLEAN: &[(&str, &str)] = &[
        (r"c:", r"c:."),
        (r"c:\", r"c:\"),
        (r"c:\abc", r"c:\abc"),
        (r"c:abc\..\..\.\.\..\def", r"c:..\..\def"),
        (r"c:\abc\def\..\..", r"c:\"),
        (r"c:\..\abc", r"c:\abc"),
        (r"c:..\abc", r"c:..\abc"),
        (r"c:\b:\..\..\..\d", r"c:\d"),
        (r"\", r"\"),
        (r"/", r"\"),
        (r"\\i\..\c$", r"\\i\..\c$"),
        (r"\\i\..\i\c$", r"\\i\..\i\c$"),
        (r"\\i\..\I\c$", r"\\i\..\I\c$"),
        (r"\\host\share\foo\..\bar", r"\\host\share\bar"),
        (r"//host/share/foo/../baz", r"\\host\share\baz"),
        (r"\\host\share\foo\..\..\..\..\bar", r"\\host\share\bar"),
        (r"\\.\C:\a\..\..\..\..\bar", r"\\.\C:\bar"),
        (r"\\.\C:\\\\a", r"\\.\C:\a"),
        (r"\\a\b\..\c", r"\\a\b\c"),
        (r"\\a\b", r"\\a\b"),
        (r".\c:", r".\c:"),
        (r".\c:\foo", r".\c:\foo"),
        (r".\c:foo", r".\c:foo"),
        (r"//abc", r"\\abc"),
        (r"///abc", r"\\\abc"),
        (r"//abc//", r"\\abc\\"),
        (r"\\?\C:\", r"\\?\C:\"),
        (r"\\?\C:\a", r"\\?\C:\a"),
        (r"a/../c:", r".\c:"),
        (r"a\..\c:", r".\c:"),
        (r"a/../c:/a", r".\c:\a"),
        (r"a/../../c:", r"..\c:"),
        (r"foo:bar", r"foo:bar"),
        (r"/a/../??/a", r"\.\??\a"),
    ];

    #[test]
    fn clean_matches_go_tables() {
        for &(input, want) in CLEAN.iter().chain(UNIX_CLEAN) {
            assert_eq!(
                s(clean(Os::Unix, input.as_bytes())),
                want,
                "unix Clean({input:?})"
            );
            assert_eq!(
                s(clean(Os::Unix, want.as_bytes())),
                want,
                "unix Clean({want:?})"
            );
        }
        for &(input, want) in CLEAN {
            let want = s(from_slash(Os::Windows, want.as_bytes()));
            assert_eq!(
                s(clean(Os::Windows, input.as_bytes())),
                want,
                "windows Clean({input:?})"
            );
        }
        for &(input, want) in WIN_CLEAN {
            assert_eq!(
                s(clean(Os::Windows, input.as_bytes())),
                want,
                "windows Clean({input:?})"
            );
            assert_eq!(
                s(clean(Os::Windows, want.as_bytes())),
                want,
                "windows Clean({want:?})"
            );
        }
    }

    // Go's jointests, nonwinjointests and winjointests.
    const JOIN: &[(&[&str], &str)] = &[
        (&[], ""),
        (&[""], ""),
        (&["/"], "/"),
        (&["a"], "a"),
        (&["a", "b"], "a/b"),
        (&["a", ""], "a"),
        (&["", "b"], "b"),
        (&["/", "a"], "/a"),
        (&["/", "a/b"], "/a/b"),
        (&["/", ""], "/"),
        (&["/a", "b"], "/a/b"),
        (&["a", "/b"], "a/b"),
        (&["/a", "/b"], "/a/b"),
        (&["a/", "b"], "a/b"),
        (&["a/", ""], "a"),
        (&["", ""], ""),
        (&["/", "a", "b"], "/a/b"),
    ];
    const WIN_JOIN: &[(&[&str], &str)] = &[
        (&[r"directory", r"file"], r"directory\file"),
        (&[r"C:\Windows\", r"System32"], r"C:\Windows\System32"),
        (&[r"C:\Windows\", r""], r"C:\Windows"),
        (&[r"C:\", r"Windows"], r"C:\Windows"),
        (&[r"C:", r"a"], r"C:a"),
        (&[r"C:", r"a\b"], r"C:a\b"),
        (&[r"C:", r"a", r"b"], r"C:a\b"),
        (&[r"C:", r"", r"b"], r"C:b"),
        (&[r"C:", r"", r"", r"b"], r"C:b"),
        (&[r"C:", r""], r"C:."),
        (&[r"C:", r"", r""], r"C:."),
        (&[r"C:", r"\a"], r"C:\a"),
        (&[r"C:", r"", r"\a"], r"C:\a"),
        (&[r"C:.", r"a"], r"C:a"),
        (&[r"C:a", r"b"], r"C:a\b"),
        (&[r"C:a", r"b", r"d"], r"C:a\b\d"),
        (&[r"\\host\share", r"foo"], r"\\host\share\foo"),
        (&[r"\\host\share\foo"], r"\\host\share\foo"),
        (&[r"//host/share", r"foo/bar"], r"\\host\share\foo\bar"),
        (&[r"\"], r"\"),
        (&[r"\", r""], r"\"),
        (&[r"\", r"a"], r"\a"),
        (&[r"\\", r"a"], r"\\a"),
        (&[r"\", r"a", r"b"], r"\a\b"),
        (&[r"\\", r"a", r"b"], r"\\a\b"),
        (&[r"\", r"\\a\b", r"c"], r"\a\b\c"),
        (&[r"\\a", r"b", r"c"], r"\\a\b\c"),
        (&[r"\\a\", r"b", r"c"], r"\\a\b\c"),
        (&[r"//", r"a"], r"\\a"),
        (&[r"a:\b\c", r"x\..\y:\..\..\z"], r"a:\b\z"),
        (&[r"\", r"??\a"], r"\.\??\a"),
    ];

    fn bytes_elems<'a>(elems: &[&'a str]) -> Vec<&'a [u8]> {
        elems.iter().map(|e| e.as_bytes()).collect()
    }

    #[test]
    fn join_matches_go_tables() {
        for &(elems, want) in JOIN.iter().chain(&[(&["//", "a"][..], "/a")]) {
            assert_eq!(
                s(join(Os::Unix, &bytes_elems(elems))),
                want,
                "unix Join{elems:?}"
            );
        }
        for &(elems, want) in JOIN {
            let want = s(from_slash(Os::Windows, want.as_bytes()));
            assert_eq!(
                s(join(Os::Windows, &bytes_elems(elems))),
                want,
                "windows Join{elems:?}"
            );
        }
        for &(elems, want) in WIN_JOIN {
            assert_eq!(
                s(join(Os::Windows, &bytes_elems(elems))),
                want,
                "windows Join{elems:?}"
            );
        }
    }

    #[test]
    fn dir_and_base_match_go_tables() {
        let dirs = [
            ("", "."),
            (".", "."),
            ("/.", "/"),
            ("/", "/"),
            ("/foo", "/"),
            ("x/", "x"),
            ("abc", "."),
            ("abc/def", "abc"),
            ("a/b/.x", "a/b"),
            ("a/b/c.", "a/b"),
            ("a/b/c.x", "a/b"),
        ];
        for (input, want) in dirs.iter().chain(&[("////", "/")]) {
            assert_eq!(
                s(dir(Os::Unix, input.as_bytes())),
                *want,
                "unix Dir({input:?})"
            );
        }
        for (input, want) in dirs {
            let want = s(clean(Os::Windows, want.as_bytes()));
            assert_eq!(
                s(dir(Os::Windows, input.as_bytes())),
                want,
                "windows Dir({input:?})"
            );
        }
        for (input, want) in [
            (r"c:\", r"c:\"),
            (r"c:.", r"c:."),
            (r"c:\a\b", r"c:\a"),
            (r"c:a\b", r"c:a"),
            (r"c:a\b\c", r"c:a\b"),
            (r"\\host\share", r"\\host\share"),
            (r"\\host\share\", r"\\host\share\"),
            (r"\\host\share\a", r"\\host\share\"),
            (r"\\host\share\a\b", r"\\host\share\a"),
            (r"\\\\", r"\\\\"),
        ] {
            assert_eq!(
                s(dir(Os::Windows, input.as_bytes())),
                want,
                "windows Dir({input:?})"
            );
        }
        let bases = [
            ("", "."),
            (".", "."),
            ("/.", "."),
            ("/", "/"),
            ("////", "/"),
            ("x/", "x"),
            ("abc", "abc"),
            ("abc/def", "def"),
            ("a/b/.x", ".x"),
            ("a/b/c.", "c."),
            ("a/b/c.x", "c.x"),
        ];
        for (input, want) in bases {
            assert_eq!(
                s(base(Os::Unix, input.as_bytes())),
                want,
                "unix Base({input:?})"
            );
            let want = s(clean(Os::Windows, want.as_bytes()));
            assert_eq!(
                s(base(Os::Windows, input.as_bytes())),
                want,
                "windows Base({input:?})"
            );
        }
        for (input, want) in [
            (r"c:\", r"\"),
            (r"c:.", r"."),
            (r"c:\a\b", r"b"),
            (r"c:a\b", r"b"),
            (r"c:a\b\c", r"c"),
            (r"\\host\share\", r"\"),
            (r"\\host\share\a", r"a"),
            (r"\\host\share\a\b", r"b"),
        ] {
            assert_eq!(
                s(base(Os::Windows, input.as_bytes())),
                want,
                "windows Base({input:?})"
            );
        }
    }

    #[test]
    fn is_abs_matches_go_tables() {
        let unix = [
            ("", false),
            ("/", true),
            ("/usr/bin/gcc", true),
            ("..", false),
            ("/a/../bb", true),
            (".", false),
            ("./", false),
            ("lala", false),
        ];
        for (input, want) in unix {
            assert_eq!(
                is_abs(Os::Unix, input.as_bytes()),
                want,
                "unix IsAbs({input:?})"
            );
            assert!(
                !is_abs(Os::Windows, input.as_bytes()),
                "windows IsAbs({input:?})"
            );
            let drive = format!("c:{input}");
            assert_eq!(
                is_abs(Os::Windows, drive.as_bytes()),
                want,
                "windows IsAbs({drive:?})"
            );
        }
        for (input, want) in [
            (r"C:\", true),
            (r"c\", false),
            (r"c::", false),
            (r"c:", false),
            (r"/", false),
            (r"\", false),
            (r"\Windows", false),
            (r"c:a\b", false),
            (r"c:\a\b", true),
            (r"c:/a/b", true),
            (r"\\host\share", true),
            (r"\\host\share\", true),
            (r"\\host\share\foo", true),
            (r"//host/share/foo/bar", true),
            (r"\\?\a\b\c", true),
            (r"\??\a\b\c", true),
        ] {
            assert_eq!(
                is_abs(Os::Windows, input.as_bytes()),
                want,
                "windows IsAbs({input:?})"
            );
        }
    }

    #[test]
    fn volume_name_matches_go_table() {
        for (input, want) in [
            (r"c:/foo/bar", r"c:"),
            (r"c:", r"c:"),
            (r"c:\", r"c:"),
            (r"2:", r"2:"),
            (r"", r""),
            (r"\\\host", r"\\\host"),
            (r"\\\host\", r"\\\host"),
            (r"\\\host\share", r"\\\host"),
            (r"\\\host\\share", r"\\\host"),
            (r"\\host", r"\\host"),
            (r"//host", r"\\host"),
            (r"\\host\", r"\\host\"),
            (r"//host/", r"\\host\"),
            (r"\\host\share", r"\\host\share"),
            (r"//host/share", r"\\host\share"),
            (r"\\host\share\", r"\\host\share"),
            (r"//host/share/", r"\\host\share"),
            (r"\\host\share\foo", r"\\host\share"),
            (r"//host/share/foo", r"\\host\share"),
            (r"\\host\share\\foo\\\bar\\\\baz", r"\\host\share"),
            (r"//host/share//foo///bar////baz", r"\\host\share"),
            (r"\\host\share\foo\..\bar", r"\\host\share"),
            (r"//host/share/foo/../bar", r"\\host\share"),
            (r"//.", r"\\."),
            (r"//./", r"\\.\"),
            (r"//./NUL", r"\\.\NUL"),
            (r"//?", r"\\?"),
            (r"//?/", r"\\?\"),
            (r"//?/NUL", r"\\?\NUL"),
            (r"/??", r"\??"),
            (r"/??/", r"\??\"),
            (r"/??/NUL", r"\??\NUL"),
            (r"//./a/b", r"\\.\a"),
            (r"//./C:", r"\\.\C:"),
            (r"//./C:/", r"\\.\C:"),
            (r"//./C:/a/b/c", r"\\.\C:"),
            (r"//./UNC/host/share/a/b/c", r"\\.\UNC\host\share"),
            (r"//./UNC/host", r"\\.\UNC\host"),
            (r"//./UNC/host\", r"\\.\UNC\host\"),
            (r"//./UNC", r"\\.\UNC"),
            (r"//./UNC/", r"\\.\UNC\"),
            (r"\\?\x", r"\\?\x"),
            (r"\??\x", r"\??\x"),
        ] {
            let n = volume_name_len(Os::Windows, input.as_bytes());
            assert_eq!(
                s(from_slash(Os::Windows, &input.as_bytes()[..n])),
                want,
                "VolumeName({input:?})"
            );
            assert_eq!(volume_name_len(Os::Unix, input.as_bytes()), 0);
        }
    }

    #[test]
    fn slashes_convert_only_on_windows() {
        assert_eq!(to_slash(Os::Unix, br"a\b/c"), br"a\b/c");
        assert_eq!(from_slash(Os::Unix, br"a\b/c"), br"a\b/c");
        assert_eq!(to_slash(Os::Windows, br"a\b/c"), b"a/b/c");
        assert_eq!(from_slash(Os::Windows, br"a\b/c"), br"a\b\c");
        assert_eq!(Os::Unix.sep(), b'/');
        assert_eq!(Os::Windows.sep(), b'\\');
        assert!(!Os::Unix.is_sep(b'\\'));
        assert!(Os::Windows.is_sep(b'\\') && Os::Windows.is_sep(b'/'));
    }

    // Go's IsAbs on Windows: a volume that starts with only one separator
    // (`\??`) is not absolute unless a separator follows it. Expected
    // values from a verbatim copy of internal/filepathlite's Windows code
    // run on darwin.
    #[test]
    fn is_abs_single_separator_volume_on_windows() {
        assert!(!is_abs(Os::Windows, br"\??"));
        assert!(!is_abs(Os::Windows, br"\??\a"));
        assert!(is_abs(Os::Windows, br"\??\a\"));
    }

    // Go's Windows join adds `.\` only after a lone `\` and before a `??`
    // element; a longer element (`??a`) stays as it is. Expected values
    // from a verbatim copy of path/filepath's Windows join run on darwin.
    #[test]
    fn join_root_local_device_guard_on_windows() {
        for (elems, want) in [
            (&[r"\", r"??"][..], r"\.\??"),
            (&[r"\", r"??a"][..], r"\??a"),
            (&[r"/", r"??a"][..], r"\.\??a"),
        ] {
            assert_eq!(
                s(join(Os::Windows, &bytes_elems(elems))),
                want,
                "windows Join{elems:?}"
            );
        }
    }

    // Go's toNorm on inputs that never reach normBase: special cases and
    // `..` elements. Expected values from a verbatim copy of
    // path/filepath/symlink_windows.go's toNorm run on darwin with a
    // normBase that always fails.
    #[test]
    fn to_norm_without_lookups_matches_go() {
        for (input, want) in [
            ("", ""),
            ("c:", "C:"),
            ("c:.", "C:."),
            (r"c:\", r"C:\"),
            ("..", ".."),
            (r"..\..", r"..\.."),
            (r"C:..\..", r"C:..\.."),
            (r"\..", r"\.."),
        ] {
            assert_eq!(
                to_norm(Os::Windows, input.as_bytes()).map(s).as_deref(),
                Some(want),
                "toNorm({input:?})"
            );
        }
    }

    /// A fresh directory with no symlinks in its own path, removed on drop.
    struct Scratch(PathBuf);

    impl Scratch {
        fn new(parent: &Path, tag: &str) -> Scratch {
            use std::sync::atomic::{AtomicU32, Ordering};
            static N: AtomicU32 = AtomicU32::new(0);
            let name = format!(
                "peng-core-gopath-{tag}-{}-{}",
                std::process::id(),
                N.fetch_add(1, Ordering::Relaxed)
            );
            let dir = parent.join(name);
            std::fs::create_dir(&dir).expect("create scratch dir");
            Scratch(std::fs::canonicalize(&dir).expect("canonicalize"))
        }
    }

    impl Drop for Scratch {
        fn drop(&mut self) {
            let _ = std::fs::remove_dir_all(&self.0);
        }
    }

    // normBase returns the directory entry's own name.
    #[test]
    fn norm_base_names_the_entry() {
        let dir = Scratch::new(&std::env::temp_dir(), "norm");
        std::fs::write(dir.0.join("MixedCase.db"), b"").expect("write");
        std::fs::write(dir.0.join("other.db"), b"").expect("write");
        let path = from_path(&dir.0.join("MixedCase.db"));
        assert_eq!(norm_base(&path).map(s).as_deref(), Some("MixedCase.db"));
        assert_eq!(norm_base(&from_path(&dir.0.join("absent"))), None);
        // A bare name is looked up in the current directory (the crate's
        // own, under cargo test and nextest).
        assert_eq!(
            norm_base(b"Cargo.toml").map(s).as_deref(),
            Some("Cargo.toml")
        );
    }

    // Go's EvalSymlinks on Unix. Expected values from Go 1.26
    // filepath.EvalSymlinks on darwin over the same tree (`B` is the
    // tree's root).
    #[cfg(unix)]
    #[test]
    fn walk_symlinks_matches_go_on_unix() {
        use std::os::unix::fs::symlink;
        let dir = Scratch::new(&std::env::temp_dir(), "walk");
        let b = &dir.0;
        std::fs::create_dir_all(b.join("a/sub")).expect("mkdir");
        std::fs::write(b.join("f"), b"").expect("write");
        symlink("a", b.join("rel")).expect("symlink");
        std::fs::create_dir(b.join("links")).expect("mkdir");
        // l0 -> l1 -> ... -> l255 -> ../a: 256 links from l0, 255 from l1.
        for i in 0..256 {
            let target = if i == 255 {
                "../a".to_owned()
            } else {
                format!("l{}", i + 1)
            };
            symlink(target, b.join(format!("links/l{i}"))).expect("symlink");
        }
        let root = s(from_path(b));
        for (suffix, want) in [
            ("/a/", Some("B/a")),
            ("/a/./..", Some("B")),
            ("/a/sub/..", Some("B/a")),
            ("/a/sub/../..", Some("B")),
            ("/f/.", None),
            ("/f/", None),
            ("/f/..", None),
            ("/rel", Some("B/a")),
            ("/rel/sub", Some("B/a/sub")),
            ("/links/l1", Some("B/a")),
            ("/links/l0", None),
        ] {
            let input = format!("{root}{suffix}");
            let want = want.map(|w| w.replacen('B', &root, 1));
            assert_eq!(
                walk_symlinks(Os::Unix, input.as_bytes()).map(s),
                want,
                "EvalSymlinks(B{suffix:?})"
            );
            assert_eq!(
                eval_symlinks(Os::Unix, input.as_bytes()).map(s),
                want,
                "EvalSymlinks(B{suffix:?})"
            );
        }
        // Only ".." elements: nothing is looked up.
        for p in ["..", "../..", "../../.."] {
            assert_eq!(
                walk_symlinks(Os::Unix, p.as_bytes()).map(s).as_deref(),
                Some(p),
                "EvalSymlinks({p:?})"
            );
        }
    }

    // Go's walkSymlinks with Windows path rules, on a Unix filesystem:
    // `//tmp/<name>` is a UNC volume to the Windows flavor and the
    // directory /tmp/<name> to the OS, so links in it are looked up
    // without a `\` ever joining two components. Expected values from a
    // verbatim copy of path/filepath's walkSymlinks and Windows
    // filepathlite (GOOS check set to windows) run on darwin over the same
    // tree.
    #[cfg(unix)]
    #[test]
    fn walk_symlinks_windows_volume_links() {
        use std::os::unix::fs::symlink;
        let dir = Scratch::new(Path::new("/tmp"), "win");
        let name = s(from_path(dir.0.file_name().expect("name").as_ref()));
        std::fs::create_dir(dir.0.join("sub")).expect("mkdir");
        symlink(r"C:\", dir.0.join("d")).expect("symlink");
        symlink("C:", dir.0.join("e")).expect("symlink");
        symlink("sub", dir.0.join("r")).expect("symlink");
        let unc = format!(r"\\tmp\{name}");
        for (link, want) in [
            ("d", r"C:\".to_owned()),
            ("e", "C:.".to_owned()),
            ("r", format!(r"{unc}\sub")),
        ] {
            let input = format!("//tmp/{name}/{link}");
            assert_eq!(
                walk_symlinks(Os::Windows, input.as_bytes()).map(s),
                Some(want),
                "walkSymlinks({input:?})"
            );
        }
    }

    #[test]
    fn native_flavor_matches_the_platform() {
        assert_eq!(NATIVE == Os::Windows, std::path::MAIN_SEPARATOR == '\\');
        let here = std::env::current_dir().expect("cwd");
        assert_eq!(to_path(&from_path(&here)), here);
    }
}
