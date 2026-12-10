package conformance

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/2kims/peng"
	"github.com/2kims/peng/sqlite"
)

// *sqlite.Provider must satisfy the frozen Provider interface.
var _ Provider = (*sqlite.Provider)(nil)

// TestConformanceSQLite runs the conformance suite against SQLite.
// Each case gets its own database file in a temporary directory; no
// Docker is needed, so this runs in the plain unit-test build.
func TestConformanceSQLite(t *testing.T) {
	Run(t, newSQLiteHelpers().dialect())
}

// sqliteHelperTimeout bounds each helper statement.
const sqliteHelperTimeout = 30 * time.Second

// sqliteHelpers holds the helper connections the Dialect's Exec,
// QueryInt and TableExists use, one *sql.DB per database, opened
// outside peng with the same normalized DSN.
type sqliteHelpers struct {
	mu  sync.Mutex
	dbs map[string]*sql.DB
}

func newSQLiteHelpers() *sqliteHelpers { return &sqliteHelpers{dbs: map[string]*sql.DB{}} }

func (h *sqliteHelpers) dialect() Dialect {
	return Dialect{
		Name: peng.DialectSQLite,
		// The database file is not created: a missing file is an empty
		// database (design decision D6), and the first write creates
		// it.
		NewDatabase: func(tb testing.TB) string {
			tb.Helper()
			path := filepath.Join(tb.TempDir(), "conformance.db")
			// Like the Postgres dialect's CREATE DATABASE, setup makes
			// the database exist (empty): an empty file is an empty
			// SQLite database. Ad-hoc SQL on a file that does not exist
			// yet is an error.
			if err := os.WriteFile(path, nil, 0o644); err != nil {
				tb.Fatalf("create empty database file: %v", err)
			}
			dsn, err := sqlite.NormalizeDSN(path, "")
			if err != nil {
				tb.Fatalf("normalize DSN: %v", err)
			}
			tb.Cleanup(func() { h.close(tb, dsn) })
			return dsn
		},
		Open: func(tb testing.TB, dsn string, cfg peng.Config, runner peng.SeedRunner) Provider {
			tb.Helper()
			var opts []sqlite.Option
			if runner != nil {
				opts = append(opts, sqlite.WithSeedRunner(runner))
			}
			p, err := sqlite.NewProvider(cfg, dsn, opts...)
			if err != nil {
				tb.Fatalf("sqlite.NewProvider: %v", err)
			}
			tb.Cleanup(p.Close)
			return p
		},
		Exec: func(tb testing.TB, dsn, query string) {
			tb.Helper()
			ctx, cancel := context.WithTimeout(context.Background(), sqliteHelperTimeout)
			defer cancel()
			if _, err := h.db(tb, dsn).ExecContext(ctx, query); err != nil {
				tb.Fatalf("exec %q: %v", query, err)
			}
		},
		QueryInt: func(tb testing.TB, dsn, query string) int64 {
			tb.Helper()
			ctx, cancel := context.WithTimeout(context.Background(), sqliteHelperTimeout)
			defer cancel()
			var n int64
			if err := h.db(tb, dsn).QueryRowContext(ctx, query).Scan(&n); err != nil {
				tb.Fatalf("query %q: %v", query, err)
			}
			return n
		},
		TableExists: func(tb testing.TB, dsn, table string) bool {
			tb.Helper()
			path, err := sqlite.Path(dsn)
			if err != nil {
				tb.Fatalf("database path: %v", err)
			}
			// Asking must not create the database.
			if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
				return false
			}
			ctx, cancel := context.WithTimeout(context.Background(), sqliteHelperTimeout)
			defer cancel()
			var n int64
			err = h.db(tb, dsn).QueryRowContext(ctx,
				"SELECT COUNT(*) FROM main.sqlite_schema WHERE type = 'table' AND name = ?", table).Scan(&n)
			if err != nil {
				tb.Fatalf("table exists %q: %v", table, err)
			}
			return n > 0
		},
	}
}

// db returns the helper handle for dsn, opening (and creating) the
// database on first use.
func (h *sqliteHelpers) db(tb testing.TB, dsn string) *sql.DB {
	tb.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	if db, ok := h.dbs[dsn]; ok {
		return db
	}
	ctx, cancel := context.WithTimeout(context.Background(), sqliteHelperTimeout)
	defer cancel()
	db, err := sqlite.Open(ctx, dsn, true)
	if err != nil {
		tb.Fatalf("open helper database: %v", err)
	}
	h.dbs[dsn] = db
	return db
}

func (h *sqliteHelpers) close(tb testing.TB, dsn string) {
	h.mu.Lock()
	db, ok := h.dbs[dsn]
	delete(h.dbs, dsn)
	h.mu.Unlock()
	if ok {
		if err := db.Close(); err != nil {
			tb.Errorf("close helper database: %v", err)
		}
	}
}
