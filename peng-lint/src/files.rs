//! Finding the files to lint: paths, directories and glob patterns, minus
//! excluded paths, optionally narrowed to files changed since a git ref.

use std::collections::{HashMap, HashSet};
use std::path::{Path, PathBuf};
use std::process::Command;

/// Expands `patterns` into a sorted, de-duplicated list of files.
///
/// - A directory means every `*.sql` file under it, recursively (symlinked
///   directories are not followed).
/// - An existing file is that file, even if its name has glob characters.
/// - Otherwise a pattern with `*`, `?` or `[` is a glob, as in squawk.
///
/// A pattern that matches no file is an error unless `allow_unmatched`,
/// and so is a run where the exclusions remove every file found: in CI,
/// a typo in a path or an over-broad exclusion must not turn into a
/// passing lint. `excluded` globs are matched against each path as it was
/// found. The same file reached through two spellings (`db/a.sql`,
/// `./db/a.sql`) is linted once, under the first spelling in sorted order.
pub fn discover(
    patterns: &[String],
    excluded: &[glob::Pattern],
    allow_unmatched: bool,
) -> Result<Vec<PathBuf>, String> {
    let mut out = Vec::new();
    for pat in patterns {
        let before = out.len();
        let p = Path::new(pat);
        if p.is_dir() {
            walk(p, &mut out)?;
        } else if p.is_file() {
            out.push(p.to_owned());
        } else if pat.contains(['*', '?', '[']) {
            let paths = glob::glob(pat).map_err(|e| format!("bad pattern {pat:?}: {e}"))?;
            for entry in paths {
                let path = entry.map_err(|e| format!("{pat}: {e}"))?;
                if path.is_dir() {
                    walk(&path, &mut out)?;
                } else {
                    out.push(path);
                }
            }
        }
        if out.len() == before && !allow_unmatched {
            return Err(format!("no files match {pat:?}"));
        }
    }
    let found = out.len();
    out.retain(|p| {
        let s = p.to_string_lossy();
        !excluded.iter().any(|g| g.matches(&s))
    });
    if out.is_empty() && found > 0 && !allow_unmatched {
        return Err(format!(
            "all {found} file(s) found are excluded by the exclude paths; nothing would be linted"
        ));
    }
    out.sort();
    let mut seen = HashSet::new();
    out.retain(|p| seen.insert(p.canonicalize().unwrap_or_else(|_| p.clone())));
    Ok(out)
}

fn walk(dir: &Path, out: &mut Vec<PathBuf>) -> Result<(), String> {
    let entries = std::fs::read_dir(dir).map_err(|e| format!("{}: {e}", dir.display()))?;
    for entry in entries {
        let entry = entry.map_err(|e| format!("{}: {e}", dir.display()))?;
        let path = entry.path();
        let ft = entry
            .file_type()
            .map_err(|e| format!("{}: {e}", path.display()))?;
        if ft.is_dir() {
            walk(&path, out)?;
        } else if is_sql(&path) && path.is_file() {
            out.push(path);
        }
    }
    Ok(())
}

fn is_sql(p: &Path) -> bool {
    p.extension().is_some_and(|e| e.eq_ignore_ascii_case("sql"))
}

/// Files added, copied, modified, renamed or changed in type (for
/// example replaced by a symlink) since the merge base of `base` and the
/// working tree, plus untracked files that are not ignored, as canonical
/// paths. Deleted files are not included. `anchor` is a directory inside
/// the repository, so this works when peng-lint runs from outside it.
///
/// Each path maps to whether the file is new: added (or copied) since the
/// merge base, or untracked. A modified, renamed or retyped file existed
/// before; a migration in it may already have shipped.
pub fn changed_since(base: &str, anchor: &Path) -> Result<HashMap<PathBuf, bool>, String> {
    if base.starts_with('-') {
        return Err(format!("--since {base:?}: not a git ref"));
    }
    let root = git(Some(anchor), &["rev-parse", "--show-toplevel"])?;
    let root = PathBuf::from(root.trim_end_matches(['\n', '\r']));
    let diff = git(
        Some(&root),
        &[
            "diff",
            "--name-status",
            "-z",
            "--diff-filter=ACMRT",
            "--merge-base",
            base,
            "--",
        ],
    )
    .map_err(|e| {
        format!("{e}\nhint: in CI, fetch enough history for the merge base (actions/checkout: fetch-depth: 0)")
    })?;
    let untracked = git(
        Some(&root),
        &["ls-files", "-z", "--others", "--exclude-standard"],
    )?;
    let mut map = HashMap::new();
    let mut add = |rel: &str, new: bool| {
        if let Ok(abs) = root.join(rel).canonicalize() {
            map.insert(abs, new);
        }
    };
    // --name-status -z: STATUS\0PATH\0, or STATUS\0OLD\0NEW\0 for a
    // rename (R) or copy (C).
    let mut fields = diff.split('\0').filter(|f| !f.is_empty());
    while let Some(status) = fields.next() {
        let two_paths = status.starts_with('R') || status.starts_with('C');
        let Some(mut path) = fields.next() else { break };
        if two_paths {
            let Some(to) = fields.next() else { break };
            path = to;
        }
        add(path, status.starts_with('A') || status.starts_with('C'));
    }
    for rel in untracked.split('\0').filter(|f| !f.is_empty()) {
        add(rel, true);
    }
    Ok(map)
}

