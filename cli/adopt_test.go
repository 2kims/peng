package cli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writePengYAML drops a minimal .peng/peng.yaml into the cwd so
// loadFileConfig succeeds. The database_url is never connected to in
// these tests (they assert on the pre-DB code paths).
func writePengYAML(t *testing.T) {
	t.Helper()
	if err := os.MkdirAll(".peng", 0o755); err != nil {
		t.Fatal(err)
	}
	body := "dialect: postgres\ndatabase_url: postgres://localhost:5432/unused\n"
	if err := os.WriteFile(filepath.Join(".peng", "peng.yaml"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestRunAdopt_InvalidMode(t *testing.T) {
	withTempProject(t, "m")
	writePengYAML(t)

	err := runAdoptTo(context.Background(), &bytes.Buffer{}, strings.NewReader(""), []string{"--mode=bogus"})
	if err == nil || !strings.Contains(err.Error(), "invalid --mode") {
		t.Fatalf("want invalid-mode error, got %v", err)
	}
}

func TestRunAdopt_RequiresSource(t *testing.T) {
	withTempProject(t, "m")
	writePengYAML(t)

	err := runAdoptTo(context.Background(), &bytes.Buffer{}, strings.NewReader(""), nil)
	if err == nil || !strings.Contains(err.Error(), "source migrations directory is required") {
		t.Fatalf("want source-required error, got %v", err)
	}
}

func TestRunAdopt_RefusesNonEmptyMigrationsDir(t *testing.T) {
	dir := withTempProject(t, "m")
	writePengYAML(t)
	// An existing peng migration makes the project non-fresh.
	migDir := filepath.Join(dir, ".peng", "migrations")
	if err := os.MkdirAll(migDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(migDir, "0001_x.up.sql"), []byte("SELECT 1;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(migDir, "0001_x.down.sql"), []byte("SELECT 1;\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	err := runAdoptTo(context.Background(), &bytes.Buffer{}, strings.NewReader(""), []string{"./somewhere"})
	if err == nil || !strings.Contains(err.Error(), "already contains") {
		t.Fatalf("want non-fresh guard error, got %v", err)
	}
}

func TestRunAdopt_ImportModeRejectsIncompatibleSource(t *testing.T) {
	dir := withTempProject(t, "m")
	writePengYAML(t)

	// A source folder peng can't recognize.
	src := filepath.Join(dir, "legacy")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "notes.txt"), []byte("hi\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	err := runAdoptTo(context.Background(), &buf, strings.NewReader(""), []string{"--mode=import", src})
	if err == nil || !strings.Contains(err.Error(), "not cleanly importable") {
		t.Fatalf("want import-mode rejection, got %v", err)
	}
	// The scan report should have been printed before failing.
	if !strings.Contains(buf.String(), "format:") {
		t.Fatalf("expected scan report in output, got:\n%s", buf.String())
	}
}
