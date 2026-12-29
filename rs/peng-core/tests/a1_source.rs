//! Migration discovery (contract 5.2) against Go's `CollectMigrations`.
//!
//! The expected messages and results were checked with a copy of
//! `collect.go` run by Go 1.26 on darwin over the same directory layouts.
//! The OS error text after `read migrations dir <dir>: ` and
//! `read <path>: ` is informational (contract 4.1), so only the prefix is
//! compared for those.

use std::borrow::Cow;
use std::fs;
use std::path::{Path, PathBuf};

use peng_core::{
    Category, DirSource, EmbeddedMigration, Error, MemorySource, Migration, MigrationSource,
    StaticSource, collect, join_label,
};

/// A fresh, empty directory for one test.
fn scratch(test: &str) -> PathBuf {
    let dir = Path::new(env!("CARGO_TARGET_TMPDIR"))
        .join("a1_source")
        .join(test);
    if dir.exists() {
        restore_permissions(&dir);
        fs::remove_dir_all(&dir).expect("clear scratch dir");
    }
    fs::create_dir_all(&dir).expect("create scratch dir");
    dir
}

#[cfg(unix)]
fn restore_permissions(dir: &Path) {
    use std::os::unix::fs::PermissionsExt;
    for entry in walk(dir) {
        if !entry.is_symlink() {
            let _ = fs::set_permissions(&entry, fs::Permissions::from_mode(0o755));
        }
    }
}

#[cfg(not(unix))]
fn restore_permissions(_dir: &Path) {}

#[cfg(unix)]
fn walk(dir: &Path) -> Vec<PathBuf> {
    use std::os::unix::fs::PermissionsExt;
    let mut out = vec![dir.to_path_buf()];
    let _ = fs::set_permissions(dir, fs::Permissions::from_mode(0o755));
    if let Ok(entries) = fs::read_dir(dir) {
        for e in entries.flatten() {
            let p = e.path();
            if e.file_type().is_ok_and(|t| t.is_dir()) {
                out.extend(walk(&p));
            } else {
                out.push(p);
            }
        }
    }
    out
}

fn write(path: &Path, body: &[u8]) {
    fs::create_dir_all(path.parent().expect("parent")).expect("mkdir");
    fs::write(path, body).expect("write");
}

fn text(p: &Path) -> String {
    p.to_str().expect("UTF-8 scratch path").to_owned()
}

/// The label Go builds for `file` (with `/`) under the clean `dir`.
fn label(dir: &Path, file: &str) -> String {
    format!(
        "{}{}{}",
        text(dir),
        std::path::MAIN_SEPARATOR,
        file.replace('/', std::path::MAIN_SEPARATOR_STR)
    )
}

fn ids(ms: &[Migration]) -> Vec<(String, String)> {
    ms.iter()
        .map(|m| (m.version.clone(), m.name.clone()))
        .collect()
}

fn pair_error(err: &Error, message: &str) {
    assert_eq!(err.category, Category::MigrationPair, "{err:?}");
    assert_eq!(err.message, message);
}

fn mem(version: &str, name: &str) -> Migration {
    Migration {
        version: version.to_owned(),
        name: name.to_owned(),
        up: Cow::Owned(format!("up {version}").into_bytes()),
        down: Cow::Owned(format!("down {version}").into_bytes()),
        up_label: format!("js/{version}_{name}.up"),
        down_label: format!("js/{version}_{name}.down"),
    }
}

