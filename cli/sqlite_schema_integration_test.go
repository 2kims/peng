package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/2kims/peng"
	"github.com/2kims/peng/sqlite"
)

// initSQLiteProject scaffolds a SQLite project in a temp directory
// (the working directory for the rest of the test) whose database is
// data/app.db, and returns the project root and the migrations dir.
func initSQLiteProject(t *testing.T) (root, migDir string) {
	t.Helper()
	root = withTempProject(t, "example.com/sqliteschema")
	t.Setenv("PENG_DATABASE_URL", "sqlite:data/app.db")
	for _, v := range []string{"TMPDIR", "TMP", "TEMP"} {
		t.Setenv(v, filepath.Join(root, "tmp"))
	}
	if err := os.MkdirAll(filepath.Join(root, "tmp"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := runInitTo(&bytes.Buffer{}, []string{"--dialect=sqlite"}); err != nil {
		t.Fatalf("init: %v", err)
	}
	cfg, err := loadFileConfig(defaultConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Dialect != peng.DialectSQLite {
		t.Fatalf("dialect = %q", cfg.Dialect)
	}
	cfg.applyDefaults()
	return root, cfg.MigrationsDir
}

func writeSQLiteMigration(t *testing.T, migDir, version, name, up string) {
	t.Helper()
	files := map[string]string{
		version + "_" + name + ".up.sql":   up,
		version + "_" + name + ".down.sql": "SELECT 1;\n",
	}
	for f, body := range files {
		if err := os.WriteFile(filepath.Join(migDir, f), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func dumpSQLiteFile(t *testing.T, path string) string {
	t.Helper()
	dsn, err := sqlite.NormalizeDSN(path, "")
	if err != nil {
		t.Fatal(err)
	}
	db, err := sqlite.Open(context.Background(), dsn, false)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer db.Close()
	dump, err := sqlite.DumpSchema(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	return dump
}

func sha256File(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func assertNoTempLeftovers(t *testing.T, root string) {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(root, "tmp"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) > 0 {
		t.Fatalf("scratch files left in the temp dir: %d entries, first %s", len(entries), entries[0].Name())
	}
}

func TestSQLite_SquashRoundTrip(t *testing.T) {
	ctx := context.Background()
	root, migDir := initSQLiteProject(t)
	writeSQLiteMigration(t, migDir, "20260101000001", "widgets",
		"CREATE TABLE widgets (\n  id INTEGER PRIMARY KEY AUTOINCREMENT,\n  name TEXT NOT NULL UNIQUE\n);\nINSERT INTO widgets (name) VALUES ('seeded');\n")
	writeSQLiteMigration(t, migDir, "20260101000002", "gadgets",
		"CREATE TABLE gadgets (id INTEGER PRIMARY KEY, widget_id INTEGER NOT NULL REFERENCES widgets(id) ON DELETE CASCADE);\nCREATE INDEX gadgets_widget_idx ON gadgets(widget_id);\n")
	writeSQLiteMigration(t, migDir, "20260101000003", "views",
		"ALTER TABLE widgets ADD COLUMN note TEXT;\nCREATE VIEW widget_names AS SELECT name FROM widgets;\n"+
			"CREATE TRIGGER widgets_note AFTER INSERT ON widgets BEGIN\n  UPDATE widgets SET note = 'new' WHERE id = NEW.id;\nEND;\n")

	var out bytes.Buffer
	if err := runUpTo(ctx, &out, strings.NewReader(""), []string{"--no-preview"}); err != nil {
		t.Fatalf("up: %v\n%s", err, out.String())
	}
	livePath := filepath.Join(root, "data", "app.db")
	original := dumpSQLiteFile(t, livePath)
	for _, want := range []string{"CREATE TABLE widgets", "CREATE TABLE gadgets", "CREATE INDEX gadgets_widget_idx", "CREATE VIEW widget_names", "CREATE TRIGGER widgets_note"} {
		if !strings.Contains(original, want) {
			t.Fatalf("original schema lacks %q:\n%s", want, original)
		}
	}

	// squash create, with the full schema drift check against a
	// scratch database (SchemaDiff).
	out.Reset()
	if err := runSquashCreateTo(ctx, &out, strings.NewReader(""), []string{"--confirm", "--scratch-dsn", "sqlite:data/squash-check.db"}); err != nil {
		t.Fatalf("squash create: %v\n%s", err, out.String())
	}
	migs, err := peng.CollectMigrations(migDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(migs) != 1 {
		t.Fatalf("after squash create: %d active migrations, want 1", len(migs))
	}
	baseline := migs[0]
	if strings.TrimRight(baseline.UpSQL, "\n") != strings.TrimRight(original, "\n") {
		t.Fatalf("baseline is not the live schema dump\n--- dump\n%s\n--- baseline\n%s", original, baseline.UpSQL)
	}
	archived, _ := filepath.Glob(filepath.Join(migDir, "archive", "*", "*.sql"))
	if len(archived) != 6 {
		t.Fatalf("archived %d files, want 6: %v", len(archived), archived)
	}

	// Before mark-applied the old rows are orphans.
	out.Reset()
	if err := runDriftTo(ctx, &out, nil); err == nil {
		t.Fatalf("drift before mark-applied should report orphans:\n%s", out.String())
	}

	out.Reset()
	if err := runSquashMarkAppliedTo(ctx, &out, strings.NewReader(""), []string{"--confirm"}); err != nil {
		t.Fatalf("squash mark-applied: %v\n%s", err, out.String())
	}
	out.Reset()
	if err := runDriftTo(ctx, &out, nil); err != nil {
		t.Fatalf("drift after squash: %v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "No drift detected") {
		t.Fatalf("drift output:\n%s", out.String())
	}
	if got := dumpSQLiteFile(t, livePath); got != original {
		t.Fatalf("squash changed the live schema\n--- before\n%s\n--- after\n%s", original, got)
	}

	// A fresh database built from the squashed baseline has the same
	// schema.
	t.Setenv("PENG_DATABASE_URL", "sqlite:data/fresh.db")
	out.Reset()
	if err := runUpTo(ctx, &out, strings.NewReader(""), []string{"--no-preview"}); err != nil {
		t.Fatalf("up on a fresh database: %v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), baseline.Version+"_"+baseline.Name) {
		t.Fatalf("up did not apply the baseline:\n%s", out.String())
	}
	if got := dumpSQLiteFile(t, filepath.Join(root, "data", "fresh.db")); got != original {
		t.Fatalf("fresh database differs from the original\n--- original\n%s\n--- fresh\n%s", original, got)
	}
	out.Reset()
	if err := runDriftTo(ctx, &out, nil); err != nil {
		t.Fatalf("drift on the fresh database: %v\n%s", err, out.String())
	}
	assertNoTempLeftovers(t, root)
}

func TestSQLite_SchemaPreviewCommand(t *testing.T) {
	ctx := context.Background()
	root, migDir := initSQLiteProject(t)
	writeSQLiteMigration(t, migDir, "20260101000001", "widgets",
		"CREATE TABLE widgets (id INTEGER PRIMARY KEY, name TEXT NOT NULL);\nINSERT INTO widgets (name) VALUES ('w');\n")
	var out bytes.Buffer
	if err := runUpTo(ctx, &out, strings.NewReader(""), []string{"--no-preview"}); err != nil {
		t.Fatalf("up: %v\n%s", err, out.String())
	}
	writeSQLiteMigration(t, migDir, "20260101000002", "gadgets",
		"CREATE TABLE gadgets (\n  id INTEGER PRIMARY KEY,\n  widget_id INTEGER REFERENCES widgets(id)\n);\n")

	livePath := filepath.Join(root, "data", "app.db")
	before := sha256File(t, livePath)

	out.Reset()
	if err := runSchemaPreviewTo(ctx, &out, nil); err != nil {
		t.Fatalf("schema preview: %v\n%s", err, out.String())
	}
	got := out.String()
	for _, want := range []string{"--- before (live)", "+++ after (live + pending)", "+CREATE TABLE gadgets (", "+  widget_id INTEGER REFERENCES widgets(id)"} {
		if !strings.Contains(got, want) {
			t.Errorf("preview output missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "+CREATE TABLE widgets") {
		t.Errorf("the applied migration is shown as pending:\n%s", got)
	}

	if after := sha256File(t, livePath); after != before {
		t.Fatal("schema preview changed the live database file")
	}
	// The pending migration is still pending.
	out.Reset()
	if err := runStatusTo(ctx, &out, nil); err != nil {
		t.Fatalf("status: %v", err)
	}
	if !strings.Contains(out.String(), "2 migration(s) — 1 applied, 1 pending") {
		t.Fatalf("status after preview should have exactly one applied migration:\n%s", out.String())
	}
	assertNoTempLeftovers(t, root)

	// With --scratch-dsn the preview runs on that file instead.
	out.Reset()
	if err := runSchemaPreviewTo(ctx, &out, []string{"--scratch-dsn", "sqlite:data/preview.db"}); err != nil {
		t.Fatalf("schema preview --scratch-dsn: %v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "+CREATE TABLE gadgets (") {
		t.Fatalf("preview with --scratch-dsn:\n%s", out.String())
	}
	if sha256File(t, livePath) != before {
		t.Fatal("schema preview --scratch-dsn changed the live database file")
	}
}
