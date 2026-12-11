//! Up, Down, Status and Drift through the public API (contract 5.3, 5.4,
//! 5.5, 5.10, section 6): order of operations, error wrapping, categories
//! and fields.

use std::path::{Path, PathBuf};

use peng_sqlite::{Category, DirSource, Migrator, Options, OutOfOrder};

struct Env {
    _tmp: tempfile::TempDir,
    db: PathBuf,
    dir: PathBuf,
}

/// `canonicalize` without Windows' verbatim prefix (`\\?\C:\x` becomes
/// `C:\x`, `\\?\UNC\s\x` becomes `\\s\x`), as `lock.rs` does: a DSN built
/// from a verbatim path does not parse. The identity on Unix.
fn real_path(p: &Path) -> PathBuf {
    let p = p.canonicalize().unwrap();
    let Some(rest) = p.to_str().and_then(|s| s.strip_prefix(r"\\?\")) else {
        return p;
    };
    if let Some(unc) = rest.strip_prefix(r"UNC\") {
        return PathBuf::from(format!(r"\\{unc}"));
    }
    if rest.as_bytes().get(1) == Some(&b':') {
        return PathBuf::from(rest);
    }
    p
}

impl Env {
    fn new() -> Env {
        let tmp = tempfile::tempdir().unwrap();
        let root = real_path(tmp.path());
        Env {
            db: root.join("db").join("app.db"),
            dir: root.join("m"),
            _tmp: tmp,
        }
    }

    fn write(&self, version: &str, name: &str, up: &str, down: &str) {
        std::fs::create_dir_all(&self.dir).unwrap();
        std::fs::write(self.dir.join(format!("{version}_{name}.up.sql")), up).unwrap();
        std::fs::write(self.dir.join(format!("{version}_{name}.down.sql")), down).unwrap();
    }

    fn migrator_with(&self, dsn_params: &str, out_of_order: OutOfOrder) -> Migrator {
        Migrator::new(
            &format!("sqlite:{}{dsn_params}", self.db.display()),
            DirSource(self.dir.clone()),
            Options {
                out_of_order,
                ..Options::default()
            },
        )
        .unwrap()
    }

    fn m(&self) -> Migrator {
        self.migrator_with("", OutOfOrder::Error)
    }

    fn sql(&self) -> rusqlite::Connection {
        rusqlite::Connection::open(&self.db).unwrap()
    }

    fn count(&self, sql: &str) -> i64 {
        self.sql().query_row(sql, [], |r| r.get(0)).unwrap()
    }

    fn label(&self, file: &str) -> String {
        self.dir.join(file).display().to_string()
    }
}

fn versions(ids: &[peng_sqlite::MigrationId]) -> Vec<&str> {
    ids.iter().map(|m| m.version.as_str()).collect()
}

#[test]
fn engine_flow_up_status_down() {
    let e = Env::new();
    e.write("2", "b", "CREATE TABLE b (x);", "DROP TABLE b;");
    e.write("1", "a", "CREATE TABLE a (x);", "DROP TABLE a;");
    e.write("10", "c", "CREATE TABLE c (x);", "DROP TABLE c;");
    let out = e.m().up();
    assert!(out.error.is_none(), "{:?}", out.error);
    // Byte-wise version order: "10" < "2".
    assert_eq!(versions(&out.applied), ["1", "10", "2"]);

    let st = e.m().status().unwrap();
    assert_eq!(st.len(), 3);
    for s in &st {
        assert!(s.applied && !s.checksum_changed && !s.out_of_order);
        assert_eq!(s.applied_checksum, s.current_checksum);
        assert_eq!(s.applied_checksum.len(), 64);
        let at = s.applied_at.as_deref().unwrap();
        assert!(at.ends_with('Z') && at.contains('T'), "{at}");
    }
    assert_eq!(
        st[0].current_checksum,
        "5d4dfde3b9ddf0a46b24120bb95e8ec12aaf6782f4c94912c492152df44fac27"
    );
    assert!(e.m().drift().unwrap().issues.is_empty());

    // Nothing pending: a second Up applies nothing.
    let out = e.m().up();
    assert!(out.error.is_none() && out.applied.is_empty());

    // Down reverts the head by version, then the next.
    let d = e.m().down();
    assert!(d.error.is_none());
    assert_eq!(d.reverted.unwrap().version, "2");
    assert_eq!(
        e.count("SELECT count(*) FROM sqlite_schema WHERE name = 'b'"),
        0
    );
    assert_eq!(e.m().down().reverted.unwrap().version, "10");
    assert_eq!(e.m().down().reverted.unwrap().version, "1");
    let d = e.m().down();
    assert!(d.error.is_none() && d.reverted.is_none());
}

#[test]
fn engine_flow_out_of_order() {
    let e = Env::new();
    e.write("1", "a", "SELECT 1;", "SELECT 1;");
    e.write("3", "c", "SELECT 1;", "SELECT 1;");
    assert!(e.m().up().error.is_none());
    e.write("2", "b", "CREATE TABLE b (x);", "DROP TABLE b;");
    e.write("4", "d", "CREATE TABLE d (x);", "DROP TABLE d;");

    let st = e.m().status().unwrap();
    assert!(st[1].out_of_order && !st[3].out_of_order);
    let d = e.m().drift().unwrap();
    assert_eq!(d.issues.len(), 1);
    assert_eq!(d.issues[0].kind.as_str(), "out_of_order");
    assert_eq!(d.issues[0].detail, "version older than current head");

    let out = e.m().up();
    let err = out.error.unwrap();
    assert!(out.applied.is_empty(), "nothing runs before the refusal");
    assert_eq!(err.category, Category::OutOfOrder);
    assert_eq!(
        err.message,
        "peng/sqlite: out-of-order migration(s) rejected (current head: 3): 2_b — rebase them to a version > 3, or construct the Provider with sqlite.WithOutOfOrder(peng.OutOfOrderWarn) to apply anyway"
    );
    assert_eq!(err.fields.head.as_deref(), Some("3"));
    assert_eq!(err.fields.migrations, ["2_b"]);
    assert_eq!(
        e.count("SELECT count(*) FROM sqlite_schema WHERE name IN ('b', 'd')"),
        0
    );

    let out = e.migrator_with("", OutOfOrder::Warn).up();
    assert!(out.error.is_none());
    assert_eq!(versions(&out.applied), ["2", "4"]);
}

#[test]
fn engine_flow_failures_wrap_like_go() {
    let e = Env::new();
    e.write(
        "1",
        "a",
        "CREATE TABLE a (id INTEGER PRIMARY KEY);",
        "DROP TABLE a;",
    );
    e.write(
        "2",
        "b",
        "CREATE TABLE b (x);\nINSERT INTO nope VALUES (1);",
        "DROP TABLE b;",
    );
    e.write("3", "c", "CREATE TABLE c (x);", "DROP TABLE c;");
    let out = e.m().up();
    assert_eq!(versions(&out.applied), ["1"], "applied before the failure");
    let err = out.error.unwrap();
    assert_eq!(err.category, Category::Sql);
    assert_eq!(err.message, "apply 2_b: exec up: no such table: nope");
    assert_eq!(err.fields.version.as_deref(), Some("2"));
    assert_eq!(err.fields.name.as_deref(), Some("b"));
    assert_eq!(err.fields.direction.as_deref(), Some("up"));
    assert_eq!(err.fields.sqlite_code.as_deref(), Some("SQLITE_ERROR"));
    assert_eq!(
        err.fields.sqlite_message.as_deref(),
        Some("no such table: nope")
    );
    assert_eq!(
        e.count("SELECT count(*) FROM sqlite_schema WHERE name = 'b'"),
        0
    );

    // A deferred foreign key fails at COMMIT: sql, wrapped `commit: `.
    e.write(
        "2",
        "b",
        "PRAGMA defer_foreign_keys = ON;\nCREATE TABLE b (a_id INTEGER REFERENCES a (id));\nINSERT INTO b VALUES (99);",
        "DROP TABLE b;",
    );
    let err = e.m().up().error.unwrap();
    assert_eq!(err.category, Category::Sql);
    assert_eq!(
        err.message,
        "apply 2_b: commit: FOREIGN KEY constraint failed"
    );
    assert_eq!(
        err.fields.sqlite_code.as_deref(),
        Some("SQLITE_CONSTRAINT_FOREIGNKEY")
    );
    assert_eq!(err.fields.version.as_deref(), Some("2"));
    assert_eq!(
        e.count("SELECT count(*) FROM sqlite_schema WHERE name = 'b'"),
        0
    );

    // An empty body.
    e.write("2", "b", "-- nothing\n\n", "DROP TABLE b;");
    let err = e.m().up().error.unwrap();
    assert_eq!(err.category, Category::EmptyMigration);
    let label = e.label("2_b.up.sql");
    assert_eq!(
        err.message,
        format!("apply 2_b: {label} is empty — add SQL or `SELECT 1;` for a deliberate no-op")
    );
    assert_eq!(err.fields.file.as_deref(), Some(label.as_str()));

    // A down failure is wrapped `revert`.
    std::fs::remove_file(e.dir.join("2_b.up.sql")).unwrap();
    std::fs::remove_file(e.dir.join("2_b.down.sql")).unwrap();
    std::fs::remove_file(e.dir.join("3_c.up.sql")).unwrap();
    std::fs::remove_file(e.dir.join("3_c.down.sql")).unwrap();
    std::fs::write(e.dir.join("1_a.down.sql"), "DROP TABLE nope;").unwrap();
    let err = e.m().down().error.unwrap();
    assert_eq!(err.message, "revert 1_a: exec down: no such table: nope");
    assert_eq!(err.fields.direction.as_deref(), Some("down"));
}

#[test]
fn engine_flow_missing_files_and_collection_errors() {
    let e = Env::new();
    e.write("1", "a", "CREATE TABLE a (x);", "DROP TABLE a;");
    assert!(e.m().up().error.is_none());
    std::fs::remove_file(e.dir.join("1_a.up.sql")).unwrap();
    std::fs::remove_file(e.dir.join("1_a.down.sql")).unwrap();
    let err = e.m().down().error.unwrap();
    assert_eq!(err.category, Category::MissingFiles);
    assert_eq!(
        err.message,
        format!(
            "migration 1 (a) is recorded as applied but its files are missing from {}",
            e.dir.display()
        )
    );
    assert_eq!(err.fields.version.as_deref(), Some("1"));
    assert_eq!(err.fields.name.as_deref(), Some("a"));

    let d = e.m().drift().unwrap();
    assert_eq!(d.issues.len(), 1);
    assert_eq!(d.issues[0].kind.as_str(), "orphaned");
    assert_eq!(d.issues[0].name, "a");
    assert_eq!(
        d.issues[0].detail,
        "applied row has no matching .up.sql file on disk"
    );

    // Collection fails after the file and the tables exist (5.3 step 1).
    let f = Env::new();
    std::fs::create_dir_all(&f.dir).unwrap();
    std::fs::write(f.dir.join("1_a.up.sql"), "SELECT 1;").unwrap();
    let err = f.m().up().error.unwrap();
    assert_eq!(err.category, Category::MigrationPair);
    assert!(f.db.exists());
    assert_eq!(
        f.count("SELECT count(*) FROM main.sqlite_schema WHERE name = 'peng_migrations'"),
        1
    );
    // Status reports the collection error without creating anything.
    let g = Env::new();
    std::fs::create_dir_all(&g.dir).unwrap();
    std::fs::write(g.dir.join("1_a.up.sql"), "SELECT 1;").unwrap();
    assert_eq!(
        g.m().status().unwrap_err().category,
        Category::MigrationPair
    );
    assert!(!g.db.exists());
}

#[test]
fn engine_flow_bad_applied_at_is_bookkeeping() {
    let e = Env::new();
    e.write("1", "a", "SELECT 1;", "SELECT 1;");
    assert!(e.m().up().error.is_none());
    e.sql()
        .execute_batch("UPDATE peng_migrations SET applied_at = 'garbage'")
        .unwrap();
    for err in [
        e.m().status().unwrap_err(),
        e.m().drift().unwrap_err(),
        e.m().up().error.unwrap(),
        e.m().down().error.unwrap(),
    ] {
        assert_eq!(err.category, Category::Bookkeeping);
        assert_eq!(
            err.message,
            "list applied: peng_migrations 1: unrecognized applied_at timestamp \"garbage\""
        );
    }
}

#[test]
fn engine_flow_checksum_drift_and_legacy_rows() {
    let e = Env::new();
    e.write("1", "a", "SELECT 1;", "SELECT 1;");
    e.write("2", "b", "SELECT 2;", "SELECT 1;");
    assert!(e.m().up().error.is_none());
    e.write("1", "a", "SELECT 11;", "SELECT 1;");
    // A row recorded without a checksum is not drift.
    e.sql()
        .execute_batch("UPDATE peng_migrations SET checksum = '' WHERE version = '2'")
        .unwrap();
    e.write("2", "b", "SELECT 22;", "SELECT 1;");
    let st = e.m().status().unwrap();
    assert!(st[0].checksum_changed && !st[1].checksum_changed);
    assert_eq!(st[1].applied_checksum, "");
    let d = e.m().drift().unwrap();
    assert_eq!(d.issues.len(), 1);
    assert_eq!(
        d.issues[0].detail,
        format!(
            "applied checksum {}, current file {}",
            &st[0].applied_checksum[..8],
            &st[0].current_checksum[..8]
        )
    );
}

#[test]
fn engine_flow_wal_and_read_only_status() {
    let e = Env::new();
    e.write("1", "a", "CREATE TABLE a (x);", "DROP TABLE a;");
    let m = e.migrator_with("?_pragma=journal_mode(wal)", OutOfOrder::Error);
    assert!(m.up().error.is_none());
    let mode: String = e
        .sql()
        .query_row("PRAGMA journal_mode", [], |r| r.get(0))
        .unwrap();
    assert_eq!(mode, "wal");
    let st = m.status().unwrap();
    assert!(st[0].applied);
    let st = e.m().status().unwrap();
    assert!(st[0].applied);
}

#[test]
fn engine_flow_label_is_go_filepath_join() {
    let e = Env::new();
    e.write("1", "a", "", "SELECT 1;");
    let m = Migrator::new(
        &format!("sqlite:{}", e.db.display()),
        DirSource(Path::new(&format!("{}/./", e.dir.display())).to_path_buf()),
        Options::default(),
    )
    .unwrap();
    let err = m.up().error.unwrap();
    assert_eq!(
        err.fields.file.as_deref(),
        Some(e.label("1_a.up.sql").as_str())
    );
}