#[test]
fn source_bytes_are_exact_and_order_is_byte_wise() {
    let dir = scratch("bytes_are_exact");
    write(
        &dir.join("10_b.up.sql"),
        b"\xef\xbb\xbfCREATE TABLE b(x);\r\n",
    );
    write(&dir.join("10_b.down.sql"), b"");
    write(&dir.join("9_a.up.sql"), b"\xff\xfe");
    write(&dir.join("9_a.down.sql"), b" \n");
    write(&dir.join("01_z.up.sql"), b"z");
    write(&dir.join("01_z.down.sql"), b"z\r");
    write(&dir.join("README.md"), b"x");
    write(&dir.join("1_x.up.sql.bak"), b"x");
    write(&dir.join("sub/2_s.up.sql"), b"x");

    let ms = collect(&dir).expect("collect");
    assert_eq!(
        ids(&ms),
        [
            ("01".to_owned(), "z".to_owned()),
            ("10".to_owned(), "b".to_owned()),
            ("9".to_owned(), "a".to_owned()),
        ]
    );
    assert_eq!(&*ms[0].down, b"z\r");
    assert_eq!(&*ms[1].up, b"\xef\xbb\xbfCREATE TABLE b(x);\r\n");
    assert_eq!(&*ms[1].down, b"");
    assert_eq!(&*ms[2].up, b"\xff\xfe");
    assert_eq!(&*ms[2].down, b" \n");
    assert_eq!(ms[2].up_label, label(&dir, "9_a.up.sql"));
    assert_eq!(ms[2].down_label, label(&dir, "9_a.down.sql"));
    // The checksum covers exactly the up bytes.
    assert_eq!(ms[1].up_checksum(), peng_core::checksum(&ms[1].up));
    assert_ne!(
        ms[1].up_checksum(),
        peng_core::checksum(b"CREATE TABLE b(x);")
    );
    assert_eq!(DirSource(dir.clone()).load().as_ref(), Ok(&ms));
}

#[test]
fn source_labels_are_cleaned_like_filepath_join() {
    let dir = scratch("labels_are_cleaned");
    write(&dir.join("m/1_a.up.sql"), b"u");
    write(&dir.join("m/1_a.down.sql"), b"d");
    let want_up = label(&dir, "m/1_a.up.sql");
    let want_down = label(&dir, "m/1_a.down.sql");
    let root = text(&dir);
    for given in [
        format!("{root}/m"),
        format!("{root}/m/"),
        format!("{root}/./m//"),
        format!("{root}//m/."),
        format!("{root}/m/../m"),
    ] {
        let ms = collect(Path::new(&given)).expect(&given);
        assert_eq!(ms.len(), 1);
        assert_eq!(ms[0].up_label, want_up, "{given}");
        assert_eq!(ms[0].down_label, want_down, "{given}");
        assert_eq!(join_label(Path::new(&given), "1_a.up.sql"), want_up);
    }
    // The source describes itself with the directory exactly as given.
    let given = format!("{root}/./m//");
    assert_eq!(DirSource(PathBuf::from(&given)).describe(), given);
}

#[test]
fn source_duplicate_version_reports_first_two_names() {
    let dir = scratch("duplicate_version");
    for n in ["5_c", "5_a", "5_b", "4_x"] {
        write(&dir.join(format!("{n}.up.sql")), b"u");
        write(&dir.join(format!("{n}.down.sql")), b"d");
    }
    let err = collect(&dir).expect_err("duplicate");
    pair_error(
        &err,
        "migrations 5_a and 5_b share version 5 (every migration needs its own version)",
    );
    assert_eq!(err.fields.version.as_deref(), Some("5"));
    assert_eq!(err.fields.name.as_deref(), Some("a"));
    assert_eq!(err.fields.other_name.as_deref(), Some("b"));
    assert_eq!(err.fields.missing, None);
}

#[test]
fn source_duplicate_version_needs_equal_strings() {
    // "01" and "1" are different versions for Go: no duplicate.
    let dir = scratch("duplicate_version_strings");
    for n in ["1_a", "01_b"] {
        write(&dir.join(format!("{n}.up.sql")), b"u");
        write(&dir.join(format!("{n}.down.sql")), b"d");
    }
    let ms = collect(&dir).expect("collect");
    assert_eq!(
        ids(&ms),
        [
            ("01".to_owned(), "b".to_owned()),
            ("1".to_owned(), "a".to_owned())
        ]
    );
}

#[test]
fn source_duplicate_version_comes_after_earlier_pair_errors() {
    // Pairs are handled one at a time: pair 1 is read before pair 2's
    // duplicate is noticed.
    let dir = scratch("duplicate_version_after_missing");
    write(&dir.join("1_a.up.sql"), b"u");
    write(&dir.join("2_a.up.sql"), b"u");
    write(&dir.join("2_a.down.sql"), b"d");
    write(&dir.join("2_b.up.sql"), b"u");
    write(&dir.join("2_b.down.sql"), b"d");
    let err = collect(&dir).expect_err("missing down first");
    pair_error(
        &err,
        "migration 1_a is missing its .down.sql file (every migration must have both files)",
    );
    assert_eq!(err.fields.missing.as_deref(), Some("down"));
}

