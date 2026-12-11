//! The Go engine and this engine on the same database file, in both
//! orders (plan 5.3). The Go side is a small program built from this
//! repository's `sqlite` package (the reference engine) in a temporary
//! module; it needs the `go` tool and the module cache. It prints one line
//! per item, in the same shape as [`rust_status`] and friends below.

use std::path::{Path, PathBuf};
use std::process::Command;
use std::sync::OnceLock;

use peng_sqlite::{DirSource, Migrator, Options};

const GO_MAIN: &str = r#"package main

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/2kims/peng"
	"github.com/2kims/peng/sqlite"
)

func main() {
	op, dsn, dir := os.Args[1], os.Args[2], os.Args[3]
	p, err := sqlite.NewProvider(peng.Config{Dialect: peng.DialectSQLite, MigrationsDir: dir}, dsn)
	check(err)
	defer p.Close()
	ctx := context.Background()
	switch op {
	case "up":
		applied, err := p.Up(ctx)
		check(err)
		for _, m := range applied {
			fmt.Println(m.Version)
		}
	case "down":
		r, err := p.Down(ctx)
		check(err)
		if r != nil {
			fmt.Println(r.Version)
		}
	case "status":
		st, err := p.Status(ctx)
		check(err)
		for _, s := range st {
			at := "-"
			if s.Applied {
				at = s.AppliedAt.UTC().Format(time.RFC3339Nano)
			}
			fmt.Printf("%s %s %t %t %t [%s] [%s] %s\n", s.Migration.Version, s.Migration.Name, s.Applied,
				s.ChecksumChanged, s.OutOfOrder, s.AppliedChecksum, s.CurrentChecksum, at)
		}
	case "drift":
		d, err := p.Drift(ctx)
		check(err)
		for _, i := range d.Issues {
			fmt.Printf("%v %s %s %s\n", i.Kind, i.Version, i.Name, i.Detail)
		}
	}
}

func check(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
"#;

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

fn repo_root() -> PathBuf {
    real_path(&Path::new(env!("CARGO_MANIFEST_DIR")).join("../.."))
}

/// Builds the Go driver once per test binary.
fn go_engine() -> &'static Path {
    static BIN: OnceLock<PathBuf> = OnceLock::new();
    BIN.get_or_init(|| {
        let root = repo_root();
        let dir = std::env::temp_dir().join(format!("peng-rb-goengine-{}", std::process::id()));
        std::fs::create_dir_all(&dir).unwrap();
        std::fs::write(dir.join("main.go"), GO_MAIN).unwrap();
        std::fs::write(
            dir.join("go.mod"),
            format!(
                "module pengrbinterop\n\ngo 1.26\n\nrequire github.com/2kims/peng v0.0.0\n\nreplace github.com/2kims/peng => {}\n",
                root.display()
            ),
        )
        .unwrap();
        std::fs::copy(root.join("go.sum"), dir.join("go.sum")).unwrap();
        let bin = dir.join("goengine");
        let out = Command::new("go")
            .args(["build", "-o"])
            .arg(&bin)
            .arg(".")
            .current_dir(&dir)
            .env("GOWORK", "off")
            .env("GOFLAGS", "-mod=mod")
            .env("GOPROXY", "off")
            .output()
            .expect("the go tool is needed for the interop tests");
        assert!(
            out.status.success(),
            "go build: {}",
            String::from_utf8_lossy(&out.stderr)
        );
        bin
    })
}

/// Runs the Go engine and returns its lines; panics on a Go error.
fn go(op: &str, db: &Path, dir: &Path) -> Vec<String> {
    go_dsn(op, &format!("sqlite:{}", db.display()), dir).unwrap_or_else(|e| panic!("go {op}: {e}"))
}

