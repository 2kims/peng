//! Adopt through the public API (contract 5.11): what it records, its
//! no-ops and its refusals, with the Go engine's messages
//! (`sqlite/adopt_counter_test.go` pins the same ones).

use std::path::{Path, PathBuf};

use peng_sqlite::{Adopt, Category, DirSource, Migrator, Options};

struct Env {
    _tmp: tempfile::TempDir,
    db: PathBuf,
    dir: PathBuf,
}

fn pad(i: u32) -> String {
    format!("{i:04}")
}

impl Env {
    /// Migrations `0001_m1..` (`files` of them) and, when `built > 0`, a
    /// database with tables `t1..` and `PRAGMA user_version = built`.
    fn new(built: u32, files: u32) -> Env {
        let tmp = tempfile::tempdir().unwrap();
        let root = real_path(tmp.path());
        let e = Env {
            db: root.join("db").join("app.db"),
            dir: root.join("m"),
            _tmp: tmp,
        };
        std::fs::create_dir_all(&e.dir).unwrap();
        for i in 1..=files {
            e.write(
                &pad(i),
                &format!("m{i}"),
                &format!("CREATE TABLE t{i} (x);\n"),
            );
        }
        if built > 0 {
            std::fs::create_dir_all(e.db.parent().unwrap()).unwrap();
            let c = e.sql();
            for i in 1..=built {
                c.execute_batch(&format!("CREATE TABLE t{i} (x)")).unwrap();
            }
            c.execute_batch(&format!("PRAGMA user_version = {built}"))
                .unwrap();
        }
        e
    }

    fn write(&self, version: &str, name: &str, up: &str) {
        std::fs::write(self.dir.join(format!("{version}_{name}.up.sql")), up).unwrap();
        std::fs::write(
            self.dir.join(format!("{version}_{name}.down.sql")),
            "SELECT 1;",
        )
        .unwrap();
    }

    fn remove(&self, version: &str, name: &str) {
        for d in ["up", "down"] {
            std::fs::remove_file(self.dir.join(format!("{version}_{name}.{d}.sql"))).unwrap();
        }
    }

    fn m(&self) -> Migrator {
        Migrator::new(
            &format!("sqlite:{}", self.db.display()),
            DirSource(self.dir.clone()),
            Options::default(),
        )
        .unwrap()
    }

    fn sql(&self) -> rusqlite::Connection {
        rusqlite::Connection::open(&self.db).unwrap()
    }

    fn has_bookkeeping(&self) -> bool {
        let n: i64 = self
            .sql()
            .query_row(
                "SELECT count(*) FROM sqlite_schema WHERE name = 'peng_migrations'",
                [],
                |r| r.get(0),
            )
            .unwrap();
        n == 1
    }
}

fn ids(v: &[peng_sqlite::MigrationId]) -> Vec<String> {
    v.iter()
        .map(|m| format!("{}_{}", m.version, m.name))
        .collect()
}

fn exists(p: &Path) -> bool {
    std::fs::symlink_metadata(p).is_ok()
}

#[test]
fn adopt_from_user_version_then_up_applies_the_rest() {
    let e = Env::new(2, 3);
    let out = e.m().adopt(Adopt::FromUserVersion);
    assert!(out.error.is_none(), "{:?}", out.error);
    assert_eq!(ids(&out.adopted), ["0001_m1", "0002_m2"]);
    let st = e.m().status().unwrap();
    for (i, s) in st.iter().enumerate() {
        assert_eq!(s.applied, i < 2, "{s:?}");
        if s.applied {
            assert_eq!(s.applied_checksum, s.current_checksum);
            assert_eq!(s.duration_ms, 0);
        }
    }
    let up = e.m().up();
    assert!(up.error.is_none(), "{:?}", up.error);
    assert_eq!(ids(&up.applied), ["0003_m3"]);
    assert!(e.m().drift().unwrap().issues.is_empty());
}

fn through(v: &str) -> Adopt {
    Adopt::Through(v.to_owned())
}

