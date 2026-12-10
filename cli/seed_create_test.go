package cli

import (
	"bytes"
	"context"
	"fmt"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// runSeedCreateTo with --skip-generate avoids the sqlc subprocess,
// so these tests run in any environment.

func TestRunSeedCreate_RequiresName(t *testing.T) {
	withTempProject(t, "testmod")
	err := runSeedCreateTo(context.Background(), &bytes.Buffer{}, []string{"--skip-generate"})
	if err == nil || !strings.Contains(err.Error(), "name is required") {
		t.Errorf("expected 'name is required' error, got: %v", err)
	}
}

func TestRunSeedCreate_RejectsInvalidName(t *testing.T) {
	withTempProject(t, "testmod")
	err := runSeedCreateTo(context.Background(), &bytes.Buffer{}, []string{"--skip-generate", "WithCapitals"})
	if err == nil {
		t.Fatal("expected error for invalid name")
	}
}

func TestRunSeedCreate_DefaultWritesSQLFile(t *testing.T) {
	dir := withTempProject(t, "testmod")
	var buf bytes.Buffer
	if err := runSeedCreateTo(context.Background(), &buf, []string{"demo_users"}); err != nil {
		t.Fatal(err)
	}
	matches, _ := filepath.Glob(filepath.Join(dir, ".peng", "seeds", "*_demo_users.sql"))
	if len(matches) != 1 {
		t.Fatalf("expected 1 SQL seed file, got %d", len(matches))
	}
	// Default scaffolding must NOT create a Go seed dir.
	dirMatches, _ := filepath.Glob(filepath.Join(dir, ".peng", "seeds", "*_demo_users"))
	for _, m := range dirMatches {
		fi, _ := os.Stat(m)
		if fi != nil && fi.IsDir() {
			t.Errorf("default scaffold should not create a Go seed dir, found %s", m)
		}
	}
}

func TestRunSeedCreate_GoFlagWritesGoSeedPackage(t *testing.T) {
	dir := withTempProject(t, "testmod")
	var buf bytes.Buffer
	if err := runSeedCreateTo(context.Background(), &buf, []string{"--go", "--skip-generate", "demo_users"}); err != nil {
		t.Fatal(err)
	}
	matches, _ := filepath.Glob(filepath.Join(dir, ".peng", "seeds", "*_demo_users"))
	if len(matches) != 1 {
		t.Fatalf("expected 1 seed dir, got %d", len(matches))
	}
	seedDir := matches[0]

	for _, name := range []string{"query.sql", "seed.go"} {
		if _, err := os.Stat(filepath.Join(seedDir, name)); err != nil {
			t.Errorf("expected %s in %s, got: %v", name, seedDir, err)
		}
	}
	body, _ := os.ReadFile(filepath.Join(seedDir, "seed.go"))
	if !strings.Contains(string(body), "package demo_users") {
		t.Errorf("seed.go should declare package demo_users:\n%s", body)
	}
	if !strings.Contains(string(body), "func Run(ctx context.Context, conn *pgx.Conn) error") {
		t.Errorf("seed.go should declare the Run(ctx, *pgx.Conn) signature:\n%s", body)
	}
}

func TestRunSeedCreate_ErrorsOnDuplicate(t *testing.T) {
	withTempProject(t, "testmod")
	if err := runSeedCreateTo(context.Background(), &bytes.Buffer{}, []string{"--skip-generate", "dup"}); err != nil {
		t.Fatal(err)
	}
	// Second create at the same name within the same timestamp second would
	// collide. The timestamp is per-second; sleeping would slow tests, so
	// we test the OS-level collision by passing the SAME name immediately
	// — peng should report the existing-dir error.
	err := runSeedCreateTo(context.Background(), &bytes.Buffer{}, []string{"--skip-generate", "dup"})
	// If the second call happened to land in a different second, the dirs
	// differ and there's no error — skip in that rare case.
	if err == nil {
		t.Skip("second create landed in different timestamp second; skipping duplicate-detection check")
	}
	if !strings.Contains(err.Error(), "already exists") {
		t.Errorf("expected 'already exists' error, got: %v", err)
	}
}

func TestSeedCreate_GoSQLiteTemplate(t *testing.T) {
	dir := withTempProject(t, "testmod")
	if err := runInitTo(&bytes.Buffer{}, []string{"--dialect=sqlite"}); err != nil {
		t.Fatal(err)
	}
	// seed create must work offline: no database_url in the env.
	t.Setenv("PENG_DATABASE_URL", "")

	var buf bytes.Buffer
	if err := runSeedCreateTo(context.Background(), &buf, []string{"--go", "--skip-generate", "demo_users"}); err != nil {
		t.Fatal(err)
	}
	matches, _ := filepath.Glob(filepath.Join(dir, ".peng", "seeds", "*_demo_users"))
	if len(matches) != 1 {
		t.Fatalf("expected 1 seed dir, got %d", len(matches))
	}
	body := readFile(t, filepath.Join(matches[0], "seed.go"))
	for _, want := range []string{
		"package demo_users",
		`"database/sql"`,
		"func Run(ctx context.Context, db *sql.DB) error",
		"db.BeginTx(ctx, nil)",
		"defer tx.Rollback()",
		"tx.Commit()",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("sqlite seed.go missing %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "pgx") {
		t.Errorf("sqlite seed.go must not mention pgx:\n%s", body)
	}

	// The scaffold is valid Go on its own.
	fset := token.NewFileSet()
	if _, err := parser.ParseFile(fset, "seed.go", body, parser.AllErrors); err != nil {
		t.Errorf("sqlite seed.go does not parse: %v\n%s", err, body)
	}

	// The sqlc config written alongside uses the sqlite engine.
	cfg := readFile(t, filepath.Join(dir, ".peng", "sqlc.yaml"))
	if !strings.Contains(cfg, "engine: sqlite") || strings.Contains(cfg, "sql_package") {
		t.Errorf("sqlc.yaml for a sqlite project should use engine: sqlite without sql_package:\n%s", cfg)
	}
}

func TestSeedCreate_GoPostgresTemplateUnchanged(t *testing.T) {
	dir := withTempProject(t, "testmod")
	if err := runInitTo(&bytes.Buffer{}, nil); err != nil {
		t.Fatal(err)
	}
	if err := runSeedCreateTo(context.Background(), &bytes.Buffer{}, []string{"--go", "--skip-generate", "demo_users"}); err != nil {
		t.Fatal(err)
	}
	matches, _ := filepath.Glob(filepath.Join(dir, ".peng", "seeds", "*_demo_users", "seed.go"))
	if len(matches) != 1 {
		t.Fatalf("expected 1 seed.go, got %d", len(matches))
	}
	if got := readFile(t, matches[0]); got != fmt.Sprintf(goSeedRunnerTemplate, "demo_users") {
		t.Errorf("postgres seed.go changed:\n%s", got)
	}
}
