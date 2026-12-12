//! In-crate tests of the engine: they build a [`Migrator`] and
//! [`Migration`] values directly and drive the connection, store and FK-off
//! code, so most do not depend on the DSN, collection, validator or lock
//! modules of other tasks.

use std::borrow::Cow;
use std::path::{Path, PathBuf};
use std::time::Duration;

use peng_core::{Category, Direction, Error, Migration, MigrationSource, ParsedDsn, TxLock};
use rusqlite::{Connection, OpenFlags};

use super::{execute, status};
use crate::conn::{self, Conn, sqlite_uri};
use crate::{CancelToken, Migrator, Options, fk, store};

/// Migrations held in a vector, returned as given.
#[derive(Debug, Clone)]
struct VecSource(Vec<Migration>);

impl MigrationSource for VecSource {
    fn load(&self) -> Result<Vec<Migration>, Error> {
        Ok(self.0.clone())
    }
    fn describe(&self) -> String {
        "m".to_owned()
    }
}

fn mig(version: &str, name: &str, up: &str, down: &str) -> Migration {
    Migration {
        version: version.to_owned(),
        name: name.to_owned(),
        up: Cow::Owned(up.as_bytes().to_vec()),
        down: Cow::Owned(down.as_bytes().to_vec()),
        up_label: format!("m/{version}_{name}.up.sql"),
        down_label: format!("m/{version}_{name}.down.sql"),
    }
}

fn db_path(dir: &Path) -> PathBuf {
    dir.join("db").join("app.db")
}

/// A migrator for `<dir>/db/app.db` with the default pragmas, built the
/// way `Migrator::new` would from a normalized DSN.
fn migrator(dir: &Path, migrations: Vec<Migration>) -> Migrator {
    migrator_with(dir, migrations, Vec::new(), TxLock::Immediate, "")
}

fn migrator_with(
    dir: &Path,
    migrations: Vec<Migration>,
    extra_pragmas: Vec<(&str, &str)>,
    txlock: TxLock,
    uri_params: &str,
) -> Migrator {
    let path = db_path(dir);
    let mut pragmas = vec![
        ("busy_timeout".to_owned(), "busy_timeout(5000)".to_owned()),
        ("foreign_keys".to_owned(), "foreign_keys(1)".to_owned()),
    ];
    for (n, v) in extra_pragmas {
        pragmas.push((n.to_owned(), v.to_owned()));
    }
    let mut normalized = format!(
        "file:{}?_pragma=busy_timeout%285000%29&_pragma=foreign_keys%281%29&_txlock=immediate",
        path.display()
    );
    normalized.push_str(uri_params);
    Migrator {
        normalized_bytes: normalized.clone().into_bytes(),
        normalized_dsn: normalized,
        db: ParsedDsn {
            path,
            pragmas,
            txlock,
        },
        source: Box::new(VecSource(migrations)),
        options: Options::default(),
    }
}

/// Opens the database for writing and runs the bookkeeping DDL, as
/// Up/Down do after taking the lock.
fn open_rw(m: &Migrator) -> Conn {
    let c = conn::open(m, true).unwrap().unwrap();
    store::ensure_tables(&c.db).unwrap();
    c
}

/// A separate connection, like another process.
fn helper(m: &Migrator) -> Connection {
    Connection::open(&m.db.path).unwrap()
}

fn query_i64(db: &Connection, sql: &str) -> i64 {
    db.query_row(sql, [], |r| r.get(0)).unwrap()
}

/// Inserts rows with foreign keys off, as an out-of-band writer would.
fn insert_orphans(db: &Connection, stmts: &[&str]) {
    db.execute_batch("PRAGMA foreign_keys = OFF").unwrap();
    for s in stmts {
        db.execute_batch(s).unwrap();
    }
    db.execute_batch("PRAGMA foreign_keys = ON").unwrap();
}

fn fk_on(c: &Conn) -> i64 {
    query_i64(&c.db, "PRAGMA foreign_keys")
}

const ORPHAN_SCHEMA: &str = "CREATE TABLE authors (id INTEGER PRIMARY KEY);
CREATE TABLE notes (author_id INTEGER REFERENCES authors (id), body TEXT NOT NULL);
INSERT INTO authors (id) VALUES (1);
INSERT INTO notes (author_id, body) VALUES (1, 'ok');
";

/// What the Go engine leaves in `sqlite_schema` after its first touch of
/// a new file (`sqlite.NewStore().EnsureTables` on a fresh database,
/// `SELECT type, name, tbl_name, sql FROM sqlite_schema ORDER BY rowid`,
/// generated once with the Go engine at feat/rust-engine feacbd6).
const GO_SCHEMA: [(&str, &str, &str, Option<&str>); 4] = [
    (
        "table",
        "peng_migrations",
        "peng_migrations",
        Some(
            "CREATE TABLE peng_migrations (\n    version     TEXT PRIMARY KEY NOT NULL,\n    name        TEXT NOT NULL,\n    applied_at  TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),\n    duration_ms INTEGER NOT NULL,\n    checksum    TEXT NOT NULL DEFAULT ''\n)",
        ),
    ),
    (
        "index",
        "sqlite_autoindex_peng_migrations_1",
        "peng_migrations",
        None,
    ),
    (
        "table",
        "peng_seeds",
        "peng_seeds",
        Some(
            "CREATE TABLE peng_seeds (\n    version     TEXT PRIMARY KEY NOT NULL,\n    name        TEXT NOT NULL,\n    applied_at  TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),\n    duration_ms INTEGER NOT NULL\n)",
        ),
    ),
    ("index", "sqlite_autoindex_peng_seeds_1", "peng_seeds", None),
];

#[test]
fn bookkeeping_ddl_is_byte_exact() {
    // The DDL is the contract's text (5.1) byte for byte...
    let contract = std::fs::read_to_string(
        Path::new(env!("CARGO_MANIFEST_DIR")).join("../../docs/rust-compat-contract.md"),
    )
    .unwrap();
    let start = contract.find("```sql\n").unwrap() + "```sql\n".len();
    // The block's last line ends with the newline before the closing fence;
    // Go's ensureTablesSQL ends ");\n" (the blank line shows that newline).
    let end = start + contract[start..].find("\n```").unwrap();
    assert_eq!(store::ENSURE_TABLES_SQL, &contract[start..end]);
    assert!(
        store::ENSURE_TABLES_SQL.starts_with("\nCREATE TABLE IF NOT EXISTS main.peng_migrations (")
    );
    assert!(store::ENSURE_TABLES_SQL.ends_with("    duration_ms INTEGER NOT NULL\n);\n"));

    // ...and leaves exactly what the Go engine leaves, run twice.
    let dir = tempfile::tempdir().unwrap();
    let m = migrator(dir.path(), Vec::new());
    let c = open_rw(&m);
    store::ensure_tables(&c.db).unwrap();
    let mut st =
        c.db.prepare("SELECT type, name, tbl_name, sql FROM sqlite_schema ORDER BY rowid")
            .unwrap();
    let got: Vec<(String, String, String, Option<String>)> = st
        .query_map([], |r| Ok((r.get(0)?, r.get(1)?, r.get(2)?, r.get(3)?)))
        .unwrap()
        .collect::<Result<_, _>>()
        .unwrap();
    let want: Vec<(String, String, String, Option<String>)> = GO_SCHEMA
        .iter()
        .map(|(a, b, c, d)| {
            (
                (*a).to_owned(),
                (*b).to_owned(),
                (*c).to_owned(),
                d.map(str::to_owned),
            )
        })
        .collect();
    assert_eq!(got, want);
}

