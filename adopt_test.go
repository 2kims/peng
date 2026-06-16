package peng

import (
	"os"
	"path/filepath"
	"testing"
)

// write is a tiny helper to drop a file into dir.
func write(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestScanSource_GolangMigrate(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "0001_create_users.up.sql", "CREATE TABLE users (id int);\n")
	write(t, dir, "0001_create_users.down.sql", "DROP TABLE users;\n")
	write(t, dir, "0002_add_email.up.sql", "ALTER TABLE users ADD email text;\n")
	write(t, dir, "0002_add_email.down.sql", "ALTER TABLE users DROP email;\n")

	scan, err := ScanSource(dir)
	if err != nil {
		t.Fatal(err)
	}
	if scan.Format != FormatGolangMigrate {
		t.Fatalf("format = %s, want golang-migrate", scan.Format)
	}
	if !scan.Importable() {
		t.Fatalf("expected importable scan, skipped=%v", scan.Skipped)
	}
	if len(scan.Migrations) != 2 {
		t.Fatalf("got %d migrations, want 2", len(scan.Migrations))
	}
	// Sorted by version ascending.
	if scan.Migrations[0].Version != "0001" || scan.Migrations[1].Version != "0002" {
		t.Fatalf("unexpected version order: %q, %q", scan.Migrations[0].Version, scan.Migrations[1].Version)
	}
	if scan.Migrations[0].Name != "create_users" {
		t.Fatalf("name = %q, want create_users", scan.Migrations[0].Name)
	}
	if scan.Migrations[0].UpSQL != "CREATE TABLE users (id int);\n" {
		t.Fatalf("unexpected up SQL: %q", scan.Migrations[0].UpSQL)
	}
}

func TestScanSource_GolangMigrate_MissingDownIsNonFatal(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "0001_init.up.sql", "CREATE TABLE t (id int);\n")
	// no down file

	scan, err := ScanSource(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !scan.Importable() {
		t.Fatalf("missing down should be non-fatal; skipped=%v", scan.Skipped)
	}
	if len(scan.Skipped) != 1 || scan.Skipped[0].Fatal {
		t.Fatalf("want one non-fatal note, got %+v", scan.Skipped)
	}
	if scan.Migrations[0].DownSQL == "" {
		t.Fatalf("expected synthesized down body")
	}
}

func TestScanSource_GolangMigrate_MissingUpIsFatal(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "0001_init.down.sql", "DROP TABLE t;\n")

	scan, err := ScanSource(dir)
	if err != nil {
		t.Fatal(err)
	}
	if scan.Importable() {
		t.Fatalf("missing up should be fatal")
	}
	if len(scan.Skipped) != 1 || !scan.Skipped[0].Fatal {
		t.Fatalf("want one fatal note, got %+v", scan.Skipped)
	}
}

func TestScanSource_Goose(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "20230101120000_create_users.sql", `-- +goose Up
-- +goose StatementBegin
CREATE TABLE users (id int);
-- +goose StatementEnd
CREATE INDEX users_id_idx ON users (id);

-- +goose Down
DROP TABLE users;
`)

	scan, err := ScanSource(dir)
	if err != nil {
		t.Fatal(err)
	}
	if scan.Format != FormatGoose {
		t.Fatalf("format = %s, want goose", scan.Format)
	}
	if !scan.Importable() {
		t.Fatalf("expected importable, skipped=%v", scan.Skipped)
	}
	m := scan.Migrations[0]
	if m.Version != "20230101120000" || m.Name != "create_users" {
		t.Fatalf("unexpected version/name: %q %q", m.Version, m.Name)
	}
	// StatementBegin/End stripped, both statements retained.
	wantUp := "CREATE TABLE users (id int);\nCREATE INDEX users_id_idx ON users (id);\n"
	if m.UpSQL != wantUp {
		t.Fatalf("up SQL =\n%q\nwant\n%q", m.UpSQL, wantUp)
	}
	if m.DownSQL != "DROP TABLE users;\n" {
		t.Fatalf("down SQL = %q", m.DownSQL)
	}
}

func TestScanSource_Goose_NoTransactionIsFatal(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "20230101120000_concurrent_idx.sql", `-- +goose NO TRANSACTION
-- +goose Up
CREATE INDEX CONCURRENTLY idx ON t (c);
-- +goose Down
DROP INDEX idx;
`)

	scan, err := ScanSource(dir)
	if err != nil {
		t.Fatal(err)
	}
	if scan.Importable() {
		t.Fatalf("NO TRANSACTION should be fatal")
	}
	if len(scan.Skipped) != 1 || !scan.Skipped[0].Fatal {
		t.Fatalf("want one fatal note, got %+v", scan.Skipped)
	}
}

func TestScanSource_Goose_GoMigrationIsFatal(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "20230101120000_seed_data.go", "package migrations\n")
	// A valid SQL migration alongside it should still be parsed, but the
	// folder as a whole is not importable.
	write(t, dir, "20230101120001_users.sql", "-- +goose Up\nCREATE TABLE u (id int);\n-- +goose Down\nDROP TABLE u;\n")

	scan, err := ScanSource(dir)
	if err != nil {
		t.Fatal(err)
	}
	if scan.Format != FormatGoose {
		t.Fatalf("format = %s, want goose", scan.Format)
	}
	if scan.Importable() {
		t.Fatalf("a Go migration should make the folder un-importable")
	}
	var sawFatal bool
	for _, s := range scan.Skipped {
		if s.Fatal {
			sawFatal = true
		}
	}
	if !sawFatal {
		t.Fatalf("expected a fatal skip for the .go file, got %+v", scan.Skipped)
	}
}

func TestScanSource_Unknown(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "README.md", "# not migrations\n")
	write(t, dir, "schema.sql", "CREATE TABLE t (id int);\n") // no version prefix

	scan, err := ScanSource(dir)
	if err != nil {
		t.Fatal(err)
	}
	if scan.Format != FormatUnknown {
		t.Fatalf("format = %s, want unknown", scan.Format)
	}
	if scan.Importable() {
		t.Fatalf("unknown format must not be importable")
	}
}

func TestScanSource_MissingDir(t *testing.T) {
	if _, err := ScanSource(filepath.Join(t.TempDir(), "does-not-exist")); err == nil {
		t.Fatalf("expected error for missing source dir")
	}
}

func TestSanitizeMigrationName(t *testing.T) {
	cases := map[string]string{
		"create_users": "create_users",
		"add-email":    "add_email",
		"fix bug #42":  "fix_bug__42",
		"":             "migration",
	}
	for in, want := range cases {
		if got := sanitizeMigrationName(in); got != want {
			t.Errorf("sanitizeMigrationName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestWriteMigrationPair_PreservesVersionAndRoundTrips(t *testing.T) {
	dir := t.TempDir()
	in := Migration{
		Version: "0007",
		Name:    "add_index",
		UpSQL:   "CREATE INDEX i ON t (c);\n",
		DownSQL: "DROP INDEX i;\n",
	}
	out, err := WriteMigrationPair(dir, in)
	if err != nil {
		t.Fatal(err)
	}
	if out.UpPath != filepath.Join(dir, "0007_add_index.up.sql") {
		t.Fatalf("unexpected up path: %s", out.UpPath)
	}

	// CollectMigrations should pair them back up cleanly.
	got, err := CollectMigrations(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Version != "0007" || got[0].UpSQL != in.UpSQL {
		t.Fatalf("round-trip mismatch: %+v", got)
	}
}
