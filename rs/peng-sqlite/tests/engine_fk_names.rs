//! FK-off snapshots of child tables whose names trip a naive lookup
//! (contract 5.7): a column named `rowid`, `_rowid_` or `oid`, and table
//! and column names that are not valid UTF-8. The Go engine's
//! `sqlite/fk_rowid_test.go` pins the same outcomes.

use std::path::{Path, PathBuf};

use peng_sqlite::{Category, DirSource, Migrator, Options};

const OFF: &[u8] = b"-- peng:foreign_keys off\n";

struct Env {
    _tmp: tempfile::TempDir,
    db: PathBuf,
    dir: PathBuf,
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

    fn write(&self, version: &str, name: &str, up: &[u8]) {
        std::fs::create_dir_all(&self.dir).unwrap();
        std::fs::write(self.dir.join(format!("{version}_{name}.up.sql")), up).unwrap();
        std::fs::write(
            self.dir.join(format!("{version}_{name}.down.sql")),
            "SELECT 1;\n",
        )
        .unwrap();
    }

    fn m(&self) -> Migrator {
        Migrator::new(
            &format!("sqlite:{}", self.db.display()),
            DirSource(self.dir.clone()),
            Options::default(),
        )
        .unwrap()
    }

    /// Runs `sql` with foreign keys off, out of band.
    fn orphans(&self, sql: &str) {
        let db = rusqlite::Connection::open(&self.db).unwrap();
        db.execute_batch(&format!(
            "PRAGMA foreign_keys = OFF;\n{sql}\nPRAGMA foreign_keys = ON;"
        ))
        .unwrap();
    }

    fn count(&self, sql: &str) -> i64 {
        rusqlite::Connection::open(&self.db)
            .unwrap()
            .query_row(sql, [], |r| r.get(0))
            .unwrap()
    }
}

/// `canonicalize` without Windows' verbatim prefix, as `engine_flow.rs`.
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

fn off(body: &[u8]) -> Vec<u8> {
    [OFF, body].concat()
}

// A declared column hides the rowid alias of the same name (in any case):
// the snapshot selects the row by a name the table leaves free.
#[test]
fn engine_fk_child_declares_rowid_column() {
    for cols in ["rowid TEXT", "RowId TEXT, _ROWID_ TEXT", "oid TEXT"] {
        let e = Env::new();
        e.write(
            "1",
            "schema",
            format!(
                "CREATE TABLE par (id INTEGER PRIMARY KEY);\n\
                 CREATE TABLE c ({cols}, p REFERENCES par (id));\n\
                 INSERT INTO par (id) VALUES (1);\n\
                 INSERT INTO c (p) VALUES (1);\n"
            )
            .as_bytes(),
        );
        assert!(e.m().up().error.is_none(), "{cols}");
        e.orphans("INSERT INTO c (p) VALUES (777);");

        e.write("2", "marker", &off(b"CREATE TABLE marker (id INTEGER);\n"));
        let out = e.m().up();
        assert!(out.error.is_none(), "{cols}: {:?}", out.error);

        e.write(
            "3",
            "new_orphan",
            &off(b"INSERT INTO c (p) VALUES (888);\n"),
        );
        let err = e.m().up().error.unwrap();
        assert_eq!(err.category, Category::FkViolation, "{cols}: {err:?}");
        let v = &err.fields.violations;
        assert_eq!(v.len(), 1, "{cols}");
        assert_eq!(
            (
                v[0].table.as_str(),
                v[0].columns.as_str(),
                v[0].values.as_str()
            ),
            ("c", "p", "(888)"),
            "{cols}"
        );
    }
}

// With rowid, _rowid_ and oid all declared, no name selects the rowid: a
// clear `sql` error, and the migration is rolled back.
#[test]
fn engine_fk_child_declares_all_rowid_names() {
    let e = Env::new();
    e.write(
        "1",
        "schema",
        b"CREATE TABLE par (id INTEGER PRIMARY KEY);\n\
          CREATE TABLE c (rowid TEXT, _rowid_ TEXT, OID TEXT, p REFERENCES par (id));\n",
    );
    assert!(e.m().up().error.is_none());
    e.orphans("INSERT INTO c (p) VALUES (777);");

    e.write("2", "marker", &off(b"CREATE TABLE marker (id INTEGER);\n"));
    let err = e.m().up().error.unwrap();
    assert_eq!(err.category, Category::Sql);
    assert_eq!(
        err.message,
        "apply 2_marker: foreign key check before migration: read c rowid 1: \
         the table declares columns named rowid, _rowid_ and oid, so its rowid cannot be selected"
    );
    assert_eq!(
        e.count("SELECT count(*) FROM sqlite_schema WHERE name = 'marker'"),
        0
    );
}

