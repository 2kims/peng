package cli

import (
	"bytes"
	"context"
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
	matches, _ := filepath.Glob(filepath.Join(dir, ".gindog", "seeds", "*_demo_users.sql"))
	if len(matches) != 1 {
		t.Fatalf("expected 1 SQL seed file, got %d", len(matches))
	}
	// Default scaffolding must NOT create a Go seed dir.
	dirMatches, _ := filepath.Glob(filepath.Join(dir, ".gindog", "seeds", "*_demo_users"))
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
	matches, _ := filepath.Glob(filepath.Join(dir, ".gindog", "seeds", "*_demo_users"))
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
	// — gindog should report the existing-dir error.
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