/// Runs the Go engine with a full DSN: its lines, or its error text.
fn go_dsn(op: &str, dsn: &str, dir: &Path) -> Result<Vec<String>, String> {
    let out = Command::new(go_engine())
        .arg(op)
        .arg(dsn)
        .arg(dir)
        .output()
        .unwrap();
    if !out.status.success() {
        return Err(String::from_utf8_lossy(&out.stderr).into_owned());
    }
    Ok(String::from_utf8(out.stdout)
        .unwrap()
        .lines()
        .map(str::to_owned)
        .collect())
}

fn rust(db: &Path, dir: &Path) -> Migrator {
    Migrator::new(
        &format!("sqlite:{}", db.display()),
        DirSource(dir.to_path_buf()),
        Options::default(),
    )
    .unwrap()
}

fn rust_up(db: &Path, dir: &Path) -> Vec<String> {
    let out = rust(db, dir).up();
    assert!(out.error.is_none(), "rust up: {:?}", out.error);
    out.applied.into_iter().map(|m| m.version).collect()
}

fn rust_down(db: &Path, dir: &Path) -> Vec<String> {
    let out = rust(db, dir).down();
    assert!(out.error.is_none(), "rust down: {:?}", out.error);
    out.reverted.into_iter().map(|m| m.version).collect()
}

/// Rust status in the Go program's line format.
fn rust_status(db: &Path, dir: &Path) -> Vec<String> {
    rust_status_dsn(&format!("sqlite:{}", db.display()), dir).unwrap()
}

fn rust_dsn(dsn: &str, dir: &Path) -> Migrator {
    Migrator::new(dsn, DirSource(dir.to_path_buf()), Options::default()).unwrap()
}

/// Rust status with a full DSN, in the Go program's line format.
fn rust_status_dsn(dsn: &str, dir: &Path) -> Result<Vec<String>, peng_sqlite::Error> {
    Ok(rust_dsn(dsn, dir)
        .status()?
        .into_iter()
        .map(|s| {
            format!(
                "{} {} {} {} {} [{}] [{}] {}",
                s.version,
                s.name,
                s.applied,
                s.checksum_changed,
                s.out_of_order,
                s.applied_checksum,
                s.current_checksum,
                s.applied_at.as_deref().unwrap_or("-")
            )
        })
        .collect())
}

fn rust_drift(db: &Path, dir: &Path) -> Vec<String> {
    rust_drift_dsn(&format!("sqlite:{}", db.display()), dir).unwrap()
}

fn rust_drift_dsn(dsn: &str, dir: &Path) -> Result<Vec<String>, peng_sqlite::Error> {
    Ok(rust_dsn(dsn, dir)
        .drift()?
        .issues
        .into_iter()
        .map(|i| format!("{} {} {} {}", i.kind.as_str(), i.version, i.name, i.detail))
        .collect())
}

fn write_migration(dir: &Path, version: &str, name: &str, up: &str, down: &str) {
    std::fs::create_dir_all(dir).unwrap();
    std::fs::write(dir.join(format!("{version}_{name}.up.sql")), up).unwrap();
    std::fs::write(dir.join(format!("{version}_{name}.down.sql")), down).unwrap();
}

/// The first `upto` of four migrations; 3 is an FK-off table rebuild.
fn write_all(dir: &Path, upto: usize) {
    let all = [
        (
            "1",
            "authors",
            "CREATE TABLE authors (id INTEGER PRIMARY KEY, name TEXT NOT NULL);\nINSERT INTO authors VALUES (1, 'ann');\n",
            "DROP TABLE authors;\n",
        ),
        (
            "2",
            "books",
            "CREATE TABLE books (id INTEGER PRIMARY KEY, author_id INTEGER NOT NULL REFERENCES authors (id) ON DELETE CASCADE);\nINSERT INTO books VALUES (10, 1);\n",
            "DROP TABLE books;\n",
        ),
        (
            "3",
            "rebuild_authors",
            "-- peng:foreign_keys off\nCREATE TABLE authors_new (id INTEGER PRIMARY KEY, name TEXT NOT NULL, bio TEXT);\nINSERT INTO authors_new (id, name) SELECT id, name FROM authors;\nDROP TABLE authors;\nALTER TABLE authors_new RENAME TO authors;\n",
            "-- peng:foreign_keys off\nCREATE TABLE authors_old (id INTEGER PRIMARY KEY, name TEXT NOT NULL);\nINSERT INTO authors_old (id, name) SELECT id, name FROM authors;\nDROP TABLE authors;\nALTER TABLE authors_old RENAME TO authors;\n",
        ),
        (
            "4",
            "tags",
            "CREATE TABLE tags (book_id INTEGER REFERENCES books (id), tag TEXT);\n",
            "DROP TABLE tags;\n",
        ),
    ];
    for (v, n, up, down) in all.iter().take(upto) {
        write_migration(dir, v, n, up, down);
    }
}

