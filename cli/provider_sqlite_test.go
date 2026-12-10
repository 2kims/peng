package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/2kims/peng"
	"github.com/2kims/peng/sqlite"
)

func TestOpenProvider_SQLiteOpensLazily(t *testing.T) {
	root := t.TempDir()
	dbPath := filepath.Join(root, "data", "app.db")
	dsn, err := sqlite.NormalizeDSN(dbPath, "")
	if err != nil {
		t.Fatal(err)
	}
	migDir := filepath.Join(root, "migrations")
	if err := os.MkdirAll(migDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"20260101000001_init.up.sql", "20260101000001_init.down.sql"} {
		if err := os.WriteFile(filepath.Join(migDir, f), []byte("SELECT 1;\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	p, err := openProvider(context.Background(), &fileConfig{
		Dialect:       peng.DialectSQLite,
		DatabaseURL:   dsn,
		MigrationsDir: migDir,
		SeedsDir:      filepath.Join(root, "seeds"),
	})
	if err != nil {
		t.Fatalf("openProvider: %v", err)
	}
	defer p.Close()
	sp, ok := p.(*sqlite.Provider)
	if !ok {
		t.Fatalf("openProvider returned %T, want *sqlite.Provider", p)
	}
	if sp.DSN() != dsn {
		t.Fatalf("provider DSN = %q, want the normalized DSN %q unchanged", sp.DSN(), dsn)
	}

	// Opening does not create the database, nor does a read-only call.
	if _, err := os.Stat(filepath.Dir(dbPath)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("openProvider created %s (err %v)", filepath.Dir(dbPath), err)
	}
	st, err := p.Status(context.Background())
	if err != nil {
		t.Fatalf("Status on a missing database: %v", err)
	}
	if len(st) != 1 || st[0].Applied {
		t.Fatalf("Status = %+v, want one pending migration", st)
	}
	if _, err := os.Stat(dbPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Status created the database (err %v)", err)
	}

	// The provider offers what the CLI's commands look for.
	if _, ok := p.(driftProvider); !ok {
		t.Error("sqlite provider does not implement drift")
	}
	if _, ok := p.(queryRunProvider); !ok {
		t.Error("sqlite provider does not implement query run")
	}
	if _, ok := p.(adoptProvider); !ok {
		t.Error("sqlite provider does not implement MarkApplied")
	}
	if _, ok := p.(schemaDumpProvider); !ok {
		t.Error("sqlite provider does not implement SchemaDump")
	}
	if d, ok := p.(peng.Describer); !ok || d.Dialect() != peng.DialectSQLite {
		t.Error("sqlite provider does not describe itself as sqlite")
	}

	// The first write creates it.
	applied, err := p.Up(context.Background())
	if err != nil || len(applied) != 1 {
		t.Fatalf("Up = %v, %v", applied, err)
	}
	if _, err := os.Stat(dbPath); err != nil {
		t.Fatalf("Up did not create the database: %v", err)
	}
}

func TestOpenProvider_SQLiteRejectsUnnormalizableDSN(t *testing.T) {
	p, err := openProvider(context.Background(), &fileConfig{Dialect: peng.DialectSQLite, DatabaseURL: ":memory:"})
	if err == nil || !strings.Contains(err.Error(), "in-memory") {
		t.Fatalf("expected the in-memory rejection, got %v", err)
	}
	if p != nil {
		t.Fatalf("expected no provider, got %T", p)
	}
}

func TestOpenProvider_UnknownDialect(t *testing.T) {
	_, err := openProvider(context.Background(), &fileConfig{Dialect: "mysql", DatabaseURL: "mysql://x"})
	if err == nil || !strings.Contains(err.Error(), `no provider registered for dialect "mysql"`) {
		t.Fatalf("expected unknown-dialect error, got %v", err)
	}
}