#[test]
fn adopt_through_ignores_user_version() {
    let e = Env::new(2, 3);
    let out = e.m().adopt(through("0001"));
    assert!(out.error.is_none(), "{:?}", out.error);
    assert_eq!(ids(&out.adopted), ["0001_m1"]);
}

/// Through takes any version naming: a timestamp project adopts through
/// the middle migration, and up applies the rest.
#[test]
fn adopt_through_timestamp_versions() {
    let e = Env::new(0, 0);
    for (i, v) in ["20260101120000", "20260102120000", "20260103120000"]
        .iter()
        .enumerate()
    {
        e.write(
            v,
            &format!("m{}", i + 1),
            &format!("CREATE TABLE t{} (x);\n", i + 1),
        );
    }
    std::fs::create_dir_all(e.db.parent().unwrap()).unwrap();
    e.sql()
        .execute_batch("CREATE TABLE t1 (x); CREATE TABLE t2 (x);")
        .unwrap();
    let out = e.m().adopt(through("20260102120000"));
    assert!(out.error.is_none(), "{:?}", out.error);
    assert_eq!(
        ids(&out.adopted),
        ["20260101120000_m1", "20260102120000_m2"]
    );
    let up = e.m().up();
    assert!(up.error.is_none(), "{:?}", up.error);
    assert_eq!(ids(&up.applied), ["20260103120000_m3"]);
    assert!(e.m().drift().unwrap().issues.is_empty());
}

/// Through selects in byte order, the order up uses, with no counter
/// checks: unpadded counters through 2 take 1, 10, 11, 12 and 2.
#[test]
fn adopt_through_selects_in_byte_order() {
    let e = Env::new(0, 0);
    for i in 1..=12 {
        e.write(&i.to_string(), &format!("m{i}"), "SELECT 1;");
    }
    std::fs::create_dir_all(e.db.parent().unwrap()).unwrap();
    e.sql().execute_batch("CREATE TABLE other (x)").unwrap();
    let out = e.m().adopt(through("2"));
    assert!(out.error.is_none(), "{:?}", out.error);
    assert_eq!(
        ids(&out.adopted),
        ["1_m1", "10_m10", "11_m11", "12_m12", "2_m2"]
    );
}

/// Version 0 is a version like any other: it must exist, then it is
/// adopted.
#[test]
fn adopt_through_zero_is_a_version() {
    let e = Env::new(2, 3);
    e.write("0", "init", "SELECT 1;");
    let out = e.m().adopt(through("0"));
    assert!(out.error.is_none(), "{:?}", out.error);
    assert_eq!(ids(&out.adopted), ["0_init"]);
}

#[test]
fn adopt_no_ops() {
    // A missing file: nothing created, not even the lock sidecar.
    let e = Env::new(0, 2);
    let out = e.m().adopt(through("0002"));
    assert!(out.error.is_none() && out.adopted.is_empty(), "{out:?}");
    assert!(!exists(&e.db) && !exists(e.db.parent().unwrap()));

    // An empty file stays empty.
    std::fs::create_dir_all(e.db.parent().unwrap()).unwrap();
    std::fs::write(&e.db, b"").unwrap();
    let out = e.m().adopt(through("0002"));
    assert!(out.error.is_none() && out.adopted.is_empty(), "{out:?}");
    assert_eq!(std::fs::metadata(&e.db).unwrap().len(), 0);

    // user_version 0: nothing written.
    let e = Env::new(0, 2);
    std::fs::create_dir_all(e.db.parent().unwrap()).unwrap();
    e.sql().execute_batch("CREATE TABLE other (x)").unwrap();
    let out = e.m().adopt(Adopt::FromUserVersion);
    assert!(out.error.is_none() && out.adopted.is_empty(), "{out:?}");
    assert!(!e.has_bookkeeping());

    // A rerun.
    let e = Env::new(2, 3);
    assert_eq!(e.m().adopt(Adopt::FromUserVersion).adopted.len(), 2);
    let out = e.m().adopt(through("0003"));
    assert!(out.error.is_none() && out.adopted.is_empty(), "{out:?}");
}

