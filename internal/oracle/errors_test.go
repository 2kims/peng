//go:build pengoracle

package oracle

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/2kims/peng/sqlite"
)

func TestOracle_ErrorSitesCovered(t *testing.T) { testErrorSitesCovered(t) }

// siteCase produces one engine error and the category and fields it
// must classify to.
type siteCase struct {
	name     string
	category string
	// run returns the error object (as JSON-decoded) and the raw output.
	run    func(t *testing.T, p *project) (map[string]any, string)
	fields func(p *project) map[string]any
}

// cliErr runs an oracle command and returns its error object.
func cliErr(cmd string, extra ...string) func(t *testing.T, p *project) (map[string]any, string) {
	return func(t *testing.T, p *project) (map[string]any, string) {
		t.Helper()
		r := p.run(cmd, extra...)
		if r.exit != ExitFail {
			t.Errorf("%s: exit %d, want 1", cmd, r.exit)
		}
		return r.errObj(), r.raw
	}
}

// classified records and decodes a classified error.
func classified(t *testing.T, what string, e Error) (map[string]any, string) {
	t.Helper()
	keepError(t, what, e)
	b, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m, string(b)
}

func fixed(m map[string]any) func(*project) map[string]any {
	return func(*project) map[string]any { return m }
}

// errorSiteCases is one case per error site of contract sections 4 and
// 6 that the Go engine reaches, plus the classifier-only cases for
// sites it cannot reach through the CLI (see fk_toggle).
func errorSiteCases() []siteCase {
	ok := func(p *project) {
		p.mig("1", "a", "CREATE TABLE a (x INTEGER);\n", "DROP TABLE a;\n")
	}
	up := func(setup func(p *project), extra ...string) func(t *testing.T, p *project) (map[string]any, string) {
		return func(t *testing.T, p *project) (map[string]any, string) {
			t.Helper()
			setup(p)
			return cliErr("up", extra...)(t, p)
		}
	}
	upFirst := func(setup func(p *project), cmd string) func(t *testing.T, p *project) (map[string]any, string) {
		return func(t *testing.T, p *project) (map[string]any, string) {
			t.Helper()
			ok(p)
			if r := p.run("up"); r.exit != ExitOK {
				t.Fatalf("up: %s", r.raw)
			}
			setup(p)
			return cliErr(cmd)(t, p)
		}
	}
	return []siteCase{
		{
			name: "dsn-empty", category: CatDSNInvalid,
			run: func(t *testing.T, p *project) (map[string]any, string) {
				r := run(t, "normalize-dsn", "--dsn", " \t")
				return r.errObj(), r.raw
			},
			fields: fixed(map[string]any{"message": "peng/sqlite: empty DSN"}),
		},
		{
			name: "dsn-memory-up", category: CatDSNInvalid,
			run: func(t *testing.T, p *project) (map[string]any, string) {
				r := run(t, "up", "--dsn", "sqlite::memory:", "--dir", p.dir)
				wantIDs(t, "applied", r.obj["applied"])
				return r.errObj(), r.raw
			},
			fields: fixed(map[string]any{"message": "peng/sqlite: in-memory databases are not supported (each connection would get its own empty database); use a file path"}),
		},
		{
			name: "dsn-no-path", category: CatDSNInvalid,
			run: func(t *testing.T, p *project) (map[string]any, string) {
				r := run(t, "status", "--dsn", "sqlite:?mode=rw", "--dir", p.dir)
				return r.errObj(), r.raw
			},
			fields: fixed(map[string]any{"message": `peng/sqlite: DSN "sqlite:?mode=rw" has no database path`}),
		},
		{
			name: "database-not-found", category: CatDatabaseNotFound,
			run: func(t *testing.T, p *project) (map[string]any, string) {
				dsn, err := sqlite.NormalizeDSN(testDSN, p.root)
				if err != nil {
					t.Fatal(err)
				}
				db, err := sqlite.Open(context.Background(), dsn, false)
				if err == nil {
					db.Close()
					t.Fatal("Open of a missing database succeeded")
				}
				return classified(t, "sqlite.Open", Classify(err))
			},
			fields: func(p *project) map[string]any { return map[string]any{"path": p.dbPath()} },
		},
		{
			name: "migrations-dir-unreadable", category: CatMigrationsDir,
			run: func(t *testing.T, p *project) (map[string]any, string) {
				p.write("notes.txt", "x")
				return run(t, "status", "--dsn", testDSN, "--base-dir", p.root, "--dir", unreadableDir(t, filepath.Join(p.dir, "notes.txt"))).errObj(), ""
			},
			fields: func(p *project) map[string]any {
				// unreadableDir logs only through a *testing.T; the path is the same.
				if runtime.GOOS == "windows" {
					return map[string]any{"path": filepath.Join(p.dir, "notes.txt") + "\x00"}
				}
				return map[string]any{"path": filepath.Join(p.dir, "notes.txt")}
			},
		},
		{
			name: "migrations-dir-file", category: CatMigrationsDir,
			run: func(t *testing.T, p *project) (map[string]any, string) {
				p.write("1_a.down.sql", "SELECT 1;\n")
				if err := os.Symlink(filepath.Join(p.root, "absent.sql"), filepath.Join(p.dir, "1_a.up.sql")); err != nil {
					t.Fatal(err)
				}
				return cliErr("up")(t, p)
			},
			fields: func(p *project) map[string]any { return map[string]any{"path": p.label("1_a.up.sql")} },
		},
		{
			name: "pair-share-version", category: CatMigrationPair,
			run: up(func(p *project) {
				p.mig("1", "zeta", "SELECT 1;\n", "SELECT 1;\n")
				p.mig("1", "alpha", "SELECT 1;\n", "SELECT 1;\n")
			}),
			fields: fixed(map[string]any{"version": "1", "name": "alpha", "other_name": "zeta",
				"message": "migrations 1_alpha and 1_zeta share version 1 (every migration needs its own version)"}),
		},
		{
			name: "pair-missing-up", category: CatMigrationPair,
			run:    up(func(p *project) { p.write("2_b.down.sql", "SELECT 1;\n") }),
			fields: fixed(map[string]any{"version": "2", "name": "b", "missing": "up", "message": "migration 2_b is missing its .up.sql file"}),
		},
		{
			name: "pair-missing-down", category: CatMigrationPair,
			run:    up(func(p *project) { p.write("2_b.up.sql", "SELECT 1;\n") }),
			fields: fixed(map[string]any{"version": "2", "name": "b", "missing": "down"}),
		},
		{
			name: "out-of-order", category: CatOutOfOrder,
			run: upFirst(func(p *project) {
				p.mig("0", "z", "SELECT 1;\n", "SELECT 1;\n")
				p.mig("00", "y", "SELECT 1;\n", "SELECT 1;\n")
			}, "up"),
			fields: fixed(map[string]any{"head": "1", "migrations": []string{"0_z", "00_y"},
				"message": "peng/sqlite: out-of-order migration(s) rejected (current head: 1): 0_z, 00_y — rebase them to a version > 1, or construct the Provider with sqlite.WithOutOfOrder(peng.OutOfOrderWarn) to apply anyway"}),
		},
		{
			name: "empty-migration", category: CatEmptyMigration,
			run: up(func(p *project) { p.mig("1", "a", "-- nothing here\n\n   -- really\n", "SELECT 1;\n") }),
			fields: func(p *project) map[string]any {
				return map[string]any{"file": p.label("1_a.up.sql"),
					"message": "apply 1_a: " + p.label("1_a.up.sql") + " is empty — add SQL or `SELECT 1;` for a deliberate no-op"}
			},
		},
		{
			name: "empty-migration-down", category: CatEmptyMigration,
			run:    upFirst(func(p *project) { p.write("1_a.down.sql", "\n") }, "down"),
			fields: func(p *project) map[string]any { return map[string]any{"file": p.label("1_a.down.sql")} },
		},
		{
			name: "validation-keyword", category: CatValidation,
			run: up(func(p *project) { p.mig("1", "a", "CREATE TABLE a (x INTEGER);\n\nCOMMIT;\n", "SELECT 1;\n") }),
			fields: func(p *project) map[string]any {
				return map[string]any{"file": p.label("1_a.up.sql"), "line": 3, "what": "COMMIT"}
			},
		},
		{
			name: "validation-pragma", category: CatValidation,
			run: up(func(p *project) { p.mig("1", "a", "PRAGMA\n main.\"Journal_Mode\" = wal;\n", "SELECT 1;\n") }),
			fields: func(p *project) map[string]any {
				return map[string]any{"file": p.label("1_a.up.sql"), "line": 2, "what": "PRAGMA journal_mode"}
			},
		},
		{
			name: "validation-unterminated", category: CatValidation,
			run: up(func(p *project) { p.mig("1", "a", "SELECT 1;\nSELECT x'00;\n", "SELECT 1;\n") }),
			fields: func(p *project) map[string]any {
				return map[string]any{"file": p.label("1_a.up.sql"), "line": 2,
					"message": "apply 1_a: " + p.label("1_a.up.sql") + ":2: unterminated blob literal"}
			},
		},
		{
			name: "directive-not-first", category: CatDirective,
			run:    up(func(p *project) { p.mig("1", "a", "SELECT 1;\n-- peng:foreign_keys off\n", "SELECT 1;\n") }),
			fields: func(p *project) map[string]any { return map[string]any{"file": p.label("1_a.up.sql"), "line": 2} },
		},
		{
			name: "directive-bad-value", category: CatDirective,
			run:    upFirst(func(p *project) { p.write("1_a.down.sql", "-- peng:foreign_keys nope\nDROP TABLE a;\n") }, "down"),
			fields: func(p *project) map[string]any { return map[string]any{"file": p.label("1_a.down.sql"), "line": 1} },
		},
		{
			name: "lock-timeout", category: CatLock,
			run: func(t *testing.T, p *project) (map[string]any, string) {
				ok(p)
				l := holdLock(t, p)
				defer l.Release()
				return cliErr("up", "--lock-timeout-ms", "100")(t, p)
			},
			fields: func(p *project) map[string]any {
				return map[string]any{"path": sqlite.LockPath(p.dbPath()), "cancelled": false}
			},
		},
		{
			name: "lock-cancelled", category: CatLock,
			run: func(t *testing.T, p *project) (map[string]any, string) {
				ok(p)
				l := holdLock(t, p)
				defer l.Release()
				ctx, cancel := context.WithCancel(context.Background())
				time.AfterFunc(150*time.Millisecond, cancel)
				r := runCtx(t, ctx, p.args("down")...)
				return r.errObj(), r.raw
			},
			fields: func(p *project) map[string]any {
				return map[string]any{"path": sqlite.LockPath(p.dbPath()), "cancelled": true}
			},
		},
		{
			name: "sql-up", category: CatSQL,
			run: up(func(p *project) {
				p.mig("1", "a", "CREATE TABLE u (x UNIQUE);\nINSERT INTO u VALUES (1), (1);\n", "SELECT 1;\n")
			}),
			fields: fixed(map[string]any{"version": "1", "name": "a", "direction": "up",
				"sqlite_code": "SQLITE_CONSTRAINT_UNIQUE", "sqlite_message": "UNIQUE constraint failed: u.x"}),
		},
		{
			name: "sql-down", category: CatSQL,
			run: upFirst(func(p *project) { p.write("1_a.down.sql", "DROP TABLE nope;\n") }, "down"),
			fields: fixed(map[string]any{"version": "1", "name": "a", "direction": "down",
				"sqlite_code": "SQLITE_ERROR", "sqlite_message": "no such table: nope"}),
		},
		{
			// A bound parameter fails with the driver's text and no
			// SQLite code (contract 5.5).
			name: "sql-bound-parameter", category: CatSQL,
			run: func(t *testing.T, p *project) (map[string]any, string) {
				p.mig("1", "a", "CREATE TABLE a (x INTEGER);\nINSERT INTO a VALUES (?);\n", "SELECT 1;\n")
				e, raw := cliErr("up")(t, p)
				for _, k := range []string{"sqlite_code", "sqlite_message"} {
					if _, ok := e[k]; ok {
						t.Errorf("bound parameter error has %s: %s", k, raw)
					}
				}
				return e, raw
			},
			fields: fixed(map[string]any{"version": "1", "name": "a", "direction": "up",
				"message": "apply 1_a: exec up: missing argument with index 1"}),
		},
		{
			// COMMIT fails on a deferred foreign key: sql (contract 5.5).
			name: "sql-commit-deferred-fk", category: CatSQL,
			run: up(func(p *project) {
				p.mig("1", "a", "PRAGMA defer_foreign_keys = ON;\nCREATE TABLE p (id INTEGER PRIMARY KEY);\nCREATE TABLE c (pid INTEGER REFERENCES p(id));\nINSERT INTO c VALUES (9);\n", "SELECT 1;\n")
			}),
			fields: fixed(map[string]any{"version": "1", "name": "a", "direction": "up",
				"sqlite_code": "SQLITE_CONSTRAINT_FOREIGNKEY", "sqlite_message": "FOREIGN KEY constraint failed"}),
		},
		{
			name: "fk-violation", category: CatFKViolation,
			run: up(func(p *project) {
				p.mig("1", "a", "-- peng:foreign_keys off\nCREATE TABLE p (id INTEGER PRIMARY KEY);\nCREATE TABLE c (pid INTEGER REFERENCES p(id));\nINSERT INTO c VALUES (1), (1), (2), (3), (4), (5), (6);\n", "SELECT 1;\n")
			}),
			fields: func(p *project) map[string]any {
				return map[string]any{"file": p.label("1_a.up.sql"), "more": 1, "violations": []Violation{
					{"c", "pid", "(1)", "p", 2, nil}, {"c", "pid", "(2)", "p", 1, nil}, {"c", "pid", "(3)", "p", 1, nil},
					{"c", "pid", "(4)", "p", 1, nil}, {"c", "pid", "(5)", "p", 1, nil},
				}}
			},
		},
		{
			name: "fk-violation-tricky-values", category: CatFKViolation,
			run: up(func(p *project) {
				p.mig("1", "a", "-- peng:foreign_keys off\nCREATE TABLE p (a TEXT, b BLOB, PRIMARY KEY (a, b));\nCREATE TABLE \"c (x)\" (k TEXT, l BLOB, FOREIGN KEY (k, l) REFERENCES p (a, b));\nINSERT INTO \"c (x)\" VALUES ('a; b → c) = (', x'00ff'), ('42', 1.5), (NULL, 1);\n", "SELECT 1;\n")
			}),
			fields: func(p *project) map[string]any {
				return map[string]any{"file": p.label("1_a.up.sql"), "more": 0, "violations": []Violation{
					{"c (x)", "k, l", `("a; b → c) = (", x'00ff')`, "p", 1, nil},
					{"c (x)", "k, l", `(42, 1.5)`, "p", 1, nil},
				}}
			},
		},
		{
			// off-strict fails on an orphan that was already there and
			// reports both counts (contract 5.7).
			name: "fk-violation-strict", category: CatFKViolation,
			run: func(t *testing.T, p *project) (map[string]any, string) {
				p.mig("1", "a", "CREATE TABLE p (id INTEGER PRIMARY KEY);\nCREATE TABLE c (pid INTEGER REFERENCES p(id));\n", "SELECT 1;\n")
				if r := p.run("up"); r.exit != ExitOK {
					t.Fatalf("up: %s", r.raw)
				}
				p.exec("INSERT INTO c VALUES (1)")
				p.mig("2", "b", "-- peng:foreign_keys off-strict\nINSERT INTO c VALUES (1), (2), (2);\n", "SELECT 1;\n")
				return cliErr("up")(t, p)
			},
			fields: func(p *project) map[string]any {
				one, zero := 1, 0
				return map[string]any{"file": p.label("2_b.up.sql"), "more": 0, "violations": []Violation{
					{"c", "pid", "(1)", "p", 1, &one}, {"c", "pid", "(2)", "p", 2, &zero},
				}}
			},
		},
		{
			name: "bookkeeping-applied-at", category: CatBookkeeping,
			run:    upFirst(func(p *project) { p.exec("UPDATE peng_migrations SET applied_at = 'last tuesday'") }, "status"),
			fields: fixed(map[string]any{"message": `list applied: peng_migrations 1: unrecognized applied_at timestamp "last tuesday"`}),
		},
		{
			// Opening the database fails (here: SQLITE_NOTADB at the
			// driver's ping): bookkeeping (contract 5.9).
			name: "bookkeeping-open-not-a-database", category: CatBookkeeping,
			run: func(t *testing.T, p *project) (map[string]any, string) {
				ok(p)
				if err := os.MkdirAll(filepath.Dir(p.dbPath()), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p.dbPath(), []byte(strings.Repeat("not a database ", 100)), 0o644); err != nil {
					t.Fatal(err)
				}
				return cliErr("up")(t, p)
			},
			fields: func(p *project) map[string]any {
				return map[string]any{"sqlite_code": "SQLITE_NOTADB",
					"message": "peng/sqlite: open " + p.dbPath() + ": file is not a database (26)"}
			},
		},
		{
			name: "bookkeeping-open-directory", category: CatBookkeeping,
			run: func(t *testing.T, p *project) (map[string]any, string) {
				ok(p)
				if err := os.MkdirAll(p.dbPath(), 0o755); err != nil {
					t.Fatal(err)
				}
				return cliErr("status")(t, p)
			},
			fields: fixed(nil),
		},
		{
			// peng_migrations is a view without the bookkeeping columns:
			// CREATE TABLE IF NOT EXISTS keeps it, reading it fails.
			name: "bookkeeping-list-applied", category: CatBookkeeping,
			run: func(t *testing.T, p *project) (map[string]any, string) {
				ok(p)
				if err := os.MkdirAll(filepath.Dir(p.dbPath()), 0o755); err != nil {
					t.Fatal(err)
				}
				p.exec("CREATE VIEW peng_migrations AS SELECT 1 AS x")
				return cliErr("up")(t, p)
			},
			fields: fixed(map[string]any{"sqlite_code": "SQLITE_ERROR",
				"message": "list applied: SQL logic error: no such column: version (1)"}),
		},
		{
			name: "missing-files", category: CatMissingFiles,
			run: upFirst(func(p *project) {
				p.remove("1_a.up.sql")
				p.remove("1_a.down.sql")
			}, "down"),
			fields: func(p *project) map[string]any {
				return map[string]any{"version": "1", "name": "a",
					"message": "migration 1 (a) is recorded as applied but its files are missing from " + p.dir}
			},
		},
		{
			name: "require-dir-missing", category: CatMigrationsDir,
			run: func(t *testing.T, p *project) (map[string]any, string) {
				if err := os.RemoveAll(p.dir); err != nil {
					t.Fatal(err)
				}
				return cliErr("up", "--require-dir")(t, p)
			},
			fields: func(p *project) map[string]any {
				return map[string]any{"path": p.dir, "message": "peng/sqlite: migrations directory " + p.dir + " does not exist"}
			},
		},
		{
			name: "newer-database", category: CatNewerDatabase,
			run: func(t *testing.T, p *project) (map[string]any, string) {
				ok(p)
				p.mig("2", "b", "SELECT 1;\n", "SELECT 1;\n")
				if r := p.run("up"); r.exit != ExitOK {
					t.Fatalf("up: %s", r.raw)
				}
				p.remove("2_b.up.sql")
				p.remove("2_b.down.sql")
				return cliErr("up", "--newer", "error")(t, p)
			},
			fields: fixed(map[string]any{"head": "2", "migrations": []string{"1_a"},
				"message": "peng/sqlite: the database is newer than the migrations: applied version 2 is above the highest migration, 1_a"}),
		},
		{
			name: "checksum-changed", category: CatDrift,
			run: func(t *testing.T, p *project) (map[string]any, string) {
				ok(p)
				if r := p.run("up"); r.exit != ExitOK {
					t.Fatalf("up: %s", r.raw)
				}
				p.write("1_a.up.sql", "CREATE TABLE a (x INTEGER);\r\n")
				return cliErr("up", "--checksum-changed", "error")(t, p)
			},
			fields: fixed(map[string]any{"message": "peng/sqlite: applied migration(s) changed since they were applied: 1_a"}),
		},
		{
			name: "atomic-fk-off", category: CatAtomic,
			run: up(func(p *project) {
				ok(p)
				p.mig("2", "b", "-- peng:foreign_keys off\nSELECT 1;\n", "SELECT 1;\n")
			}, "--atomic"),
			fields: fixed(map[string]any{"version": "2", "name": "b",
				"message": `peng/sqlite: an atomic up cannot apply 2_b: its "-- peng:foreign_keys off" directive turns foreign keys off outside a transaction`}),
		},
		{
			name: "order-not-in-file", category: CatOrder,
			run: up(func(p *project) {
				ok(p)
				p.write("order", "# empty\n")
			}),
			fields: func(p *project) map[string]any {
				return map[string]any{"migrations": []string{"1_a"},
					"message": "peng/sqlite: migration(s) not in " + filepath.Join(p.dir, "order") + " yet: 1_a — CI adds them when they reach main; on a development database, run `peng up --dev`"}
			},
		},
		{
			name: "cancelled-during-body", category: CatCancelled,
			run: func(t *testing.T, p *project) (map[string]any, string) {
				p.mig("1", "slow", "WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM c WHERE x < 1000000000) SELECT count(*) FROM c;\n", "SELECT 1;\n")
				// Cancel once the run is past its setup: a fixed 300ms
				// from launch landed in "ensure tables" on a slow Windows
				// runner. The body counts to 10^9, far longer than the
				// second given to it after the tables appear.
				dbPath := p.dbPath()
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				go func() {
					waitForBookkeeping(dbPath, 30*time.Second)
					time.Sleep(time.Second)
					cancel()
				}()
				r := runCtx(t, ctx, p.args("up")...)
				wantIDs(t, "applied", r.obj["applied"])
				return r.errObj(), r.raw
			},
			fields: fixed(map[string]any{"message": "apply 1_slow: exec up: context canceled"}),
		},
		{
			name: "cancelled-status", category: CatCancelled,
			run: func(t *testing.T, p *project) (map[string]any, string) {
				ok(p)
				if r := p.run("up"); r.exit != ExitOK {
					t.Fatalf("up: %s", r.raw)
				}
				ctx, cancel := context.WithCancel(context.Background())
				cancel()
				r := runCtx(t, ctx, p.args("status")...)
				return r.errObj(), r.raw
			},
			fields: fixed(nil),
		},
		{
			// The Go engine cannot be made to fail PRAGMA foreign_keys
			// through the CLI (the restore runs with its own context; the
			// read-back only fails inside an open transaction, which the
			// engine never leaves). The classifier is checked on the
			// engine's exact wrapping (foreign_keys.go:80, 85, 90).
			name: "fk-toggle-classifier", category: CatFKToggle,
			run: func(t *testing.T, p *project) (map[string]any, string) {
				for _, inner := range []error{
					fmt.Errorf("disable foreign keys: PRAGMA foreign_keys is still on"),
					fmt.Errorf("restore foreign keys: %w", errors.New("PRAGMA foreign_keys is still off")),
				} {
					e := Classify(fmt.Errorf("apply %s_%s: %w", "1", "a", inner))
					if e.Category != CatFKToggle {
						t.Errorf("%v: category %s", inner, e.Category)
					}
					keepError(t, "fk_toggle", e)
				}
				return classified(t, "fk_toggle revert", Classify(fmt.Errorf("revert 1_a: %w", fmt.Errorf("disable foreign keys: %w", errors.New("sql: connection is already closed")))))
			},
			fields: fixed(map[string]any{"message": "revert 1_a: disable foreign keys: sql: connection is already closed"}),
		},
	}
}