fn books(db: &Path) -> i64 {
    rusqlite::Connection::open(db)
        .unwrap()
        .query_row("SELECT count(*) FROM books", [], |r| r.get(0))
        .unwrap()
}

fn schema(db: &Path) -> Vec<(String, Option<String>)> {
    let c = rusqlite::Connection::open(db).unwrap();
    let mut st = c
        .prepare("SELECT name, sql FROM sqlite_schema ORDER BY rowid")
        .unwrap();
    st.query_map([], |r| Ok((r.get(0)?, r.get(1)?)))
        .unwrap()
        .collect::<Result<_, _>>()
        .unwrap()
}

#[test]
fn engine_interop_go_then_rust() {
    let tmp = tempfile::tempdir().unwrap();
    let (db, dir) = (tmp.path().join("db/app.db"), tmp.path().join("m"));
    write_all(&dir, 2);
    assert_eq!(go("up", &db, &dir), ["1", "2"]);
    assert_eq!(rust_status(&db, &dir), go("status", &db, &dir));

    write_all(&dir, 4);
    assert_eq!(rust_up(&db, &dir), ["3", "4"]);
    assert_eq!(books(&db), 1, "the FK-off rebuild cascaded");
    let st = go("status", &db, &dir);
    assert_eq!(rust_status(&db, &dir), st);
    assert!(
        st.iter().all(|l| l.contains(" true false false ")),
        "{st:?}"
    );
    assert!(go("drift", &db, &dir).is_empty());

    // Down alternates between the engines.
    assert_eq!(go("down", &db, &dir), ["4"]);
    assert_eq!(rust_down(&db, &dir), ["3"]);
    assert_eq!(go("down", &db, &dir), ["2"]);
    assert_eq!(rust_status(&db, &dir), go("status", &db, &dir));
    assert_eq!(go("up", &db, &dir), ["2", "3", "4"]);

    // An edited file and an orphaned row are drift for both engines.
    std::fs::write(dir.join("2_books.up.sql"), "-- edited\nSELECT 1;\n").unwrap();
    std::fs::remove_file(dir.join("4_tags.up.sql")).unwrap();
    std::fs::remove_file(dir.join("4_tags.down.sql")).unwrap();
    let d = rust_drift(&db, &dir);
    assert_eq!(d.len(), 2, "{d:?}");
    assert_eq!(d, go("drift", &db, &dir));
}

#[test]
fn engine_interop_rust_then_go() {
    let tmp = tempfile::tempdir().unwrap();
    let (db, dir) = (tmp.path().join("db/app.db"), tmp.path().join("m"));
    write_all(&dir, 2);
    assert_eq!(rust_up(&db, &dir), ["1", "2"]);
    assert_eq!(rust_status(&db, &dir), go("status", &db, &dir));

    write_all(&dir, 4);
    assert_eq!(go("up", &db, &dir), ["3", "4"]);
    assert_eq!(books(&db), 1);
    assert_eq!(rust_status(&db, &dir), go("status", &db, &dir));
    assert!(rust_drift(&db, &dir).is_empty());

    assert_eq!(rust_down(&db, &dir), ["4"]);
    assert_eq!(go("down", &db, &dir), ["3"]);
    assert_eq!(rust_up(&db, &dir), ["3", "4"]);
    assert_eq!(rust_status(&db, &dir), go("status", &db, &dir));
}