fn user_version(e: &Env, n: i64) {
    e.sql()
        .execute_batch(&format!("PRAGMA user_version = {n}"))
        .unwrap();
}

fn remove_all(e: &Env) {
    for i in 1..=3 {
        e.remove(&pad(i), &format!("m{i}"));
    }
}

#[test]
fn adopt_refusals() {
    type Setup = fn(&Env);
    let cases: [(&str, Setup, Adopt, &str); 15] = [
        (
            "beyond",
            |e| user_version(e, 4),
            Adopt::FromUserVersion,
            "peng/sqlite: adopt: version 4 is beyond the highest migration, 0003_m3",
        ),
        (
            "none",
            |e| {
                remove_all(e);
                user_version(e, 1);
            },
            Adopt::FromUserVersion,
            "peng/sqlite: adopt: version 1 is beyond the highest migration: there are no migrations",
        ),
        (
            "int32",
            |e| {
                e.write("20260101120000", "ts", "SELECT 1;");
                user_version(e, 1);
            },
            Adopt::FromUserVersion,
            "peng/sqlite: adopt: migration 20260101120000_ts has version 20260101120000, which does not fit in a 32-bit signed integer; adopt needs counter versions 1, 2, 3, …",
        ),
        (
            "gap",
            |e| {
                e.remove("0002", "m2");
                user_version(e, 3);
            },
            Adopt::FromUserVersion,
            "peng/sqlite: adopt: no migration has version 2; adopt needs migrations 1 to 3 without gaps",
        ),
        (
            "zero",
            |e| e.write("0", "init", "SELECT 1;"),
            Adopt::FromUserVersion,
            "peng/sqlite: adopt: migration 0_init has version 0; adopt needs counter versions starting at 1",
        ),
        (
            "same counter",
            |e| e.write("2", "again", "SELECT 1;"),
            Adopt::FromUserVersion,
            "peng/sqlite: adopt: migrations 0003_m3 and 2_again are out of numeric order: up applies them in byte order (0003 sorts before 2), so counter versions must be zero-padded to one width",
        ),
        (
            "duplicate counter",
            |e| {
                remove_all(e);
                e.write("1", "a", "SELECT 1;");
                e.write("01", "b", "SELECT 1;");
                user_version(e, 1);
            },
            Adopt::FromUserVersion,
            "peng/sqlite: adopt: migrations 01_b and 1_a are both version 1; adopt needs one migration per counter value",
        ),
        (
            "byte order",
            |e| {
                for i in 4..=10 {
                    e.write(&i.to_string(), &format!("m{i}"), "SELECT 1;");
                }
                user_version(e, 3);
            },
            Adopt::FromUserVersion,
            "peng/sqlite: adopt: migrations 10_m10 and 4_m4 are out of numeric order: up applies them in byte order (10 sorts before 4), so counter versions must be zero-padded to one width",
        ),
        (
            "negative user_version",
            |e| user_version(e, -3),
            Adopt::FromUserVersion,
            "peng/sqlite: adopt: PRAGMA user_version is -3; adopt needs a version of 0 or more",
        ),
        (
            "through not a version",
            |_| {},
            through("-1"),
            "peng/sqlite: adopt: through \"-1\" is not a migration version (one or more ASCII digits)",
        ),
        (
            "through empty",
            |_| {},
            through(""),
            "peng/sqlite: adopt: through \"\" is not a migration version (one or more ASCII digits)",
        ),
        (
            "through unknown",
            |_| {},
            through("0004"),
            "peng/sqlite: adopt: no migration has version 0004",
        ),
        (
            "through unpadded",
            |_| {},
            through("2"),
            "peng/sqlite: adopt: no migration has version 2",
        ),
        (
            "through 0 without migration 0",
            |_| {},
            through("0"),
            "peng/sqlite: adopt: no migration has version 0",
        ),
        (
            "through none",
            remove_all,
            through("0001"),
            "peng/sqlite: adopt: no migration has version 0001",
        ),
    ];
    for (name, setup, how, want) in cases {
        let e = Env::new(2, 3);
        setup(&e);
        let out = e.m().adopt(how);
        let err = out
            .error
            .unwrap_or_else(|| panic!("{name}: adopted {:?}", out.adopted));
        assert_eq!(err.category, Category::Usage, "{name}");
        assert_eq!(err.message, want, "{name}");
        assert!(out.adopted.is_empty(), "{name}");
        assert!(
            !e.has_bookkeeping(),
            "{name}: a refused adopt left bookkeeping tables"
        );
    }
}