// waitForBookkeeping polls until peng_migrations exists in the database
// at path, or until limit passes. It runs beside an up, so it opens the
// file only once it exists and only reads; every error (no file yet, a
// busy database) means "not yet". It never fails the test: the caller's
// checks do.
func waitForBookkeeping(path string, limit time.Duration) {
	for end := time.Now().Add(limit); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if _, err := os.Stat(path); err != nil {
			continue
		}
		db, err := sql.Open(sqlite.DriverName, path)
		if err != nil {
			continue
		}
		var n int
		err = db.QueryRow(`SELECT count(*) FROM sqlite_schema WHERE type = 'table' AND name = 'peng_migrations'`).Scan(&n)
		_ = db.Close()
		if err == nil && n == 1 {
			return
		}
	}
}

// holdLock takes the database's lock as another process would.
func holdLock(t *testing.T, p *project) *sqlite.FileLock {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p.dbPath()), 0o755); err != nil {
		t.Fatal(err)
	}
	l, err := sqlite.AcquireLock(context.Background(), p.dbPath())
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func testErrorSitesCovered(t *testing.T) {
	covered := map[string]bool{}
	for _, c := range errorSiteCases() {
		t.Run(c.name, func(t *testing.T) {
			p := newProject(t)
			e, raw := c.run(t, p)
			checkErrObj(t, e, c.category, c.fields(p), raw)
			if !t.Failed() {
				covered[c.category] = true
			}
		})
	}
	for _, cat := range Categories {
		if cat == CatUsage || cat == CatInternal {
			continue
		}
		if !covered[cat] {
			t.Errorf("no passing error-site case for category %s", cat)
		}
	}
}