#[test]
fn source_missing_halves_in_key_order() {
    // 2_a (down only) sorts before 2_b (up only): Go reports 2_a's missing
    // up file, not the shared version.
    let dir = scratch("missing_halves");
    write(&dir.join("2_b.up.sql"), b"u");
    write(&dir.join("2_a.down.sql"), b"d");
    let err = collect(&dir).expect_err("missing up");
    pair_error(&err, "migration 2_a is missing its .up.sql file");
    assert_eq!(err.fields.version.as_deref(), Some("2"));
    assert_eq!(err.fields.name.as_deref(), Some("a"));
    assert_eq!(err.fields.missing.as_deref(), Some("up"));
    assert_eq!(err.fields.other_name, None);

    let dir = scratch("missing_down");
    write(&dir.join("3_c.up.sql"), b"u");
    let err = collect(&dir).expect_err("missing down");
    pair_error(
        &err,
        "migration 3_c is missing its .down.sql file (every migration must have both files)",
    );
    assert_eq!(err.fields.missing.as_deref(), Some("down"));
}

#[test]
fn source_directory_named_like_a_migration_is_skipped() {
    // Go: `e.IsDir()` skips it, so the pair has no up file.
    let dir = scratch("dir_named_like_up");
    fs::create_dir_all(dir.join("1_a.up.sql")).expect("mkdir");
    write(&dir.join("1_a.down.sql"), b"d");
    let err = collect(&dir).expect_err("missing up");
    pair_error(&err, "migration 1_a is missing its .up.sql file");
}

#[test]
fn source_missing_directory_is_empty() {
    let dir = scratch("missing_dir");
    assert_eq!(collect(&dir.join("nope")), Ok(vec![]));
    assert_eq!(collect(&dir.join("nope/deeper")), Ok(vec![]));
    assert_eq!(collect(&dir), Ok(vec![]));
}

#[test]
fn source_directory_that_is_a_file_fails() {
    let dir = scratch("dir_is_file");
    let file = dir.join("afile");
    write(&file, b"x");
    let err = collect(&file).expect_err("not a directory");
    assert_eq!(err.category, Category::MigrationsDir);
    let given = text(&file);
    assert!(
        err.message
            .starts_with(&format!("read migrations dir {given}: ")),
        "{}",
        err.message
    );
    assert_eq!(err.fields.path.as_deref(), Some(given.as_str()));
}

fn read_error(err: &Error, path: &str) {
    assert_eq!(err.category, Category::MigrationsDir, "{err:?}");
    assert!(
        err.message.starts_with(&format!("read {path}: ")),
        "{}",
        err.message
    );
    assert_eq!(err.fields.path.as_deref(), Some(path));
}

/// Creates a symlink; `Err` where the platform refuses (Windows without
/// the symlink privilege).
#[cfg(unix)]
fn symlink(target: &str, link: &Path, _is_dir: bool) -> std::io::Result<()> {
    std::os::unix::fs::symlink(target, link)
}

#[cfg(windows)]
fn symlink(target: &str, link: &Path, is_dir: bool) -> std::io::Result<()> {
    let target = target.replace('/', "\\");
    if is_dir {
        std::os::windows::fs::symlink_dir(target, link)
    } else {
        std::os::windows::fs::symlink_file(target, link)
    }
}

/// Removes every permission (Unix `chmod 000`); a no-op elsewhere.
#[cfg(unix)]
fn make_unreadable(path: &Path) {
    use std::os::unix::fs::PermissionsExt;
    fs::set_permissions(path, fs::Permissions::from_mode(0o000)).expect("chmod");
}

#[cfg(not(unix))]
fn make_unreadable(_path: &Path) {}

/// A file name that is not valid Unicode: raw bytes on Unix, an unpaired
/// surrogate on Windows. `prefix` and `suffix` are ASCII.
#[cfg(unix)]
fn invalid_name(prefix: &str, suffix: &str) -> std::ffi::OsString {
    use std::os::unix::ffi::OsStringExt;
    let mut bytes = prefix.as_bytes().to_vec();
    bytes.push(0xff);
    bytes.extend_from_slice(suffix.as_bytes());
    std::ffi::OsString::from_vec(bytes)
}

