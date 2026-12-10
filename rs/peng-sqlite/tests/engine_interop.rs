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

fn repo_root() -> PathBuf {
    Path::new(env!("CARGO_MANIFEST_DIR"))
        .join("../..")
        .canonicalize()
        .unwrap()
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
    let out = Command::new(go_engine())
        .arg(op)
        .arg(format!("sqlite:{}", db.display()))
        .arg(dir)
        .output()
        .unwrap();
    assert!(
        out.status.success(),
        "go {op}: {}",
        String::from_utf8_lossy(&out.stderr)
    );
    String::from_utf8(out.stdout)
        .unwrap()
        .lines()
        .map(str::to_owned)
        .collect()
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
    rust(db, dir)
        .status()
        .unwrap()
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
        .collect()
}

fn rust_drift(db: &Path, dir: &Path) -> Vec<String> {
    rust(db, dir)
        .drift()
        .unwrap()
        .issues
        .into_iter()
        .map(|i| format!("{} {} {} {}", i.kind.as_str(), i.version, i.name, i.detail))
        .collect()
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