#[test]
fn txlock_and_pragmas_applied() {
    let dir = tempfile::tempdir().unwrap();
    // The DSN's pragmas run on the connection, busy_timeout first.
    let m = migrator_with(
        dir.path(),
        Vec::new(),
        vec![("cache_size", "cache_size(-1234)")],
        TxLock::Immediate,
        "",
    );
    let c = open_rw(&m);
    assert_eq!(query_i64(&c.db, "PRAGMA busy_timeout"), 5000);
    assert_eq!(query_i64(&c.db, "PRAGMA foreign_keys"), 1);
    assert_eq!(query_i64(&c.db, "PRAGMA cache_size"), -1234);
    c.db.execute_batch("CREATE TABLE t (x)").unwrap();
    drop(c);

    // _txlock selects the BEGIN mode; another connection observes it.
    let other = || {
        let o = helper(&migrator(dir.path(), Vec::new()));
        o.busy_timeout(Duration::ZERO).unwrap();
        o
    };
    for (mode, write_blocked, read_blocked) in [
        (TxLock::Deferred, false, false),
        (TxLock::Immediate, true, false),
        (TxLock::Exclusive, true, true),
    ] {
        let m = migrator_with(dir.path(), Vec::new(), Vec::new(), mode, "");
        let c = conn::open(&m, true).unwrap().unwrap();
        c.begin().unwrap();
        let o = other();
        let w = o.execute_batch("BEGIN IMMEDIATE; ROLLBACK");
        assert_eq!(w.is_err(), write_blocked, "{mode:?}: write {w:?}");
        let r = o.query_row("SELECT count(*) FROM t", [], |r| r.get::<_, i64>(0));
        assert_eq!(r.is_err(), read_blocked, "{mode:?}: read {r:?}");
        c.rollback();
    }

    // A pragma that fails fails the open (bookkeeping, with the code).
    let m = migrator_with(
        dir.path(),
        Vec::new(),
        vec![("no_such", "foreign_keys = (")],
        TxLock::Immediate,
        "",
    );
    let e = conn::open(&m, true).unwrap_err();
    assert_eq!(e.category, Category::Bookkeeping);
    assert_eq!(e.fields.sqlite_code.as_deref(), Some("SQLITE_ERROR"));
    assert!(e.message.starts_with("peng/sqlite: open "), "{}", e.message);

    // SQLite URI parameters reach SQLite; the `_` ones do not.
    assert_eq!(
        sqlite_uri(b"file:/a%3Fb.db?_pragma=x%28%29&cache=private&_txlock=immediate&vfs=v"),
        b"file:/a%3Fb.db?cache=private&vfs=v"
    );
    assert_eq!(sqlite_uri(b"file:/a.db?_txlock=immediate"), b"file:/a.db");
    // A path that is not UTF-8 keeps its bytes (contract 5.9).
    assert_eq!(
        sqlite_uri(b"file:/caf\xe9/a.db?_txlock=immediate"),
        b"file:/caf\xe9/a.db"
    );
    let m = migrator_with(
        dir.path(),
        Vec::new(),
        Vec::new(),
        TxLock::Immediate,
        "&vfs=peng-no-such-vfs",
    );
    let e = conn::open(&m, true).unwrap_err();
    assert!(
        e.message.contains("no such vfs: peng-no-such-vfs"),
        "{}",
        e.message
    );
}

#[test]
fn status_never_creates_database() {
    let dir = tempfile::tempdir().unwrap();
    let m = migrator(
        dir.path(),
        vec![mig("1", "a", "CREATE TABLE a (x);", "DROP TABLE a;")],
    );
    let st = status(&m).unwrap();
    assert_eq!(st.len(), 1);
    assert!(!st[0].applied && !st[0].out_of_order && st[0].applied_at.is_none());
    let d = super::drift(&m).unwrap();
    assert!(d.issues.is_empty());
    assert!(!m.db.path.exists(), "status created the database");
    assert!(
        !m.db.path.parent().unwrap().exists(),
        "status created the directory"
    );

    // An existing file without the tables: still nothing applied, and the
    // tables are not created.
    std::fs::create_dir_all(m.db.path.parent().unwrap()).unwrap();
    helper(&m).execute_batch("CREATE TABLE other (x)").unwrap();
    let st = status(&m).unwrap();
    assert!(!st[0].applied);
    assert_eq!(
        query_i64(
            &helper(&m),
            "SELECT count(*) FROM sqlite_schema WHERE name LIKE 'peng_%'"
        ),
        0
    );
}

#[test]
fn temp_table_cannot_shadow_bookkeeping() {
    let dir = tempfile::tempdir().unwrap();
    let m = migrator(dir.path(), Vec::new());
    let c = open_rw(&m);
    c.db.execute_batch(
        "CREATE TEMP TABLE peng_migrations (version TEXT PRIMARY KEY NOT NULL, name TEXT NOT NULL, \
         applied_at TEXT NOT NULL DEFAULT '', duration_ms INTEGER NOT NULL, checksum TEXT NOT NULL DEFAULT '');",
    )
    .unwrap();
    store::insert(&c.db, "1", "a", 3, "abc").unwrap();
    store::insert(&c.db, "2", "b", 0, "").unwrap();
    assert_eq!(
        query_i64(&c.db, "SELECT count(*) FROM temp.peng_migrations"),
        0
    );
    let h = helper(&m);
    assert_eq!(
        query_i64(&h, "SELECT count(*) FROM main.peng_migrations"),
        2
    );
    // applied_at came from the column default.
    assert_eq!(
        query_i64(
            &h,
            "SELECT count(*) FROM peng_migrations WHERE applied_at GLOB '[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]T*Z'"
        ),
        2
    );
    store::delete(&c.db, "1").unwrap();
    assert_eq!(
        query_i64(&h, "SELECT count(*) FROM main.peng_migrations"),
        1
    );
    assert!(store::migrations_table_exists(&c.db).unwrap());

    // A TEMP table alone is not the bookkeeping table.
    let dir2 = tempfile::tempdir().unwrap();
    let m2 = migrator(dir2.path(), Vec::new());
    let c2 = conn::open(&m2, true).unwrap().unwrap();
    c2.db
        .execute_batch("CREATE TEMP TABLE peng_migrations (version TEXT)")
        .unwrap();
    assert!(!store::migrations_table_exists(&c2.db).unwrap());
    // Nor is the seeds table.
    c2.db
        .execute_batch("CREATE TABLE main.peng_seeds (x)")
        .unwrap();
    assert!(!store::migrations_table_exists(&c2.db).unwrap());
}

