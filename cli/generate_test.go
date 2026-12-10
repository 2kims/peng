package cli

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// runGenerateTo runs `sqlc generate` as a subprocess. If sqlc isn't
// installed in the test environment, the suite skips rather than
// fails — most contributors will have it locally and CI installs it.
func requireSqlc(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("sqlc"); err != nil {
		t.Skip("sqlc not installed on PATH; skipping (this is expected in some CI environments)")
	}
}

func TestRunGenerate_EmptyProject(t *testing.T) {
	requireSqlc(t)
	dir := withTempProject(t, "testmod")
	// init scaffolds .peng/migrations and .peng/seeds (both empty)
	if err := runInitTo(&bytes.Buffer{}, nil); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := runGenerateTo(context.Background(), &buf, nil); err != nil {
		t.Fatalf("generate against empty project: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".peng", "sqlc.yaml")); err != nil {
		t.Errorf("expected sqlc.yaml to be written: %v", err)
	}
	// With no seeds, sqlc is skipped — output should mention the
	// scaffolding writes and the "no seeds" notice.
	for _, want := range []string{"sqlc.yaml", "No seeds"} {
		if !strings.Contains(buf.String(), want) {
			t.Errorf("output missing %q:\n%s", want, buf.String())
		}
	}
}

func TestRunGenerate_WithSeedSucceeds(t *testing.T) {
	requireSqlc(t)
	dir := withTempProject(t, "testmod")
	if err := runInitTo(&bytes.Buffer{}, nil); err != nil {
		t.Fatal(err)
	}
	// Write a minimal migration so sqlc has a schema to validate against.
	if err := os.WriteFile(filepath.Join(dir, ".peng", "migrations", "00000000000001_w.up.sql"),
		[]byte("CREATE TABLE w (id BIGSERIAL PRIMARY KEY);"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".peng", "migrations", "00000000000001_w.down.sql"),
		[]byte("DROP TABLE w;"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := runSeedCreateTo(context.Background(), &bytes.Buffer{}, []string{"--go", "--skip-generate", "demo"}); err != nil {
		t.Fatal(err)
	}

	if err := runGenerateTo(context.Background(), &bytes.Buffer{}, nil); err != nil {
		t.Fatalf("generate with one seed: %v", err)
	}

	// Verify sqlc produced the expected files
	matches, _ := filepath.Glob(filepath.Join(dir, ".peng", "seeds", "*_demo", "query.sql.go"))
	if len(matches) != 1 {
		t.Errorf("expected query.sql.go produced, found %v", matches)
	}
}

// sqliteRebuildMigrations is a schema whose second migration rebuilds
// a table the SQLite way (create new, copy, drop, rename) to add a
// column, which sqlc must follow to the final shape.
var sqliteRebuildMigrations = map[string]string{
	"20260101000000_widgets.up.sql":   "CREATE TABLE widgets (id INTEGER PRIMARY KEY, name TEXT NOT NULL);\n",
	"20260101000000_widgets.down.sql": "DROP TABLE widgets;\n",
	"20260102000000_widgets_price.up.sql": `-- peng:foreign_keys off
CREATE TABLE widgets_new (
    id    INTEGER PRIMARY KEY,
    name  TEXT NOT NULL,
    price INTEGER NOT NULL DEFAULT 0
);
INSERT INTO widgets_new (id, name) SELECT id, name FROM widgets;
DROP TABLE widgets;
ALTER TABLE widgets_new RENAME TO widgets;
`,
	"20260102000000_widgets_price.down.sql": "SELECT 1;\n",
}

func TestRunGenerate_SQLiteTableRebuild(t *testing.T) {
	requireSqlc(t)
	dir := withTempProject(t, "testmod")
	if err := runInitTo(&bytes.Buffer{}, []string{"--dialect=sqlite"}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PENG_DATABASE_URL", "") // generate works offline
	for name, body := range sqliteRebuildMigrations {
		if err := os.WriteFile(filepath.Join(dir, ".peng", "migrations", name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := runSeedCreateTo(context.Background(), &bytes.Buffer{}, []string{"--go", "--skip-generate", "add_widgets"}); err != nil {
		t.Fatal(err)
	}
	seedDirs, _ := filepath.Glob(filepath.Join(dir, ".peng", "seeds", "*_add_widgets"))
	if len(seedDirs) != 1 {
		t.Fatalf("expected 1 seed dir, got %v", seedDirs)
	}
	seedDir := seedDirs[0]
	query := "-- name: CreateWidget :one\nINSERT INTO widgets (name, price) VALUES (?, ?) RETURNING id, name, price;\n"
	if err := os.WriteFile(filepath.Join(seedDir, "query.sql"), []byte(query), 0o644); err != nil {
		t.Fatal(err)
	}
	// A seed body that uses the generated code inside a transaction,
	// as the template's doc comment suggests.
	seedGo := `package add_widgets

import (
	"context"
	"database/sql"
)

func Run(ctx context.Context, db *sql.DB) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := New(tx).CreateWidget(ctx, CreateWidgetParams{Name: "w1", Price: 3}); err != nil {
		return err
	}
	return tx.Commit()
}
`
	if err := os.WriteFile(filepath.Join(seedDir, "seed.go"), []byte(seedGo), 0o644); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	if err := runGenerateTo(context.Background(), &buf, nil); err != nil {
		t.Fatalf("generate: %v\n%s", err, buf.String())
	}

	cfg := readFile(t, filepath.Join(dir, ".peng", "sqlc.yaml"))
	if !strings.Contains(cfg, "engine: sqlite") || strings.Contains(cfg, "sql_package") {
		t.Errorf("sqlc.yaml should use engine: sqlite without sql_package:\n%s", cfg)
	}
	models := readFile(t, filepath.Join(seedDir, "models.go"))
	// The rebuilt table: final columns, and the temporary name gone.
	for _, want := range []string{"type Widget struct", "Price int64"} {
		if !strings.Contains(models, want) {
			t.Errorf("models.go missing %q:\n%s", want, models)
		}
	}
	if strings.Contains(models, "WidgetsNew") {
		t.Errorf("models.go still has the rebuild's temporary table:\n%s", models)
	}
	dbGo := readFile(t, filepath.Join(seedDir, "db.go"))
	if !strings.Contains(dbGo, `"database/sql"`) || strings.Contains(dbGo, "pgx") {
		t.Errorf("db.go should target database/sql:\n%s", dbGo)
	}

	// The generated code and the seed compile together. They import
	// only the standard library, so a throwaway module builds offline.
	mod := t.TempDir()
	if err := os.WriteFile(filepath.Join(mod, "go.mod"), []byte("module seedcheck\n\ngo 1.25\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	goFiles, _ := filepath.Glob(filepath.Join(seedDir, "*.go"))
	for _, f := range goFiles {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(mod, filepath.Base(f)), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command("go", "build", "./...")
	cmd.Dir = mod
	cmd.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("generated sqlite seed does not compile: %v\n%s", err, out)
	}
}
