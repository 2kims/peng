package cli

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/2kims/peng"
	"github.com/2kims/peng/sqlite"
)

func TestOpenProvider_SQLiteNotYetAvailable(t *testing.T) {
	dsn, err := sqlite.NormalizeDSN(filepath.Join(t.TempDir(), "app.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	p, err := openProvider(context.Background(), &fileConfig{Dialect: peng.DialectSQLite, DatabaseURL: dsn})
	if err == nil || !strings.Contains(err.Error(), "sqlite provider is not available yet") {
		t.Fatalf("expected the not-available error, got %v", err)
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