#[test]
fn fk_restored_after_failure() {
    let dir = tempfile::tempdir().unwrap();
    let m = migrator(dir.path(), Vec::new());
    let mut c = open_rw(&m);

    // The body fails: sql error with the migration's fields, rolled back,
    // foreign keys back on.
    let bad = mig(
        "1",
        "bad",
        "CREATE TABLE a (x);\nINSERT INTO nope VALUES (1);",
        "SELECT 1;",
    );
    let e = execute(&mut c, &bad, Direction::Up, true).unwrap_err();
    assert_eq!(e.category, Category::Sql);
    assert_eq!(e.fields.sqlite_code.as_deref(), Some("SQLITE_ERROR"));
    assert_eq!(
        e.fields.sqlite_message.as_deref(),
        Some("no such table: nope")
    );
    assert_eq!(e.fields.version.as_deref(), Some("1"));
    assert_eq!(e.fields.name.as_deref(), Some("bad"));
    assert_eq!(e.fields.direction.as_deref(), Some("up"));
    assert_eq!(e.message, "exec up: no such table: nope");
    assert_eq!(fk_on(&c), 1);
    assert_eq!(
        query_i64(&c.db, "SELECT count(*) FROM sqlite_schema WHERE name = 'a'"),
        0
    );
    assert_eq!(query_i64(&c.db, "SELECT count(*) FROM peng_migrations"), 0);

    // The step itself fails.
    let e = fk::run_fk_off(&mut c, "f.sql", |_| {
        Err(Error::new(Category::Bookkeeping, "boom"))
    })
    .unwrap_err();
    assert_eq!(e.message, "boom");
    assert_eq!(fk_on(&c), 1);

    // A new violation fails, and foreign keys are still restored.
    c.db.execute_batch(ORPHAN_SCHEMA).unwrap();
    let orphan = mig(
        "2",
        "orphan",
        "INSERT INTO notes (author_id, body) VALUES (5, 'x');",
        "SELECT 1;",
    );
    let e = execute(&mut c, &orphan, Direction::Up, true).unwrap_err();
    assert_eq!(e.category, Category::FkViolation);
    assert_eq!(e.fields.file.as_deref(), Some("m/2_orphan.up.sql"));
    assert_eq!(e.fields.more, Some(0));
    assert_eq!(e.fields.violations.len(), 1);
    assert_eq!(e.fields.violations[0].table, "notes");
    assert_eq!(e.fields.violations[0].columns, "author_id");
    assert_eq!(e.fields.violations[0].parent, "authors");
    assert_eq!(e.fields.violations[0].new_rows, 1);
    assert!(
        e.message.ends_with("; the migration was rolled back"),
        "{}",
        e.message
    );
    assert_eq!(fk_on(&c), 1);
    assert_eq!(
        query_i64(&c.db, "SELECT count(*) FROM notes WHERE author_id = 5"),
        0
    );

    // Success leaves them on as well, and records the row.
    let ok = mig(
        "3",
        "ok",
        "INSERT INTO notes (author_id, body) VALUES (1, 'y');",
        "SELECT 1;",
    );
    execute(&mut c, &ok, Direction::Up, true).unwrap();
    assert_eq!(fk_on(&c), 1);
    assert_eq!(
        query_i64(
            &c.db,
            "SELECT count(*) FROM peng_migrations WHERE version = '3'"
        ),
        1
    );
}

/// A rebuild that only moves pre-existing orphans passes; one that swaps
/// an orphan for a different dangling key fails, even though the number
/// of violations per table pair is unchanged.
#[test]
fn fk_off_rejects_swapped_orphan() {
    let dir = tempfile::tempdir().unwrap();
    let m = migrator(dir.path(), Vec::new());
    let mut c = open_rw(&m);
    c.db.execute_batch(ORPHAN_SCHEMA).unwrap();
    insert_orphans(
        &helper(&m),
        &["INSERT INTO notes (author_id, body) VALUES (777, 'old orphan')"],
    );

    let rebuild = mig(
        "2",
        "rebuild",
        "CREATE TABLE notes_new (author_id INTEGER REFERENCES authors (id), body TEXT NOT NULL, pinned INTEGER NOT NULL DEFAULT 0);
INSERT INTO notes_new (author_id, body) SELECT author_id, body FROM notes ORDER BY rowid DESC;
DROP TABLE notes;
ALTER TABLE notes_new RENAME TO notes;",
        "SELECT 1;",
    );
    execute(&mut c, &rebuild, Direction::Up, true).unwrap();

    let swap = mig(
        "3",
        "swap_orphan",
        "DELETE FROM notes WHERE author_id = 777;\nINSERT INTO notes (author_id, body) VALUES (888, 'new orphan');",
        "SELECT 1;",
    );
    let e = execute(&mut c, &swap, Direction::Up, true).unwrap_err();
    assert_eq!(e.category, Category::FkViolation, "{e:?}");
    assert!(
        e.message.contains("notes(author_id) = (888) → authors"),
        "{}",
        e.message
    );
    assert!(!e.message.contains("= (777)"), "{}", e.message);
    assert_eq!(e.fields.violations.len(), 1);
    assert_eq!(e.fields.violations[0].values, "(888)");
    let h = helper(&m);
    assert_eq!(
        query_i64(&h, "SELECT count(*) FROM notes WHERE author_id = 777"),
        1
    );
    assert_eq!(
        query_i64(&h, "SELECT count(*) FROM notes WHERE author_id = 888"),
        0
    );
    assert_eq!(
        query_i64(
            &h,
            "SELECT count(*) FROM peng_migrations WHERE version = '3'"
        ),
        0
    );
    assert_eq!(fk_on(&c), 1);

    // A second row with the existing dangling key is new too.
    let dup = mig(
        "4",
        "dup",
        "INSERT INTO notes (author_id, body) VALUES (777, 'again');",
        "SELECT 1;",
    );
    let e = execute(&mut c, &dup, Direction::Up, true).unwrap_err();
    assert!(
        e.message.contains("notes(author_id) = (777) → authors"),
        "{}",
        e.message
    );
}

