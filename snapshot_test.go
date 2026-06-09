package gindog

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSnapshot_WriteAndReadRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "schema.sql")

	original := &Snapshot{
		Dialect:     DialectPostgres,
		HeadVersion: "20260604010000",
		DumpedAt:    time.Date(2026, 6, 4, 12, 0, 0, 0, time.UTC),
		DBVersion:   "PostgreSQL 16.4 on x86_64-pc-linux-gnu",
		SQL:         "CREATE TABLE widgets (id BIGSERIAL PRIMARY KEY);\n",
	}
	if err := original.WriteTo(path); err != nil {
		t.Fatal(err)
	}

	loaded, err := ReadSnapshot(path)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Dialect != original.Dialect {
		t.Errorf("Dialect = %q, want %q", loaded.Dialect, original.Dialect)
	}
	if loaded.HeadVersion != original.HeadVersion {
		t.Errorf("HeadVersion = %q, want %q", loaded.HeadVersion, original.HeadVersion)
	}
	if !loaded.DumpedAt.Equal(original.DumpedAt) {
		t.Errorf("DumpedAt = %v, want %v", loaded.DumpedAt, original.DumpedAt)
	}
	if loaded.DBVersion != original.DBVersion {
		t.Errorf("DBVersion = %q, want %q", loaded.DBVersion, original.DBVersion)
	}
	if !strings.Contains(loaded.SQL, "CREATE TABLE widgets") {
		t.Errorf("SQL body lost: %q", loaded.SQL)
	}
}

func TestSnapshot_FileContainsGindogHeader(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "schema.sql")
	snap := &Snapshot{
		Dialect:     DialectPostgres,
		HeadVersion: "v1",
		DumpedAt:    time.Now(),
		SQL:         "SELECT 1;\n",
	}
	if err := snap.WriteTo(path); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"gindog:snapshot", "gindog:dialect", "gindog:head_version", "schema snapshot, NOT a migration"} {
		if !strings.Contains(string(body), want) {
			t.Errorf("snapshot missing %q in header:\n%s", want, body)
		}
	}
}

func TestReadSnapshot_ErrorsOnMissingHeader(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "bad.sql")
	if err := os.WriteFile(path, []byte("CREATE TABLE x (id INT);\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := ReadSnapshot(path)
	if err == nil {
		t.Fatal("expected error for snapshot missing gindog: header")
	}
}