#[test]
fn adopt_cancelled_then_retried() {
    let e = Env::new(2, 3);
    let token = peng_sqlite::CancelToken::new();
    token.cancel();
    let m = Migrator::new(
        &format!("sqlite:{}", e.db.display()),
        DirSource(e.dir.clone()),
        Options {
            cancel: Some(token),
            ..Options::default()
        },
    )
    .unwrap();
    let out = m.adopt(Adopt::FromUserVersion);
    assert!(out.error.is_some() && out.adopted.is_empty(), "{out:?}");
    let out = e.m().adopt(Adopt::FromUserVersion);
    assert!(out.error.is_none(), "{:?}", out.error);
    assert_eq!(out.adopted.len(), 2);
}

/// A real crash inside the transaction (`adopt_crash_before_commit`
/// aborts the process after the rows are inserted): the retry adopts
/// everything, as if the first run never happened.
#[cfg(feature = "faults")]
#[test]
fn adopt_crash_then_retry() {
    const CHILD: &str = "PENG_ADOPT_CRASH_CHILD";
    if let Ok(db) = std::env::var(CHILD) {
        let dir = std::env::var("PENG_ADOPT_CRASH_DIR").unwrap();
        let m = Migrator::new(
            &format!("sqlite:{db}"),
            DirSource(dir.into()),
            Options::default(),
        )
        .unwrap();
        let _ = m.adopt(Adopt::FromUserVersion);
        unreachable!("the fault aborts the process before commit");
    }
    let e = Env::new(2, 3);
    let status = std::process::Command::new(std::env::current_exe().unwrap())
        .args([
            "--exact",
            "adopt_crash_then_retry",
            "--nocapture",
            "--test-threads",
            "1",
        ])
        .env(CHILD, &e.db)
        .env("PENG_ADOPT_CRASH_DIR", &e.dir)
        .env("PENG_FAULT", "adopt_crash_before_commit")
        .status()
        .unwrap();
    assert!(!status.success(), "the child did not crash");
    // The crash left the bookkeeping rows uncommitted.
    assert!(
        !e.has_bookkeeping() || {
            let n: i64 = e
                .sql()
                .query_row("SELECT count(*) FROM peng_migrations", [], |r| r.get(0))
                .unwrap();
            n == 0
        }
    );
    let out = e.m().adopt(Adopt::FromUserVersion);
    assert!(out.error.is_none(), "{:?}", out.error);
    assert_eq!(ids(&out.adopted), ["0001_m1", "0002_m2"]);
    let up = e.m().up();
    assert!(up.error.is_none(), "{:?}", up.error);
    assert_eq!(ids(&up.applied), ["0003_m3"]);
}

/// `canonicalize` without Windows' verbatim prefix, as `engine_fk_names.rs`:
/// the DSN parser takes `C:\…`, not `\\?\C:\…`.
fn real_path(p: &std::path::Path) -> std::path::PathBuf {
    let p = p.canonicalize().unwrap();
    let Some(rest) = p.to_str().and_then(|s| s.strip_prefix(r"\\?\")) else {
        return p;
    };
    if let Some(unc) = rest.strip_prefix(r"UNC\") {
        return std::path::PathBuf::from(format!(r"\\{unc}"));
    }
    if rest.as_bytes().get(1) == Some(&b':') {
        return std::path::PathBuf::from(rest);
    }
    p
}