/// A rebuild that turns the orphan's stored 777 into the text '777' keeps
/// its key (contract 5.7, D-R7).
#[test]
fn fk_affinity_change_keeps_orphan_key() {
    let dir = tempfile::tempdir().unwrap();
    let m = migrator(dir.path(), Vec::new());
    let mut c = open_rw(&m);
    c.db.execute_batch(ORPHAN_SCHEMA).unwrap();
    insert_orphans(
        &helper(&m),
        &["INSERT INTO notes (author_id, body) VALUES (777, 'orphan')"],
    );
    let text = mig(
        "2",
        "text_author_id",
        "CREATE TABLE notes_new (author_id TEXT REFERENCES authors (id), body TEXT NOT NULL);
INSERT INTO notes_new (author_id, body) SELECT author_id, body FROM notes;
DROP TABLE notes;
ALTER TABLE notes_new RENAME TO notes;",
        "SELECT 1;",
    );
    execute(&mut c, &text, Direction::Up, true).unwrap();
    let h = helper(&m);
    assert_eq!(
        query_i64(
            &h,
            "SELECT count(*) FROM notes WHERE typeof(author_id) = 'text' AND author_id = '777'"
        ),
        1
    );
    assert_eq!(
        query_i64(
            &h,
            "SELECT count(*) FROM peng_migrations WHERE version = '2'"
        ),
        1
    );
}

#[test]
fn fk_off_without_rowid_and_many_violations() {
    let dir = tempfile::tempdir().unwrap();
    let m = migrator(dir.path(), Vec::new());
    let mut c = open_rw(&m);
    c.db.execute_batch(
        "CREATE TABLE authors (id INTEGER PRIMARY KEY, org TEXT, UNIQUE (id, org));
CREATE TABLE tags (author_id INTEGER NOT NULL REFERENCES authors, tag TEXT NOT NULL, PRIMARY KEY (author_id, tag)) WITHOUT ROWID;
CREATE TABLE books (id INTEGER PRIMARY KEY, author_id INTEGER, org TEXT, FOREIGN KEY (author_id, org) REFERENCES authors (id, org));
INSERT INTO authors (id) VALUES (1);
INSERT INTO tags VALUES (1, 'ok');",
    )
    .unwrap();
    insert_orphans(&helper(&m), &["INSERT INTO tags VALUES (777, 'orphan')"]);
    let rebuild = mig(
        "2",
        "rebuild_tags",
        "CREATE TABLE tags_new (author_id INTEGER NOT NULL REFERENCES authors, tag TEXT NOT NULL, note TEXT, PRIMARY KEY (author_id, tag)) WITHOUT ROWID;
INSERT INTO tags_new (author_id, tag) SELECT author_id, tag FROM tags;
DROP TABLE tags;
ALTER TABLE tags_new RENAME TO tags;",
        "SELECT 1;",
    );
    execute(&mut c, &rebuild, Direction::Up, true).unwrap();
    let swap = mig(
        "3",
        "swap",
        "DELETE FROM tags WHERE author_id = 777;\nINSERT INTO tags (author_id, tag) VALUES (888, 'new'), (888, 'new2');",
        "SELECT 1;",
    );
    let e = execute(&mut c, &swap, Direction::Up, true).unwrap_err();
    assert!(
        e.message
            .contains("tags(author_id) = (888) → authors (2 new rows)"),
        "{}",
        e.message
    );
    assert_eq!(e.fields.violations[0].new_rows, 2);

    let mut inserts = String::new();
    for i in 1..=7 {
        inserts.push_str(&format!(
            "INSERT INTO books (author_id, org) VALUES ({}, 'acme');\n",
            100 + i
        ));
    }
    let many = mig("4", "many", &inserts, "SELECT 1;");
    let e = execute(&mut c, &many, Direction::Up, true).unwrap_err();
    assert_eq!(e.fields.violations.len(), 5);
    assert_eq!(e.fields.more, Some(2));
    assert_eq!(e.fields.violations[0].values, "(101, \"acme\")");
    assert_eq!(e.fields.violations[0].columns, "author_id, org");
    assert_eq!(e.fields.violations[4].values, "(105, \"acme\")");
    assert!(
        e.message
            .contains("; and 2 more; the migration was rolled back"),
        "{}",
        e.message
    );
    assert_eq!(fk_on(&c), 1);
}

#[test]
fn cancel_interrupts_running_sql() {
    // An endless recursive CTE; cancelled from another thread.
    const SLOW: &str = "CREATE TABLE marker (x);
WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x + 1 FROM c) SELECT count(*) FROM c;";
    for fk_off in [false, true] {
        let dir = tempfile::tempdir().unwrap();
        let mut m = migrator(dir.path(), Vec::new());
        let token = CancelToken::new();
        m.options.cancel = Some(token.clone());
        let mut c = open_rw(&m);
        // An earlier FK-off migration on the same connection leaves it
        // interruptible.
        let prep = mig("0", "prep", "CREATE TABLE p (x);", "SELECT 1;");
        execute(&mut c, &prep, Direction::Up, true).unwrap();
        let t = std::thread::spawn(move || {
            std::thread::sleep(Duration::from_millis(200));
            token.cancel();
        });
        let slow = mig("1", "slow", SLOW, "SELECT 1;");
        let e = execute(&mut c, &slow, Direction::Up, fk_off).unwrap_err();
        t.join().unwrap();
        assert_eq!(
            e.fields.sqlite_code.as_deref(),
            Some("SQLITE_INTERRUPT"),
            "{e:?}"
        );
        assert_eq!(e.fields.version.as_deref(), Some("1"), "{e:?}");
        let settled = super::settle(&m, e);
        assert_eq!(settled.category, Category::Cancelled);
        // Contract 4: `cancelled` has no extra fields, though the body
        // error it replaces had version, name, direction and SQLite fields.
        assert_eq!(*settled.fields, peng_core::Fields::default(), "{settled:?}");
        assert!(settled.message.starts_with("exec up: "), "{settled:?}");
        assert_eq!(fk_on(&c), 1, "fk_off={fk_off}");
        let h = helper(&m);
        assert_eq!(
            query_i64(
                &h,
                "SELECT count(*) FROM peng_migrations WHERE version = '1'"
            ),
            0
        );
        assert_eq!(
            query_i64(
                &h,
                "SELECT count(*) FROM sqlite_schema WHERE name = 'marker'"
            ),
            0
        );
        // The next migration on a cancelled operation does not start.
        let next = mig("2", "next", "CREATE TABLE n (x);", "SELECT 1;");
        let e = execute(&mut c, &next, Direction::Up, false).unwrap_err();
        assert_eq!(e.category, Category::Cancelled);
    }
}

/// A migrator with a cancel token and its database's bookkeeping tables,
/// plus a second connection, like another process.
fn cancellable(dir: &Path) -> (Migrator, CancelToken, Conn, Connection) {
    let mut m = migrator(dir, Vec::new());
    let token = CancelToken::new();
    m.options.cancel = Some(token.clone());
    let c = open_rw(&m);
    let other = helper(&m);
    (m, token, c, other)
}

/// Neither the table nor the bookkeeping row of migration `1_t` exists.
fn assert_not_applied(m: &Migrator) {
    let h = helper(m);
    assert_eq!(
        query_i64(&h, "SELECT count(*) FROM sqlite_schema WHERE name = 't'"),
        0
    );
    assert_eq!(query_i64(&h, "SELECT count(*) FROM peng_migrations"), 0);
}

