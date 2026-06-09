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
	// init scaffolds .gindog/migrations and .gindog/seeds (both empty)
	if err := runInitTo(&bytes.Buffer{}, nil); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := runGenerateTo(context.Background(), &buf, nil); err != nil {
		t.Fatalf("generate against empty project: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".gindog", "sqlc.yaml")); err != nil {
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
	if err := os.WriteFile(filepath.Join(dir, ".gindog", "migrations", "00000000000001_w.up.sql"),
		[]byte("CREATE TABLE w (id BIGSERIAL PRIMARY KEY);"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".gindog", "migrations", "00000000000001_w.down.sql"),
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
	matches, _ := filepath.Glob(filepath.Join(dir, ".gindog", "seeds", "*_demo", "query.sql.go"))
	if len(matches) != 1 {
		t.Errorf("expected query.sql.go produced, found %v", matches)
	}
}