#[test]
fn engine_interop_fresh_file_schema_identical() {
    let tmp = tempfile::tempdir().unwrap();
    let dir = tmp.path().join("m");
    write_all(&dir, 2);
    let (a, b) = (tmp.path().join("a.db"), tmp.path().join("b.db"));
    go("up", &a, &dir);
    rust_up(&b, &dir);
    assert_eq!(schema(&a), schema(&b));
}

/// What another connection is doing while status and drift run.
#[derive(Debug, Clone, Copy)]
enum Other {
    Idle,
    /// A read transaction (a SHARED lock in rollback-journal mode).
    Reading,
    /// `BEGIN IMMEDIATE` with an uncommitted insert.
    Writing,
    /// `BEGIN EXCLUSIVE` with an uncommitted insert: in rollback-journal
    /// mode nobody else can even read the schema.
    Exclusive,
}

/// The database state a case starts from.
#[derive(Debug, Clone, Copy)]
enum Start {
    Rollback,
    Wal,
    /// A WAL database copied with its -wal file but without -shm.
    WalMissingShm,
}

/// One engine's view of a case: status and drift lines (or `Err` with
/// the error text) and the journal mode left behind.
type Seen = (
    Result<Vec<String>, String>,
    Result<Vec<String>, String>,
    String,
);

/// Builds the starting database once (Go applies migrations 1 and 2), then
/// runs each engine's status and drift on its own byte-identical copy
/// while another connection does `other`, with `params` added to the DSN.
fn status_both(start: Start, other: Other, params: &str) -> (Seen, Seen) {
    let tmp = tempfile::tempdir().unwrap();
    let root = real_path(tmp.path());
    let dir = root.join("m");
    write_all(&dir, 2);
    let base = root.join("base/app.db");
    std::fs::create_dir_all(base.parent().unwrap()).unwrap();
    let up_dsn = match start {
        Start::Rollback => format!("sqlite:{}", base.display()),
        Start::Wal | Start::WalMissingShm => {
            format!("sqlite:{}?_pragma=journal_mode(wal)", base.display())
        }
    };
    go_dsn("up", &up_dsn, &dir).unwrap();
    // The WAL case without -shm keeps a committed transaction in -wal.
    let keep = match start {
        Start::WalMissingShm => {
            let c = rusqlite::Connection::open(&base).unwrap();
            c.execute_batch("PRAGMA wal_autocheckpoint = 0; INSERT INTO books VALUES (11, 1);")
                .unwrap();
            Some(c)
        }
        _ => None,
    };
    let copies: Vec<PathBuf> = ["go", "rust"]
        .iter()
        .map(|e| {
            let db = root.join(e).join("app.db");
            std::fs::create_dir_all(db.parent().unwrap()).unwrap();
            std::fs::copy(&base, &db).unwrap();
            let wal = PathBuf::from(format!("{}-wal", base.display()));
            if wal.exists() {
                std::fs::copy(&wal, format!("{}-wal", db.display())).unwrap();
            }
            db
        })
        .collect();
    drop(keep);

    let mut seen = Vec::new();
    for (engine, db) in ["go", "rust"].iter().zip(&copies) {
        let holder = rusqlite::Connection::open(db).unwrap();
        match other {
            Other::Idle => {}
            Other::Reading => {
                holder.execute_batch("BEGIN").unwrap();
                let _: i64 = holder
                    .query_row("SELECT count(*) FROM books", [], |r| r.get(0))
                    .unwrap();
            }
            Other::Writing => holder
                .execute_batch("BEGIN IMMEDIATE; INSERT INTO books VALUES (12, 1);")
                .unwrap(),
            Other::Exclusive => holder
                .execute_batch("BEGIN EXCLUSIVE; INSERT INTO books VALUES (12, 1);")
                .unwrap(),
        }
        let dsn = format!("sqlite:{}{params}", db.display());
        let (st, dr) = if *engine == "go" {
            (go_dsn("status", &dsn, &dir), go_dsn("drift", &dsn, &dir))
        } else {
            (
                rust_status_dsn(&dsn, &dir).map_err(|e| e.to_string()),
                rust_drift_dsn(&dsn, &dir).map_err(|e| e.to_string()),
            )
        };
        drop(holder);
        let mode: String = rusqlite::Connection::open(db)
            .unwrap()
            .query_row("PRAGMA journal_mode", [], |r| r.get(0))
            .unwrap();
        seen.push((st, dr, mode));
    }
    let rust = seen.pop().unwrap();
    let go = seen.pop().unwrap();
    (go, rust)
}