#[cfg(windows)]
fn invalid_name(prefix: &str, suffix: &str) -> std::ffi::OsString {
    use std::os::windows::ffi::OsStringExt;
    let mut wide: Vec<u16> = prefix.encode_utf16().collect();
    wide.push(0xd800);
    wide.extend(suffix.encode_utf16());
    std::ffi::OsString::from_wide(&wide)
}

#[test]
fn source_symlinks_are_followed_like_go() {
    // To a file: read through (Go: the entry is not a directory).
    let dir = scratch("symlink_file");
    write(&dir.join("target.sql"), b"UP BODY");
    write(&dir.join("m/1_a.down.sql"), b"d");
    let made = symlink("../target.sql", &dir.join("m/1_a.up.sql"), false).is_ok();
    let got = collect(&dir.join("m"));
    if made {
        let ms = got.expect("collect");
        assert_eq!(&*ms[0].up, b"UP BODY");
        assert_eq!(ms[0].up_label, label(&dir, "m/1_a.up.sql"));
    } else {
        pair_error(
            &got.expect_err("no link"),
            "migration 1_a is missing its .up.sql file",
        );
    }

    // To a directory: Go pairs it and fails reading it
    // (`read m/1_a.up.sql: read m/1_a.up.sql: is a directory`).
    let dir = scratch("symlink_dir");
    fs::create_dir_all(dir.join("somedir")).expect("mkdir");
    write(&dir.join("m/1_a.down.sql"), b"d");
    let made = symlink("../somedir", &dir.join("m/1_a.up.sql"), true).is_ok();
    let err = collect(&dir.join("m")).expect_err("is a directory");
    if made {
        read_error(&err, &label(&dir, "m/1_a.up.sql"));
    } else {
        pair_error(&err, "migration 1_a is missing its .up.sql file");
    }

    // Dangling: Go fails opening it (`open ...: no such file or directory`).
    let dir = scratch("symlink_dangling");
    write(&dir.join("m/1_a.down.sql"), b"d");
    let made = symlink("../nope.sql", &dir.join("m/1_a.up.sql"), false).is_ok();
    let err = collect(&dir.join("m")).expect_err("dangling");
    if made {
        read_error(&err, &label(&dir, "m/1_a.up.sql"));
    } else {
        pair_error(&err, "migration 1_a is missing its .up.sql file");
    }
}

#[test]
fn source_unreadable_file_and_directory_fail_like_go() {
    let dir = scratch("unreadable");
    write(&dir.join("1_a.up.sql"), b"u");
    write(&dir.join("1_a.down.sql"), b"d");
    write(&dir.join("2_a.up.sql"), b"u");
    write(&dir.join("2_a.down.sql"), b"d");
    write(&dir.join("2_b.up.sql"), b"u");
    write(&dir.join("2_b.down.sql"), b"d");
    let down = dir.join("1_a.down.sql");
    make_unreadable(&down);
    // Go reads pair 1 before it reaches pair 2's duplicate version. Where
    // the file stays readable (root, Windows) the duplicate is reached.
    let err = collect(&dir).expect_err("read error or duplicate");
    if fs::read(&down).is_err() {
        read_error(&err, &label(&dir, "1_a.down.sql"));
    } else {
        pair_error(
            &err,
            "migrations 2_a and 2_b share version 2 (every migration needs its own version)",
        );
    }

    let dir = scratch("unreadable_dir");
    write(&dir.join("m/1_a.up.sql"), b"u");
    let m = dir.join("m");
    make_unreadable(&m);
    let readable = fs::read_dir(&m).is_ok();
    let got = collect(&m);
    restore_permissions(&m);
    let err = got.expect_err("unreadable dir or missing down");
    if readable {
        pair_error(
            &err,
            "migration 1_a is missing its .down.sql file (every migration must have both files)",
        );
    } else {
        assert_eq!(err.category, Category::MigrationsDir);
        let m = text(&m);
        assert!(
            err.message
                .starts_with(&format!("read migrations dir {m}: ")),
            "{}",
            err.message
        );
        assert_eq!(err.fields.path.as_deref(), Some(m.as_str()));
    }
}

