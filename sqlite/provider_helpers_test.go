package sqlite

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/2kims/peng"
)

// testEnv is a provider test's database file and directories.
type testEnv struct {
	t       *testing.T
	dir     string
	dsn     string
	path    string
	migDir  string
	seedDir string
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	dir := t.TempDir()
	dsn, err := NormalizeDSN(filepath.Join(dir, "app.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	path, err := Path(dsn)
	if err != nil {
		t.Fatal(err)
	}
	e := &testEnv{t: t, dir: dir, dsn: dsn, path: path,
		migDir: filepath.Join(dir, "migrations"), seedDir: filepath.Join(dir, "seeds")}
	for _, d := range []string{e.migDir, e.seedDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return e
}

func (e *testEnv) cfg() peng.Config {
	return peng.Config{Dialect: peng.DialectSQLite, MigrationsDir: e.migDir, SeedsDir: e.seedDir}
}

// provider opens a Provider on the test database; it is closed when
// the test ends.
func (e *testEnv) provider(opts ...Option) *Provider {
	e.t.Helper()
	p, err := NewProvider(e.cfg(), e.dsn, opts...)
	if err != nil {
		e.t.Fatalf("NewProvider: %v", err)
	}
	e.t.Cleanup(p.Close)
	return p
}

// singleConnProvider returns a Provider whose write pool holds exactly
// one connection, so a later query through that pool runs on the very
// connection a migration used. The connection carries a marker, a TEMP
// table, which only that physical connection can see (see
// fkOnSameConn).
func (e *testEnv) singleConnProvider(opts ...Option) *Provider {
	e.t.Helper()
	p := e.provider(opts...)
	db, err := p.openDB(context.Background(), true)
	if err != nil {
		e.t.Fatalf("open provider database: %v", err)
	}
	db.SetMaxOpenConns(1)
	e.exec(db, "CREATE TEMP TABLE conn_marker (x INTEGER)")
	return p
}

// fkOnSameConn returns PRAGMA foreign_keys on a singleConnProvider's
// write connection, failing the test if that connection was replaced
// (its TEMP marker is gone): restoring foreign keys must not be done by
// throwing the connection away.
func (e *testEnv) fkOnSameConn(p *Provider) int64 {
	e.t.Helper()
	if n := e.queryInt(p.wdb, "SELECT COUNT(*) FROM temp.sqlite_schema WHERE name = 'conn_marker'"); n != 1 {
		e.t.Fatal("the migration's connection was replaced: its TEMP marker table is gone")
	}
	return e.fkPragma(p.wdb)
}

func (e *testEnv) writeMigration(version, name, up, down string) {
	e.t.Helper()
	for suffix, body := range map[string]string{".up.sql": up, ".down.sql": down} {
		p := filepath.Join(e.migDir, version+"_"+name+suffix)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			e.t.Fatal(err)
		}
	}
}

// helperDB opens a separate handle on the test database, outside the
// Provider, closed when the test ends.
func (e *testEnv) helperDB() *sql.DB {
	e.t.Helper()
	db, err := Open(context.Background(), e.dsn, true)
	if err != nil {
		e.t.Fatalf("open helper database: %v", err)
	}
	e.t.Cleanup(func() { _ = db.Close() })
	return db
}

func (e *testEnv) queryInt(db interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, query string) int64 {
	e.t.Helper()
	var n int64
	if err := db.QueryRowContext(context.Background(), query).Scan(&n); err != nil {
		e.t.Fatalf("%s: %v", query, err)
	}
	return n
}

func (e *testEnv) exec(db *sql.DB, query string) {
	e.t.Helper()
	if _, err := db.ExecContext(context.Background(), query); err != nil {
		e.t.Fatalf("%s: %v", query, err)
	}
}

// fkPragma returns PRAGMA foreign_keys on db's (only) connection.
func (e *testEnv) fkPragma(db *sql.DB) int64 {
	e.t.Helper()
	return e.queryInt(db, "PRAGMA foreign_keys")
}

func testCtx(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	return ctx
}