/// A cancel during COMMIT's busy wait (another connection still reading)
/// wins: the wait ends, the migration is rolled back and the error is
/// `cancelled`, instead of committing once the reader lets go.
#[test]
fn cancel_wins_over_a_commit_waiting_on_a_reader() {
    let dir = tempfile::tempdir().unwrap();
    let (m, token, mut c, reader) = cancellable(dir.path());
    reader
        .execute_batch("BEGIN; SELECT * FROM peng_migrations;")
        .unwrap();
    let t = std::thread::spawn(move || {
        std::thread::sleep(Duration::from_millis(350));
        token.cancel();
        std::thread::sleep(Duration::from_millis(550));
        reader.execute_batch("COMMIT").unwrap();
    });
    let start = std::time::Instant::now();
    let x = mig("1", "t", "CREATE TABLE t (x);", "DROP TABLE t;");
    let e = execute(&mut c, &x, Direction::Up, false).unwrap_err();
    let took = start.elapsed();
    t.join().unwrap();
    assert!(took < Duration::from_millis(850), "{took:?}");
    let e = super::settle(&m, e);
    assert_eq!(e.category, Category::Cancelled, "{e:?}");
    assert_eq!(e.fields.sqlite_code, None, "{e:?}");
    assert_eq!(e.fields.sqlite_message, None, "{e:?}");
    assert_not_applied(&m);
}

/// A cancel while `BEGIN IMMEDIATE` waits for another writer ends the wait
/// at once rather than after the whole busy timeout (5 s here).
#[test]
fn cancel_ends_a_wait_for_the_write_lock() {
    let dir = tempfile::tempdir().unwrap();
    let (m, token, mut c, writer) = cancellable(dir.path());
    writer.execute_batch("BEGIN IMMEDIATE").unwrap();
    let t = std::thread::spawn(move || {
        std::thread::sleep(Duration::from_millis(150));
        token.cancel();
    });
    let start = std::time::Instant::now();
    let x = mig("1", "t", "CREATE TABLE t (x);", "DROP TABLE t;");
    let e = execute(&mut c, &x, Direction::Up, false).unwrap_err();
    let took = start.elapsed();
    t.join().unwrap();
    assert!(took < Duration::from_millis(1000), "{took:?}");
    assert_eq!(super::settle(&m, e).category, Category::Cancelled);
    writer.execute_batch("ROLLBACK").unwrap();
    assert_not_applied(&m);
}

/// A cancel that fires after the body and bookkeeping ran but before
/// `COMMIT` rolls back, as Go's `Tx.Commit` does with a done context.
#[test]
fn cancel_before_commit_rolls_back() {
    let dir = tempfile::tempdir().unwrap();
    let (m, token, c, _) = cancellable(dir.path());
    let e = c
        .in_tx(|c| {
            conn::exec_script(c, b"CREATE TABLE t (x);").unwrap();
            store::insert(&c.db, "1", "t", 0, "").unwrap();
            token.cancel();
            Ok(())
        })
        .unwrap_err();
    assert_eq!(e.category, Category::Cancelled);
    assert_eq!(e.message, "commit: context canceled");
    assert!(c.db.is_autocommit());
    assert_not_applied(&m);
}

#[test]
fn exec_matches_the_go_driver() {
    let dir = tempfile::tempdir().unwrap();
    let m = migrator(dir.path(), Vec::new());
    let c = open_rw(&m);
    let run = |b: &[u8]| conn::exec_script(&c, b);
    // A cancellation seen between statements stops before the next one.
    let e = crate::ffi::exec_bytes(&c.db, b"CREATE TABLE q (x);", &|| true).unwrap_err();
    assert!(
        matches!(e, conn::ExecFailure::Sqlite { code: 9, .. }),
        "{e:?}"
    );
    assert_eq!(
        query_i64(&c.db, "SELECT count(*) FROM sqlite_schema WHERE name = 'q'"),
        0
    );
    // Trailing comments, whitespace and empty statements are fine.
    run(b"CREATE TABLE a (x);;\n  -- done\n/* c */ ; \n").unwrap();
    // Leading empty statements are skipped, not the end of the body.
    run(b" ; ;CREATE TABLE after_empty (x);").unwrap();
    assert_eq!(
        query_i64(
            &c.db,
            "SELECT count(*) FROM sqlite_schema WHERE name = 'after_empty'"
        ),
        1
    );
    // Rows are drained, so an error in a later row surfaces.
    let e = run(b"INSERT INTO a VALUES (1), (2); SELECT CASE WHEN x = 2 THEN abs(-9223372036854775807 - 1) END FROM a;")
        .unwrap_err();
    assert!(
        matches!(e, conn::ExecFailure::Sqlite { ref message, .. } if message == "integer overflow"),
        "{e:?}"
    );
    // The first error stops the body.
    assert!(
        run(b"INSERT INTO a VALUES (3); INSERT INTO nope VALUES (1); INSERT INTO a VALUES (4);")
            .is_err()
    );
    assert_eq!(
        query_i64(&c.db, "SELECT count(*) FROM a WHERE x IN (3, 4)"),
        1
    );
    // A NUL ends the text, as for a C string.
    run(b"INSERT INTO a VALUES (5);\0 garbage that does not parse").unwrap();
    // Bytes that are not UTF-8 reach SQLite unchanged.
    run(b"INSERT INTO a VALUES ('\xff\xfe');").unwrap();
    let n: Vec<u8> =
        c.db.query_row(
            "SELECT CAST(x AS BLOB) FROM a WHERE typeof(x) = 'text'",
            [],
            |r| r.get(0),
        )
        .unwrap();
    assert_eq!(n, b"\xff\xfe");
    // Parameters are not bound.
    let e = run(b"SELECT ?;").unwrap_err();
    assert_eq!(
        e,
        conn::ExecFailure::Driver("missing argument with index 1".to_owned())
    );
    let e = run(b"SELECT 1; SELECT :who;").unwrap_err();
    assert_eq!(
        e,
        conn::ExecFailure::Driver("missing named argument \"who\"".to_owned())
    );
    let e = conn::exec_error(Category::Sql, "exec up", e);
    assert_eq!(e.message, "exec up: missing named argument \"who\"");
    assert!(e.fields.sqlite_code.is_none());
}