#[test]
fn source_non_unicode_names_are_skipped() {
    // Go's os.ReadDir returns the bytes; the regexp never matches a byte
    // outside ASCII, so the file is ignored. Some file systems (APFS)
    // refuse such names; then there is nothing to skip.
    let dir = scratch("non_unicode");
    write(&dir.join("1_a.up.sql"), b"u");
    write(&dir.join("1_a.down.sql"), b"d");
    let _ = fs::write(dir.join(invalid_name("2_", ".up.sql")), b"x");
    let _ = fs::write(dir.join(invalid_name("3_a.up.sql", "")), b"x");
    let ms = collect(&dir).expect("collect");
    assert_eq!(ids(&ms), [("1".to_owned(), "a".to_owned())]);
}

static EMBEDDED: [EmbeddedMigration; 3] = [
    EmbeddedMigration {
        version: "9",
        name: "nine",
        up: b"\xef\xbb\xbfUP 9\r\n",
        down: b"DOWN 9",
    },
    EmbeddedMigration {
        version: "10",
        name: "ten",
        up: b"UP 10",
        down: b"",
    },
    EmbeddedMigration {
        version: "1",
        name: "one",
        up: b"UP 1",
        down: b"DOWN 1",
    },
];

#[test]
fn source_static_bytes_are_exact_with_embedded_labels() {
    let ms = StaticSource(&EMBEDDED, None).load().expect("load");
    assert_eq!(
        ids(&ms),
        [
            ("1".to_owned(), "one".to_owned()),
            ("10".to_owned(), "ten".to_owned()),
            ("9".to_owned(), "nine".to_owned()),
        ]
    );
    assert_eq!(ms[0].up_label, "1_one.up.sql");
    assert_eq!(ms[0].down_label, "1_one.down.sql");
    assert_eq!(ms[2].up_label, "9_nine.up.sql");
    assert_eq!(&*ms[2].up, b"\xef\xbb\xbfUP 9\r\n");
    assert_eq!(&*ms[1].down, b"");
    assert!(matches!(ms[2].up, Cow::Borrowed(_)));
    assert_eq!(
        StaticSource(&EMBEDDED, None).describe(),
        "embedded migrations"
    );
}

static EMBEDDED_DUP: [EmbeddedMigration; 3] = [
    EmbeddedMigration {
        version: "2",
        name: "zeta",
        up: b"u",
        down: b"d",
    },
    EmbeddedMigration {
        version: "2",
        name: "alpha",
        up: b"u",
        down: b"d",
    },
    EmbeddedMigration {
        version: "1",
        name: "x",
        up: b"u",
        down: b"d",
    },
];

#[test]
fn source_static_duplicate_version_is_rejected() {
    let err = StaticSource(&EMBEDDED_DUP, None)
        .load()
        .expect_err("duplicate");
    pair_error(
        &err,
        "migrations 2_alpha and 2_zeta share version 2 (every migration needs its own version)",
    );
    assert_eq!(err.fields.name.as_deref(), Some("alpha"));
    assert_eq!(err.fields.other_name.as_deref(), Some("zeta"));
}

#[test]
fn source_memory_keeps_labels_and_order() {
    let ms = MemorySource(vec![mem("20", "b"), mem("100", "a"), mem("3", "c")])
        .load()
        .expect("load");
    assert_eq!(
        ids(&ms),
        [
            ("100".to_owned(), "a".to_owned()),
            ("20".to_owned(), "b".to_owned()),
            ("3".to_owned(), "c".to_owned()),
        ]
    );
    assert_eq!(ms[0].up_label, "js/100_a.up");
    assert_eq!(ms[0].down_label, "js/100_a.down");
    assert_eq!(&*ms[0].up, b"up 100");
    assert_eq!(
        MemorySource(vec![]).describe(),
        "in-memory migrations".to_owned()
    );
    assert_eq!(MemorySource(vec![]).load(), Ok(vec![]));
}

#[test]
fn source_memory_duplicate_version_is_rejected() {
    let err = MemorySource(vec![mem("7", "b"), mem("6", "z"), mem("7", "a")])
        .load()
        .expect_err("duplicate");
    pair_error(
        &err,
        "migrations 7_a and 7_b share version 7 (every migration needs its own version)",
    );
    assert_eq!(err.fields.version.as_deref(), Some("7"));

    // The same (version, name) twice is a duplicate too.
    let err = MemorySource(vec![mem("7", "a"), mem("7", "a")])
        .load()
        .expect_err("duplicate");
    pair_error(
        &err,
        "migrations 7_a and 7_a share version 7 (every migration needs its own version)",
    );
}