/// Status and drift open the database as Go does (read-write, never
/// create), so a busy database, a WAL database without its -shm, and DSN
/// pragmas that write give the same results in both engines.
#[test]
fn engine_interop_status_on_busy_and_wal_databases() {
    let quick = "?_pragma=busy_timeout(200)";
    for (start, other, params, ok) in [
        (Start::Rollback, Other::Idle, "", true),
        (Start::Rollback, Other::Reading, "", true),
        (Start::Rollback, Other::Writing, "", true),
        (Start::Wal, Other::Idle, "", true),
        (Start::Wal, Other::Reading, "", true),
        (Start::Wal, Other::Writing, "", true),
        (Start::WalMissingShm, Other::Idle, "", true),
        // A pragma that writes: Go's status runs it, so Rust's must too.
        (
            Start::Rollback,
            Other::Idle,
            "?_pragma=journal_mode(wal)",
            true,
        ),
        (
            Start::Wal,
            Other::Writing,
            "?_pragma=user_version(7)",
            false,
        ),
        (
            Start::Rollback,
            Other::Idle,
            "?_pragma=user_version(7)",
            true,
        ),
        (
            Start::Wal,
            Other::Idle,
            "?_pragma=journal_mode(delete)",
            true,
        ),
        // Go's open pings (`select 1`), which needs the schema: both fail
        // at open, not later at `list applied`.
        (Start::Rollback, Other::Exclusive, quick, false),
        // Switching to WAL needs the database to itself.
        (
            Start::Rollback,
            Other::Reading,
            &format!("{quick}&_pragma=journal_mode(wal)"),
            false,
        ),
    ] {
        let case = format!("{start:?} {other:?} {params:?}");
        let (go, rust) = status_both(start, other, params);
        assert_eq!(go.0.is_ok(), ok, "{case}: go status {:?}", go.0);
        assert_eq!(rust.0.is_ok(), ok, "{case}: rust status {:?}", rust.0);
        assert_eq!(rust.1.is_ok(), ok, "{case}: rust drift {:?}", rust.1);
        assert_eq!(go.1.is_ok(), ok, "{case}: go drift {:?}", go.1);
        // Where an error happened: its outermost wrapping.
        let stage = |r: &Result<Vec<String>, String>| {
            r.as_ref()
                .err()
                .map(|e| e.split(": ").next().unwrap().to_owned())
        };
        assert_eq!(
            stage(&rust.0),
            stage(&go.0),
            "{case}: {:?} {:?}",
            rust.0,
            go.0
        );
        assert_eq!(
            stage(&rust.1),
            stage(&go.1),
            "{case}: {:?} {:?}",
            rust.1,
            go.1
        );
        if ok {
            assert_eq!(rust.0, go.0, "{case}: status");
            assert_eq!(rust.1, go.1, "{case}: drift");
            assert_eq!(rust.0.as_ref().unwrap().len(), 2, "{case}");
        }
        assert_eq!(rust.2, go.2, "{case}: journal mode left behind");
    }
}