#[test]
fn result_code_names_like_go() {
    // Every entry of Go's resultCodeNames (sqlite/errors.go), by name.
    let go = include_str!("../../../../sqlite/errors.go");
    let table = go
        .split_once("var resultCodeNames = map[int]string{")
        .and_then(|(_, rest)| rest.split_once("\n}"))
        .expect("resultCodeNames in sqlite/errors.go")
        .0;
    let mut n = 0;
    for line in table.lines().map(str::trim).filter(|l| !l.is_empty()) {
        let (code, name) = line.split_once(':').expect("code: name");
        let code: i32 = code.trim().parse().expect("code");
        let name = name.trim().trim_end_matches(',').trim_matches('"');
        assert_eq!(conn::result_code_name(code), name, "code {code}");
        n += 1;
    }
    assert!(n > 100, "only {n} codes parsed");
    assert_eq!(conn::result_code_name(2067), "SQLITE_CONSTRAINT_UNIQUE");
    assert_eq!(conn::result_code_name(5), "SQLITE_BUSY");
    assert_eq!(conn::result_code_name(9226), "SQLITE_IOERR_CODEC");
    assert_eq!(
        conn::result_code_name(19 | (99 << 8)),
        "SQLITE_CONSTRAINT(25363)"
    );
    assert_eq!(conn::result_code_name(99), "SQLITE(99)");
}

#[test]
fn read_only_open_of_missing_file_is_none() {
    // Status and Drift ("read-only operations") open without create: a
    // missing file is `None` and neither it nor its directory is created.
    let dir = tempfile::tempdir().unwrap();
    let m = migrator(dir.path(), Vec::new());
    assert!(conn::open(&m, false).unwrap().is_none());
    assert!(!m.db.path.exists());
    assert!(!m.db.path.parent().unwrap().exists());
    // A file that disappears between the check and the open is not
    // created either: the flags have no SQLITE_OPEN_CREATE.
    drop(open_rw(&m));
    std::fs::remove_file(&m.db.path).unwrap();
    let flags = OpenFlags::SQLITE_OPEN_READ_WRITE;
    assert!(Connection::open_with_flags(&m.db.path, flags).is_err());
    assert!(!m.db.path.exists());
}

#[test]
fn status_open_is_read_write() {
    // Like Go's mode=rw: the connection can write (a DSN pragma such as
    // journal_mode may need to), though Status and Drift never do.
    let dir = tempfile::tempdir().unwrap();
    let m = migrator(dir.path(), Vec::new());
    drop(open_rw(&m));
    let c = conn::open(&m, false).unwrap().unwrap();
    c.db.execute_batch("PRAGMA journal_mode = wal").unwrap();
    assert_eq!(
        c.db.query_row("PRAGMA journal_mode", [], |r| r.get::<_, String>(0))
            .unwrap(),
        "wal"
    );
}

/// Go's TestUp_ForeignKeysOffWithoutRowidParentNameCase: SQLite resolves
/// REFERENCES names case-insensitively, so a valid row in a WITHOUT ROWID
/// child of "REFERENCES P" with table p is not a violation.
#[test]
fn fk_off_without_rowid_parent_name_case() {
    let dir = tempfile::tempdir().unwrap();
    let m = migrator(dir.path(), Vec::new());
    let mut c = open_rw(&m);
    let schema = mig(
        "1",
        "schema",
        "CREATE TABLE p (a INTEGER PRIMARY KEY);
CREATE TABLE w (k TEXT PRIMARY KEY, x REFERENCES P (a)) WITHOUT ROWID;
INSERT INTO p VALUES (1);",
        "SELECT 1;",
    );
    execute(&mut c, &schema, Direction::Up, false).unwrap();
    // A pre-existing orphan makes foreign_key_check report w, which sends
    // the check down the WITHOUT ROWID re-derivation.
    insert_orphans(&helper(&m), &["INSERT INTO w VALUES ('orphan', 99)"]);
    let valid = mig(
        "2",
        "valid_row",
        "INSERT INTO w VALUES ('ok', 1);",
        "SELECT 1;",
    );
    execute(&mut c, &valid, Direction::Up, true).unwrap();
    assert_eq!(query_i64(&c.db, "SELECT count(*) FROM w"), 2);
    assert_eq!(fk_on(&c), 1);
}

/// Go's TestUp_ForeignKeysOffWithoutRowidMissingParentImplicitKey: a WITHOUT
/// ROWID child whose FK names a missing parent without columns has every
/// non-NULL row as a violation (contract 5.7), not an error about the
/// parent's primary key.
#[test]
fn fk_off_without_rowid_missing_parent_implicit_key() {
    let dir = tempfile::tempdir().unwrap();
    let m = migrator(dir.path(), Vec::new());
    let mut c = open_rw(&m);
    let schema = mig(
        "1",
        "schema",
        "CREATE TABLE w2 (k TEXT PRIMARY KEY, x REFERENCES gone) WITHOUT ROWID;",
        "SELECT 1;",
    );
    execute(&mut c, &schema, Direction::Up, false).unwrap();
    let orphan = mig(
        "2",
        "orphan",
        "INSERT INTO w2 VALUES ('a', 5);",
        "SELECT 1;",
    );
    let e = execute(&mut c, &orphan, Direction::Up, true).unwrap_err();
    assert_eq!(e.category, Category::FkViolation, "{}", e.message);
    assert!(
        e.message
            .contains("left new foreign key violation(s): w2(x) = (5) → gone"),
        "{}",
        e.message
    );
    assert_eq!(query_i64(&c.db, "SELECT count(*) FROM w2"), 0);
    assert_eq!(fk_on(&c), 1);
}

/// The embedded ignore list is `rs/sqlite-options.allow`'s, and the SQLite
/// this workspace builds (with `rs/.cargo/config.toml`'s flags) has exactly
/// the required compile options.
#[test]
fn compile_options_match_the_allow_file() {
    let allow = std::fs::read_to_string(
        Path::new(env!("CARGO_MANIFEST_DIR")).join("../sqlite-options.allow"),
    )
    .unwrap();
    let mut ignored = std::collections::BTreeSet::new();
    for line in allow.lines() {
        let line = line.split('#').next().unwrap_or_default().trim();
        if line.is_empty() {
            continue;
        }
        let words: Vec<&str> = line.split_whitespace().collect();
        // Only `ignore NAME` exists today; another kind of entry needs a
        // change to the check, so it fails here first.
        assert!(
            words.len() == 2 && words[0] == "ignore",
            "unknown entry {line:?}"
        );
        ignored.insert(words[1]);
    }
    let embedded: std::collections::BTreeSet<&str> =
        conn::IGNORED_COMPILE_OPTIONS.iter().copied().collect();
    assert_eq!(embedded, ignored);
    assert_eq!(
        conn::IGNORED_COMPILE_OPTIONS.len(),
        embedded.len(),
        "duplicate"
    );

    let linked = conn::linked_compile_options().unwrap();
    assert_eq!(conn::compile_options_mismatch(&linked), None, "{linked:?}");
    conn::check_sqlite_build().unwrap();
}

