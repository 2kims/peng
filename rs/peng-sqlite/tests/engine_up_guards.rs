//! Up's opt-in guards through the public API: `require_migrations`
//! (#13), `newer` and `checksum_changed` (#9), `atomic` (#10). The
//! messages are the Go engine's (`sqlite/errors.go`), byte for byte.

use std::path::{Path, PathBuf};
use std::time::Duration;

use peng_sqlite::{
    CancelToken, Category, DirSource, MemorySource, Migration, Migrator, Options, OutOfOrder,
    Policy,
};

struct Env {
    _tmp: tempfile::TempDir,
    db: PathBuf,
    dir: PathBuf,
}

impl Env {
    fn new() -> Env {
        let tmp = tempfile::tempdir().unwrap();
        let root = tmp.path().canonicalize().unwrap();
        let root = strip_verbatim(&root);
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

    fn remove(&self, version: &str, name: &str) {
        for d in ["up", "down"] {
            std::fs::remove_file(self.dir.join(format!("{version}_{name}.{d}.sql"))).unwrap();
        }
    }

    fn m(&self, options: Options) -> Migrator {
        Migrator::new(
            &format!("sqlite:{}", self.db.display()),
            DirSource(self.dir.clone()),
            options,
        )
        .unwrap()
    }

    fn count(&self, sql: &str) -> i64 {
        rusqlite::Connection::open(&self.db)
            .unwrap()
            .query_row(sql, [], |r| r.get(0))
            .unwrap()
    }

    fn tables(&self, names: &str) -> i64 {
        self.count(&format!(
            "SELECT COUNT(*) FROM main.sqlite_schema WHERE name IN ({names})"
        ))
    }
}

fn strip_verbatim(p: &Path) -> PathBuf {
    match p.to_str().and_then(|s| s.strip_prefix(r"\\?\")) {
        Some(rest) if rest.as_bytes().get(1) == Some(&b':') => PathBuf::from(rest),
        _ => p.to_path_buf(),
    }
}

fn require() -> Options {
    Options {
        require_migrations: true,
        ..Options::default()
    }
}

// --- require_migrations (#13) ---

#[test]
fn require_migrations_missing_directory_creates_nothing() {
    let e = Env::new();
    let out = e.m(require()).up();
    let err = out.error.expect("refused");
    assert_eq!(err.category, Category::MigrationsDir);
    let dir = e.dir.display().to_string();
    assert_eq!(
        err.message,
        format!("peng/sqlite: migrations directory {dir} does not exist")
    );
    assert_eq!(err.fields.path.as_deref(), Some(dir.as_str()));
    assert!(out.applied.is_empty());
    assert!(!e.db.exists());
    assert!(!e.db.with_extension("db.peng-lock").exists());
    let st = e.m(require()).status().unwrap_err();
    assert_eq!(st.message, err.message);
    // Off by default.
    assert!(e.m(Options::default()).up().error.is_none());
}

#[test]
fn require_migrations_empty_directory() {
    let e = Env::new();
    std::fs::create_dir_all(&e.dir).unwrap();
    std::fs::write(e.dir.join("README"), "x").unwrap();
    let err = e.m(require()).up().error.expect("refused");
    assert_eq!(err.category, Category::MigrationsDir);
    assert_eq!(
        err.message,
        format!(
            "peng/sqlite: migrations directory {} holds no migrations",
            e.dir.display()
        )
    );
    assert!(!e.db.exists());
    e.write("1", "a", "CREATE TABLE a (x);", "DROP TABLE a;");
    let out = e.m(require()).up();
    assert!(out.error.is_none(), "{:?}", out.error);
    assert_eq!(out.applied.len(), 1);
}

#[test]
fn require_migrations_empty_memory_list() {
    let e = Env::new();
    let m = Migrator::new(
        &format!("sqlite:{}", e.db.display()),
        MemorySource(Vec::<Migration>::new()),
        require(),
    )
    .unwrap();
    let err = m.up().error.expect("refused");
    assert_eq!(err.category, Category::MigrationsDir);
    assert_eq!(
        err.message,
        "peng/sqlite: in-memory migrations hold no migrations"
    );
    assert_eq!(err.fields.path, None);
    assert!(!e.db.exists());
}

// --- newer, checksum_changed (#9) ---

fn applied_two() -> Env {
    let e = Env::new();
    e.write("1", "a", "CREATE TABLE a (x);", "DROP TABLE a;");
    e.write("2", "b", "CREATE TABLE b (x);", "DROP TABLE b;");
    assert!(e.m(Options::default()).up().error.is_none());
    e
}

#[test]
fn newer_database_error_and_warn() {
    let e = applied_two();
    e.remove("2", "b");
    e.write("0", "z", "CREATE TABLE z (x);", "DROP TABLE z;");
    let opts = |p| Options {
        newer: Some(p),
        out_of_order: OutOfOrder::Warn,
        ..Options::default()
    };
    let out = e.m(opts(Policy::Error)).up();
    let err = out.error.expect("refused");
    assert_eq!(err.category, Category::NewerDatabase);
    assert_eq!(
        err.message,
        "peng/sqlite: the database is newer than the migrations: applied version 2 is above the highest migration, 1_a"
    );
    assert_eq!(err.fields.head.as_deref(), Some("2"));
    assert_eq!(err.fields.migrations, vec!["1_a".to_owned()]);
    assert_eq!(e.tables("'z'"), 0);

    let out = e.m(opts(Policy::Warn)).up();
    assert!(out.error.is_none(), "{:?}", out.error);
    assert_eq!(out.applied.len(), 1);
    assert_eq!(out.warnings.len(), 1);
    assert_eq!(out.warnings[0].category, Category::NewerDatabase);
}

#[test]
fn newer_ignores_orphans_below_the_highest_file_and_handles_no_files() {
    let e = applied_two();
    e.remove("1", "a");
    let newer = Options {
        newer: Some(Policy::Error),
        ..Options::default()
    };
    assert!(e.m(newer.clone()).up().error.is_none());
    e.remove("2", "b");
    let err = e.m(newer).up().error.expect("refused");
    assert_eq!(
        err.message,
        "peng/sqlite: the database is newer than the migrations: applied version 2 is above the highest migration, none"
    );
    assert!(err.fields.migrations.is_empty());
}

#[test]
fn checksum_changed_error_and_warn() {
    let e = applied_two();
    // A CRLF rewrite of an applied file is a changed file: checksums
    // cover exact bytes.
    e.write("2", "b", "CREATE TABLE b (x);\r\n", "DROP TABLE b;");
    e.write("3", "c", "CREATE TABLE c (x);", "DROP TABLE c;");
    let opts = |p| Options {
        checksum_changed: Some(p),
        ..Options::default()
    };
    let err = e.m(opts(Policy::Error)).up().error.expect("refused");
    assert_eq!(err.category, Category::Drift);
    assert_eq!(
        err.message,
        "peng/sqlite: applied migration(s) changed since they were applied: 2_b"
    );
    assert_eq!(err.fields.issues.len(), 1);
    let issue = &err.fields.issues[0];
    assert_eq!(
        (
            issue.kind.as_str(),
            issue.version.as_str(),
            issue.name.as_str()
        ),
        ("checksum_changed", "2", "b")
    );
    assert!(issue.detail.starts_with("applied checksum "), "{issue:?}");
    assert_eq!(e.tables("'c'"), 0);
    let out = e.m(opts(Policy::Warn)).up();
    assert!(out.error.is_none(), "{:?}", out.error);
    assert_eq!(out.applied.len(), 1);
    assert_eq!(out.warnings.len(), 1);
    assert_eq!(out.warnings[0].category, Category::Drift);
}

#[test]
fn drift_report_error() {
    let e = applied_two();
    let m = e.m(Options::default());
    assert!(m.drift().unwrap().error().is_none());
    e.remove("2", "b");
    let err = m.drift().unwrap().error().expect("issues");
    assert_eq!(err.category, Category::Drift);
    assert_eq!(err.message, "peng/sqlite: drift detected: 1 issue(s)");
    assert_eq!(err.fields.issues[0].kind, "orphaned");
}

// --- atomic (#10) ---

fn atomic() -> Options {
    Options {
        atomic: true,
        ..Options::default()
    }
}

fn three_pending(e: &Env) {
    e.write("1", "a", "CREATE TABLE a (x);", "DROP TABLE a;");
    e.write(
        "2",
        "b",
        "CREATE TABLE b (id INTEGER PRIMARY KEY); INSERT INTO b VALUES (1); INSERT INTO b VALUES (1);",
        "DROP TABLE b;",
    );
    e.write("3", "c", "CREATE TABLE c (x);", "DROP TABLE c;");
}

#[test]
fn atomic_failure_applies_nothing() {
    let e = Env::new();
    three_pending(&e);
    let out = e.m(atomic()).up();
    let err = out.error.expect("failed");
    assert!(out.applied.is_empty());
    assert_eq!(err.category, Category::Sql);
    assert!(err.message.starts_with("apply 2_b: exec up: "), "{err}");
    assert_eq!(err.fields.version.as_deref(), Some("2"));
    assert_eq!(e.tables("'a', 'b', 'c'"), 0);
    assert_eq!(e.count("SELECT COUNT(*) FROM main.peng_migrations"), 0);

    e.write("2", "b", "CREATE TABLE b (x);", "DROP TABLE b;");
    let out = e.m(atomic()).up();
    assert!(out.error.is_none(), "{:?}", out.error);
    assert_eq!(out.applied.len(), 3);
    assert_eq!(
        e.count("SELECT COUNT(*) FROM main.peng_migrations WHERE checksum <> ''"),
        3
    );
    let again = e.m(atomic()).up();
    assert!(again.error.is_none() && again.applied.is_empty());
}

#[test]
fn atomic_refuses_fk_off() {
    let e = Env::new();
    three_pending(&e);
    e.write(
        "2",
        "b",
        "-- peng:foreign_keys off\nCREATE TABLE b (x);",
        "DROP TABLE b;",
    );
    let out = e.m(atomic()).up();
    let err = out.error.expect("refused");
    assert_eq!(err.category, Category::AtomicUnsupported);
    assert_eq!(
        err.message,
        r#"peng/sqlite: an atomic up cannot apply 2_b: its "-- peng:foreign_keys off" directive turns foreign keys off outside a transaction"#
    );
    assert_eq!(err.fields.version.as_deref(), Some("2"));
    assert_eq!(err.fields.name.as_deref(), Some("b"));
    assert!(out.applied.is_empty());
    assert_eq!(e.tables("'a'"), 0);
}

#[test]
fn atomic_cancel_rolls_back_everything() {
    let e = Env::new();
    e.write("1", "a", "CREATE TABLE a (x);", "DROP TABLE a;");
    e.write(
        "2",
        "slow",
        "CREATE TABLE s AS WITH RECURSIVE r(x) AS (SELECT 1 UNION ALL SELECT x + 1 FROM r) SELECT x FROM r LIMIT 400000000;",
        "DROP TABLE s;",
    );
    let token = CancelToken::new();
    let m = e.m(Options {
        cancel: Some(token.clone()),
        ..atomic()
    });
    let out = std::thread::scope(|s| {
        let h = s.spawn(|| m.up());
        // 1_a has run by then; per-migration transactions would have
        // committed it.
        std::thread::sleep(Duration::from_millis(500));
        token.cancel();
        h.join().unwrap()
    });
    let err = out.error.expect("cancelled");
    assert_eq!(err.category, Category::Cancelled);
    assert!(out.applied.is_empty());
    assert_eq!(e.tables("'a', 's'"), 0);
}

/// Progress events of an up run, as strings.
fn events(m: &Migrator) -> (peng_sqlite::UpOutcome, Vec<String>) {
    let mut ev = Vec::new();
    let out = m.up_with_progress(&mut |p: peng_sqlite::Progress<'_>| {
        ev.push(match p {
            peng_sqlite::Progress::LockWait { .. } => "lock_wait".to_owned(),
            peng_sqlite::Progress::LockAcquired => "lock_acquired".to_owned(),
            peng_sqlite::Progress::MigrationStarted { version, .. } => format!("started {version}"),
            peng_sqlite::Progress::MigrationApplied { version, .. } => format!("applied {version}"),
            _ => "other".to_owned(),
        });
    });
    (out, ev)
}

// Contract 1.1: in an atomic run every migration_applied comes after the
// one COMMIT; a failed atomic run emits none.
#[test]
fn atomic_progress_applied_events_follow_the_commit() {
    let e = Env::new();
    three_pending(&e);
    let (out, ev) = events(&e.m(atomic()));
    assert!(out.error.is_some());
    assert_eq!(
        ev,
        ["lock_wait", "lock_acquired", "started 1", "started 2"],
        "a failed atomic run emits no migration_applied"
    );

    e.write("2", "b", "CREATE TABLE b (x);", "DROP TABLE b;");
    let (out, ev) = events(&e.m(atomic()));
    assert!(out.error.is_none(), "{:?}", out.error);
    assert_eq!(
        ev,
        [
            "lock_wait",
            "lock_acquired",
            "started 1",
            "started 2",
            "started 3",
            "applied 1",
            "applied 2",
            "applied 3",
        ]
    );
}

#[test]
fn atomic_refusal_emits_no_migration_events() {
    let e = Env::new();
    three_pending(&e);
    e.write(
        "2",
        "b",
        "-- peng:foreign_keys off-strict\nCREATE TABLE b (x);",
        "DROP TABLE b;",
    );
    let (out, ev) = events(&e.m(atomic()));
    let err = out.error.expect("refused");
    assert_eq!(err.category, Category::AtomicUnsupported);
    assert_eq!(
        err.message,
        r#"peng/sqlite: an atomic up cannot apply 2_b: its "-- peng:foreign_keys off-strict" directive turns foreign keys off outside a transaction"#
    );
    assert_eq!(ev, ["lock_wait", "lock_acquired"]);
    // require_migrations refuses before the lock: no events at all.
    let empty = Env::new();
    let (out, ev) = events(&empty.m(require()));
    assert!(out.error.is_some());
    assert!(ev.is_empty(), "{ev:?}");
}