/// A hot rollback journal (a writer crashed mid-transaction): Go's status
/// (`mode=rw`) rolls it back and lists the applied migrations; so must
/// Rust's, rather than failing with `SQLITE_READONLY_ROLLBACK` until some
/// later write.
#[test]
fn engine_interop_status_recovers_a_hot_journal() {
    let tmp = tempfile::tempdir().unwrap();
    let root = real_path(tmp.path());
    let dir = root.join("m");
    write_all(&dir, 2);
    let base = root.join("base/app.db");
    std::fs::create_dir_all(base.parent().unwrap()).unwrap();
    go("up", &base, &dir);
    let want = go("status", &base, &dir);
    assert_eq!(want.len(), 2);

    // Copy the file and its journal while a large write is uncommitted:
    // the copies are exactly what a crash leaves behind.
    let writer = rusqlite::Connection::open(&base).unwrap();
    writer
        .execute_batch(
            "PRAGMA cache_size = 1; BEGIN IMMEDIATE;
             CREATE TABLE junk (b BLOB);
             WITH RECURSIVE c(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM c WHERE i < 2000)
             INSERT INTO junk SELECT randomblob(1000) FROM c;
             DELETE FROM peng_migrations;",
        )
        .unwrap();
    let journal = PathBuf::from(format!("{}-journal", base.display()));
    assert!(journal.exists());
    let copies: Vec<PathBuf> = ["go", "rust"]
        .iter()
        .map(|e| {
            let db = root.join(e).join("app.db");
            std::fs::create_dir_all(db.parent().unwrap()).unwrap();
            std::fs::copy(&base, &db).unwrap();
            std::fs::copy(&journal, format!("{}-journal", db.display())).unwrap();
            db
        })
        .collect();
    drop(writer);

    let go_status = go("status", &copies[0], &dir);
    let go_drift = go("drift", &copies[0], &dir);
    assert_eq!(go_status, want);
    let rust_journal = PathBuf::from(format!("{}-journal", copies[1].display()));
    assert!(rust_journal.exists());
    assert_eq!(rust_status(&copies[1], &dir), go_status);
    assert_eq!(rust_drift(&copies[1], &dir), go_drift);
    // Recovered, as Go leaves it: the uncommitted table is gone.
    let names: Vec<String> = schema(&copies[1]).into_iter().map(|(n, _)| n).collect();
    assert!(!names.iter().any(|n| n == "junk"), "{names:?}");
    assert_eq!(schema(&copies[0]), schema(&copies[1]));
}

/// A database path that is a directory: both engines fail at open with
/// `SQLITE_CANTOPEN` and SQLite's message alone (no `: file:<uri>` suffix),
/// for status, drift and up.
#[test]
fn engine_interop_directory_as_database_cannot_open() {
    let tmp = tempfile::tempdir().unwrap();
    let root = real_path(tmp.path());
    let dir = root.join("m");
    write_all(&dir, 1);
    let db = root.join("dir.db");
    std::fs::create_dir(&db).unwrap();
    let dsn = format!("sqlite:{}", db.display());
    let prefix = format!("peng/sqlite: open {}: ", db.display());

    let go_err = |op: &str| go_dsn(op, &dsn, &dir).unwrap_err().trim_end().to_owned();
    let check = |op: &str, e: peng_sqlite::Error| {
        assert_eq!(
            e.category,
            peng_sqlite::Category::Bookkeeping,
            "{op}: {e:?}"
        );
        // Windows: SQLite's native VFS reports the extended code where
        // Go's transpiled one does not (ledger windows-open-directory-code).
        let want = if cfg!(windows) {
            "SQLITE_CANTOPEN_ISDIR"
        } else {
            "SQLITE_CANTOPEN"
        };
        assert_eq!(e.fields.sqlite_code.as_deref(), Some(want), "{op}: {e:?}");
        assert_eq!(
            e.message,
            format!("{prefix}unable to open database file"),
            "{op}"
        );
        // Go's driver adds the numeric code after SQLite's message.
        assert_eq!(go_err(op), format!("{} (14)", e.message), "{op}");
    };
    check("status", rust_status_dsn(&dsn, &dir).unwrap_err());
    check("drift", rust_drift_dsn(&dsn, &dir).unwrap_err());
    check("up", rust_dsn(&dsn, &dir).up().error.unwrap());
    assert!(db.is_dir());
}