/// A build with other flags names what is missing and what is unexpected;
/// ignored entries (any value) do not count.
#[test]
fn compile_options_mismatch_names_the_differences() {
    let mut opts: Vec<String> = conn::REQUIRED_COMPILE_OPTIONS
        .iter()
        .filter(|o| !matches!(**o, "ENABLE_MATH_FUNCTIONS" | "ENABLE_GEOPOLY"))
        .map(|o| (*o).to_owned())
        .collect();
    opts.extend(
        [
            "DEFAULT_FOREIGN_KEYS",
            "COMPILER=gcc-14",
            "MUTEX_W32",
            "ENABLE_LOAD_EXTENSION",
        ]
        .map(str::to_owned),
    );
    assert_eq!(
        conn::compile_options_mismatch(&opts).unwrap(),
        "peng/sqlite: SQLite was built with different compile options than peng requires (missing ENABLE_GEOPOLY ENABLE_MATH_FUNCTIONS, unexpected DEFAULT_FOREIGN_KEYS ENABLE_LOAD_EXTENSION); set LIBSQLITE3_FLAGS as described in docs/rust-engine.md"
    );
    let only_missing: Vec<String> = conn::REQUIRED_COMPILE_OPTIONS[1..]
        .iter()
        .map(|o| (*o).to_owned())
        .collect();
    assert!(
        conn::compile_options_mismatch(&only_missing)
            .unwrap()
            .contains(&format!(
                "(missing {}); set",
                conn::REQUIRED_COMPILE_OPTIONS[0]
            ))
    );
    let mut changed_value: Vec<String> = conn::REQUIRED_COMPILE_OPTIONS
        .iter()
        .map(|o| (*o).to_owned())
        .collect();
    changed_value.retain(|o| o != "MAX_ATTACHED=10");
    changed_value.push("MAX_ATTACHED=125".to_owned());
    assert!(
        conn::compile_options_mismatch(&changed_value)
            .unwrap()
            .contains("(missing MAX_ATTACHED=10, unexpected MAX_ATTACHED=125)")
    );
}

// The foreign-key restore detaches the connection from cancellation, so a
// cancel cannot interrupt it, and attaches it again afterwards.
#[test]
fn detach_cancel_unregisters_the_connection() {
    let dir = tempfile::tempdir().unwrap();
    let mut m = migrator(dir.path(), Vec::new());
    let token = CancelToken::new();
    m.options.cancel = Some(token.clone());
    let registered = |t: &CancelToken| t.inner.interrupts.lock().unwrap().len();
    let mut c = conn::open(&m, true).unwrap().unwrap();
    assert_eq!(registered(&token), 1);
    c.detach_cancel();
    assert_eq!(registered(&token), 0);
    c.attach_cancel();
    assert_eq!(registered(&token), 1);
    drop(c);
    assert_eq!(registered(&token), 0);
}

// Contract 5.9: the engine opens the path Go opens, byte for byte. A file
// system that takes the name (Linux) gets the same bytes; one that does not
// (APFS) refuses it. The engine never opens a lossily renamed path.
#[test]
fn a_path_that_is_not_utf8_is_opened_by_its_bytes() {
    let dir = tempfile::tempdir().unwrap();
    let dsn = format!("file:{}/caf%e9/app.db", dir.path().display());
    let m = Migrator::new(&dsn, VecSource(Vec::new()), Options::default()).unwrap();
    assert!(
        m.normalized_dsn().contains("caf\u{fffd}/app.db"),
        "{}",
        m.normalized_dsn()
    );
    let up = m.up();
    let names: Vec<Vec<u8>> = std::fs::read_dir(dir.path())
        .unwrap()
        .map(|e| e.unwrap().file_name().into_encoded_bytes())
        .collect();
    if cfg!(windows) {
        // Windows paths are UTF-16: Go and Rust both write U+FFFD for the
        // byte, so both open the same file.
        assert!(up.error.is_none(), "{:?}", up.error);
        assert!(
            dir.path().join("caf\u{fffd}").join("app.db").exists(),
            "{names:?}"
        );
        return;
    }
    assert!(
        !names
            .iter()
            .any(|n| n.starts_with("caf\u{fffd}".as_bytes())),
        "lossy path created: {names:?}"
    );
    // Whether this file system takes a name that is not UTF-8.
    let probe = tempfile::tempdir().unwrap();
    let takes_bytes =
        std::fs::create_dir(probe.path().join(peng_core::path_from_go_bytes(b"x\xe9"))).is_ok();
    if takes_bytes {
        assert!(up.error.is_none(), "{:?}", up.error);
        assert!(names.iter().any(|n| n == b"caf\xe9"), "{names:?}");
        assert!(
            dir.path()
                .join(peng_core::path_from_go_bytes(b"caf\xe9/app.db"))
                .exists()
        );
    } else {
        assert!(up.error.is_some());
    }
}

/// An owned copy of a [`crate::Progress`] event, durations dropped.
#[derive(Debug, PartialEq, Eq)]
enum Seen {
    LockWait(Option<Duration>),
    LockAcquired,
    Started(String, String),
    Applied(String, String),
}

fn observe(m: &Migrator) -> (crate::UpOutcome, Vec<Seen>) {
    let mut seen = Vec::new();
    let out = m.up_with_progress(&mut |p| {
        seen.push(match p {
            crate::Progress::LockWait { timeout } => Seen::LockWait(timeout),
            crate::Progress::LockAcquired => Seen::LockAcquired,
            crate::Progress::MigrationStarted { version, name } => {
                Seen::Started(version.to_owned(), name.to_owned())
            }
            crate::Progress::MigrationApplied { version, name, .. } => {
                Seen::Applied(version.to_owned(), name.to_owned())
            }
        });
    });
    (out, seen)
}

// Issue #11: the observer sees the lock wait, the lock, then each
// migration started and applied, in order; a failing migration is
// started but never applied; the outcome is the one `up` returns.
#[test]
fn up_with_progress_reports_each_step_in_order() {
    let dir = tempfile::tempdir().unwrap();
    let mut m = migrator(
        dir.path(),
        vec![
            mig("1", "a", "CREATE TABLE a(x);", "DROP TABLE a;"),
            mig("2", "b", "CREATE TABLE b(x);", "DROP TABLE b;"),
        ],
    );
    m.options.lock_timeout = Some(Duration::from_millis(1500));
    let (out, seen) = observe(&m);
    assert!(out.error.is_none(), "{:?}", out.error);
    assert_eq!(out.applied.len(), 2);
    assert_eq!(
        seen,
        [
            Seen::LockWait(Some(Duration::from_millis(1500))),
            Seen::LockAcquired,
            Seen::Started("1".into(), "a".into()),
            Seen::Applied("1".into(), "a".into()),
            Seen::Started("2".into(), "b".into()),
            Seen::Applied("2".into(), "b".into()),
        ]
    );

    let dir = tempfile::tempdir().unwrap();
    let m = migrator(
        dir.path(),
        vec![
            mig("1", "a", "CREATE TABLE a(x);", "DROP TABLE a;"),
            mig("2", "b", "CREATE TABLE a(x);", "SELECT 1;"),
        ],
    );
    let (out, seen) = observe(&m);
    assert_eq!(out.error.as_ref().map(|e| e.category), Some(Category::Sql));
    assert_eq!(out.applied.len(), 1);
    assert_eq!(
        seen,
        [
            Seen::LockWait(None),
            Seen::LockAcquired,
            Seen::Started("1".into(), "a".into()),
            Seen::Applied("1".into(), "a".into()),
            Seen::Started("2".into(), "b".into()),
        ]
    );
    // Without an observer the outcome is the same.
    let dir = tempfile::tempdir().unwrap();
    let m = migrator(dir.path(), vec![mig("1", "a", "CREATE TABLE a(x);", "")]);
    let (with, _) = observe(&m);
    let dir = tempfile::tempdir().unwrap();
    let m = migrator(dir.path(), vec![mig("1", "a", "CREATE TABLE a(x);", "")]);
    assert_eq!(m.up(), with);
}