fn git(dir: Option<&Path>, args: &[&str]) -> Result<String, String> {
    let mut cmd = Command::new("git");
    if let Some(d) = dir {
        cmd.arg("-C").arg(d);
    }
    // Paths come back verbatim, not C-quoted, when -z is used; for
    // rev-parse there is nothing to quote.
    cmd.args(args);
    let out = cmd
        .output()
        .map_err(|e| format!("--since needs git: {e}"))?;
    if !out.status.success() {
        let stderr = String::from_utf8_lossy(&out.stderr);
        return Err(format!("git {}: {}", args.join(" "), stderr.trim_end()));
    }
    String::from_utf8(out.stdout)
        .map_err(|_| format!("git {}: output is not UTF-8", args.join(" ")))
}

#[cfg(test)]
mod tests {
    use super::*;

    fn touch(p: &Path) {
        std::fs::create_dir_all(p.parent().unwrap()).unwrap();
        std::fs::write(p, "SELECT 1;\n").unwrap();
    }

    #[test]
    fn directories_globs_files_and_exclusions() {
        let tmp = tempfile::tempdir().unwrap();
        let t = tmp.path();
        touch(&t.join("m/001_a.sql"));
        touch(&t.join("m/sub/002_b.SQL"));
        touch(&t.join("m/readme.md"));
        touch(&t.join("other.sql"));
        let s = |p: &Path| p.to_string_lossy().into_owned();

        let got = discover(&[s(&t.join("m"))], &[], false).unwrap();
        assert_eq!(got, vec![t.join("m/001_a.sql"), t.join("m/sub/002_b.SQL")]);

        let got = discover(&[s(&t.join("*.sql")), s(&t.join("other.sql"))], &[], false).unwrap();
        assert_eq!(got, vec![t.join("other.sql")]);

        let ex = glob::Pattern::new(&s(&t.join("m/sub/*"))).unwrap();
        let got = discover(&[s(&t.join("m"))], &[ex], false).unwrap();
        assert_eq!(got, vec![t.join("m/001_a.sql")]);
    }

    #[test]
    fn literal_file_with_glob_characters() {
        let tmp = tempfile::tempdir().unwrap();
        let f = tmp.path().join("[draft] x.sql");
        touch(&f);
        let got = discover(&[f.to_string_lossy().into_owned()], &[], false).unwrap();
        assert_eq!(got, vec![f]);
    }

    #[test]
    fn everything_excluded_is_an_error() {
        let tmp = tempfile::tempdir().unwrap();
        let t = tmp.path();
        touch(&t.join("m/001_a.sql"));
        let all = glob::Pattern::new("*").unwrap();
        let dir = t.join("m").to_string_lossy().into_owned();
        let e = discover(
            std::slice::from_ref(&dir),
            std::slice::from_ref(&all),
            false,
        )
        .unwrap_err();
        assert!(e.contains("excluded"), "{e}");
        assert!(discover(&[dir], &[all], true).unwrap().is_empty());
    }

    #[test]
    fn same_file_two_spellings_once() {
        let tmp = tempfile::tempdir().unwrap();
        let t = tmp.path();
        touch(&t.join("m/a.sql"));
        let plain = t.join("m/a.sql").to_string_lossy().into_owned();
        let dotted = t.join("m/./a.sql").to_string_lossy().into_owned();
        let got = discover(&[dotted, plain], &[], false).unwrap();
        assert_eq!(got.len(), 1, "{got:?}");
    }

    #[test]
    fn unmatched_patterns() {
        let tmp = tempfile::tempdir().unwrap();
        let missing = tmp.path().join("nope.sql").to_string_lossy().into_owned();
        let e = discover(std::slice::from_ref(&missing), &[], false).unwrap_err();
        assert!(e.contains("no files match"), "{e}");
        assert_eq!(
            discover(&[missing], &[], true).unwrap(),
            Vec::<PathBuf>::new()
        );
        let glob = tmp.path().join("*.sql").to_string_lossy().into_owned();
        assert!(discover(&[glob], &[], false).is_err());
    }
}