// Names are bytes (contract 5.5, 5.7): a table, parent and column named
// with bytes that are not UTF-8 are looked up as they are, for rowid and
// WITHOUT ROWID children; only the report replaces the bytes.
#[test]
fn engine_fk_non_utf8_identifiers() {
    let e = Env::new();
    // The triggers let this test insert orphans with UTF-8 SQL text.
    e.write(
        "1",
        "schema",
        b"CREATE TABLE \"par\xff\" (\"id\xfe\" INTEGER PRIMARY KEY);\n\
          CREATE TABLE \"c\xff\" (\"p\xff\" REFERENCES \"par\xff\" (\"id\xfe\"));\n\
          CREATE TABLE \"w\xff\" (\"p\xff\" INTEGER NOT NULL REFERENCES \"par\xff\", PRIMARY KEY (\"p\xff\")) WITHOUT ROWID;\n\
          INSERT INTO \"par\xff\" VALUES (1);\n\
          CREATE TABLE ins (v);\n\
          CREATE TRIGGER ins_c AFTER INSERT ON ins BEGIN\n\
            INSERT INTO \"c\xff\" VALUES (new.v);\n\
            INSERT INTO \"w\xff\" VALUES (new.v);\n\
          END;\n",
    );
    let out = e.m().up();
    assert!(out.error.is_none(), "{:?}", out.error);
    e.orphans("INSERT INTO ins VALUES (777);");

    e.write("2", "marker", &off(b"CREATE TABLE marker (id INTEGER);\n"));
    let out = e.m().up();
    assert!(out.error.is_none(), "{:?}", out.error);

    e.write("3", "new_orphans", &off(b"INSERT INTO ins VALUES (888);\n"));
    let err = e.m().up().error.unwrap();
    assert_eq!(err.category, Category::FkViolation, "{err:?}");
    let got: Vec<_> = err
        .fields
        .violations
        .iter()
        .map(|v| {
            (
                v.table.as_str(),
                v.columns.as_str(),
                v.values.as_str(),
                v.parent.as_str(),
            )
        })
        .collect();
    assert_eq!(
        got,
        [
            ("c\u{FFFD}", "p\u{FFFD}", "(888)", "par\u{FFFD}"),
            ("w\u{FFFD}", "p\u{FFFD}", "(888)", "par\u{FFFD}"),
        ]
    );
    assert!(
        err.message.contains(
            "new foreign key violation(s): c\u{FFFD}(p\u{FFFD}) = (888) → par\u{FFFD}; \
             w\u{FFFD}(p\u{FFFD}) = (888) → par\u{FFFD}; the migration was rolled back"
        ),
        "{}",
        err.message
    );
}

// PRAGMA foreign_key_check reports main tables only, so their foreign and
// primary keys are read from main too: a TEMP table of the same name that
// an FK-off migration creates does not take their place (contract 5.7).
// sqlite/fk_temp_shadow_test.go pins the same outcomes.
#[test]
fn engine_fk_temp_table_does_not_shadow_main() {
    for (schema, orphan, temp, new_orphan, table, parent) in [
        (
            "CREATE TABLE par (id INTEGER PRIMARY KEY);\nCREATE TABLE c (p REFERENCES par (id));\n",
            "INSERT INTO c (p) VALUES (777);",
            "CREATE TEMP TABLE IF NOT EXISTS c (z);\n",
            "INSERT INTO main.c (p) VALUES (888);\n",
            "c",
            "par",
        ),
        (
            "CREATE TABLE pp (id INTEGER PRIMARY KEY);\n\
             CREATE TABLE w (k INTEGER PRIMARY KEY, p REFERENCES pp) WITHOUT ROWID;\n",
            "INSERT INTO w (k, p) VALUES (1, 777);",
            "CREATE TEMP TABLE IF NOT EXISTS pp (z TEXT PRIMARY KEY);\n",
            "INSERT INTO main.w (k, p) VALUES (2, 888);\n",
            "w",
            "pp",
        ),
    ] {
        let e = Env::new();
        e.write("1", "schema", schema.as_bytes());
        assert!(e.m().up().error.is_none(), "{table}");
        e.orphans(orphan);

        e.write(
            "2",
            "temp",
            &off(format!("{temp}CREATE TABLE marker (id INTEGER);\n").as_bytes()),
        );
        let out = e.m().up();
        assert!(out.error.is_none(), "{table}: {:?}", out.error);

        e.write(
            "3",
            "new_orphan",
            &off(format!("{temp}{new_orphan}").as_bytes()),
        );
        let err = e.m().up().error.unwrap();
        assert_eq!(err.category, Category::FkViolation, "{table}: {err:?}");
        let v = &err.fields.violations;
        assert_eq!(v.len(), 1, "{table}: {err:?}");
        assert_eq!(
            (
                v[0].table.as_str(),
                v[0].parent.as_str(),
                v[0].values.as_str()
            ),
            (table, parent, "(888)"),
            "{err:?}"
        );
    }
}