const STRICT_REBUILD: &str = "-- peng:foreign_keys off-strict
CREATE TABLE notes_new (author_id INTEGER REFERENCES authors (id), body TEXT NOT NULL, pinned INTEGER NOT NULL DEFAULT 0);
INSERT INTO notes_new (author_id, body) SELECT author_id, body FROM notes;
DROP TABLE notes;
ALTER TABLE notes_new RENAME TO notes;
";

/// Applies `ORPHAN_SCHEMA` as migration 1, then plants `orphans` outside
/// peng, then runs `up` with migration 2 (`up2`).
fn strict_up(orphans: &[&str], up2: &str) -> (tempfile::TempDir, UpOutcomeAndDb) {
    let dir = tempfile::tempdir().unwrap();
    let one = mig("1", "schema", ORPHAN_SCHEMA, "SELECT 1;");
    let m = migrator(dir.path(), vec![one.clone()]);
    assert!(m.up().error.is_none());
    insert_orphans(&helper(&m), orphans);
    let m = migrator(dir.path(), vec![one, mig("2", "b", up2, "SELECT 1;")]);
    let out = m.up();
    let h = helper(&m);
    (dir, (out, h))
}

type UpOutcomeAndDb = (crate::UpOutcome, Connection);

/// Contract 5.7: past MAX_REPORTED violations, the off-strict message and
/// `more` count the rest.
#[test]
fn fk_off_strict_counts_violations_past_the_reported_ones() {
    let orphans: Vec<String> = (701..708)
        .map(|i| format!("INSERT INTO notes (author_id, body) VALUES ({i}, 'o{i}')"))
        .collect();
    let orphans: Vec<&str> = orphans.iter().map(String::as_str).collect();
    let (_d, (out, _h)) = strict_up(&orphans, STRICT_REBUILD);
    let e = out.error.expect("off-strict must fail");
    assert_eq!(e.category, Category::FkViolation, "{e:?}");
    assert_eq!(e.fields.violations.len(), 5, "{e:?}");
    assert_eq!(e.fields.more, Some(2));
    assert!(
        e.message
            .ends_with("; and 2 more; the migration was rolled back"),
        "{}",
        e.message
    );
}

/// Contract 5.7: `off-strict` fails on an orphan that was already there.
#[test]
fn fk_off_strict_rejects_preexisting_orphan() {
    let (_d, (out, h)) = strict_up(
        &["INSERT INTO notes (author_id, body) VALUES (777, 'orphan')"],
        STRICT_REBUILD,
    );
    let e = out.error.expect("off-strict must fail");
    assert_eq!(e.category, Category::FkViolation, "{e:?}");
    assert_eq!(
        e.message,
        "apply 2_b: m/2_b.up.sql ran with foreign keys off-strict and left foreign key violation(s): notes(author_id) = (777) → authors (existing rows: 1, new rows: 0); the migration was rolled back"
    );
    assert_eq!(e.fields.file.as_deref(), Some("m/2_b.up.sql"));
    assert_eq!(e.fields.more, Some(0));
    assert_eq!(e.fields.violations.len(), 1);
    assert_eq!(e.fields.violations[0].new_rows, 0);
    assert_eq!(e.fields.violations[0].existing_rows, Some(1));
    assert_eq!(
        query_i64(
            &h,
            "SELECT count(*) FROM pragma_table_info('notes') WHERE name = 'pinned'"
        ),
        0
    );
    assert_eq!(
        query_i64(
            &h,
            "SELECT count(*) FROM peng_migrations WHERE version = '2'"
        ),
        0
    );
}

/// The same rebuild under plain `off` passes, and its report shape has no
/// `existing_rows`.
#[test]
fn fk_off_plain_has_no_existing_rows() {
    let plain = STRICT_REBUILD.replace("off-strict", "off");
    let (_d, (out, _h)) = strict_up(
        &["INSERT INTO notes (author_id, body) VALUES (777, 'orphan')"],
        &plain,
    );
    assert!(out.error.is_none(), "{:?}", out.error);
    let (_d, (out, _h)) = strict_up(
        &["INSERT INTO notes (author_id, body) VALUES (777, 'orphan')"],
        "-- peng:foreign_keys off\nINSERT INTO notes (author_id, body) VALUES (888, 'new');",
    );
    let e = out.error.unwrap();
    assert_eq!(e.fields.violations[0].existing_rows, None);
}

#[test]
fn fk_off_strict_counts_existing_and_new() {
    let (_d, (out, _h)) = strict_up(
        &["INSERT INTO notes (author_id, body) VALUES (777, 'orphan')"],
        "-- PENG:FOREIGN_KEYS OFF-STRICT\nINSERT INTO notes (author_id, body) VALUES (777, 'again'), (888, 'new');",
    );
    let e = out.error.unwrap();
    assert!(
        e.message.ends_with("left foreign key violation(s): notes(author_id) = (777) → authors (existing rows: 1, new rows: 1); notes(author_id) = (888) → authors (existing rows: 0, new rows: 1); the migration was rolled back"),
        "{}",
        e.message
    );
    let got: Vec<(u32, Option<u32>)> = e
        .fields
        .violations
        .iter()
        .map(|v| (v.new_rows, v.existing_rows))
        .collect();
    assert_eq!(got, [(1, Some(1)), (1, Some(0))]);
}

#[test]
fn fk_off_strict_clean_database_passes() {
    let (_d, (out, h)) = strict_up(&[], STRICT_REBUILD);
    assert!(out.error.is_none(), "{:?}", out.error);
    assert_eq!(
        query_i64(
            &h,
            "SELECT count(*) FROM pragma_table_info('notes') WHERE name = 'pinned'"
        ),
        1
    );
}

#[test]
fn fk_off_strict_fixing_the_orphan_passes() {
    let (_d, (out, h)) = strict_up(
        &["INSERT INTO notes (author_id, body) VALUES (777, 'orphan')"],
        "-- peng:foreign_keys off-strict\nDELETE FROM notes WHERE author_id = 777;",
    );
    assert!(out.error.is_none(), "{:?}", out.error);
    assert_eq!(
        query_i64(&h, "SELECT count(*) FROM pragma_foreign_key_check"),
        0
    );
}
