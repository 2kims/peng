package cli

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestExtractEnvFlag_EqualsForm(t *testing.T) {
	args := []string{"--env=staging", "up", "--json"}
	rest, env := extractEnvFlag(args, "")
	if env != "staging" {
		t.Errorf("env = %q, want %q", env, "staging")
	}
	if !reflect.DeepEqual(rest, []string{"up", "--json"}) {
		t.Errorf("rest = %v, want [up --json]", rest)
	}
}

func TestExtractEnvFlag_SpaceForm(t *testing.T) {
	args := []string{"--env", "prod", "down"}
	rest, env := extractEnvFlag(args, "")
	if env != "prod" {
		t.Errorf("env = %q, want %q", env, "prod")
	}
	if !reflect.DeepEqual(rest, []string{"down"}) {
		t.Errorf("rest = %v", rest)
	}
}

func TestExtractEnvFlag_AnyPosition(t *testing.T) {
	args := []string{"seed", "apply", "demo", "--env=staging"}
	rest, env := extractEnvFlag(args, "")
	if env != "staging" {
		t.Errorf("env = %q, want %q", env, "staging")
	}
	if !reflect.DeepEqual(rest, []string{"seed", "apply", "demo"}) {
		t.Errorf("rest = %v", rest)
	}
}

func TestExtractEnvFlag_AbsentReturnsInitial(t *testing.T) {
	args := []string{"up", "--json"}
	rest, env := extractEnvFlag(args, "fromEnvVar")
	if env != "fromEnvVar" {
		t.Errorf("env = %q, want fromEnvVar (the initial value)", env)
	}
	if !reflect.DeepEqual(rest, args) {
		t.Errorf("rest = %v, want unchanged", rest)
	}
}

func TestLoadDotenvFiles_PriorityOrder(t *testing.T) {
	dir := t.TempDir()
	must := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	must(".env", "DATABASE_URL=base\nBASE_ONLY=fromBase\n")
	must(".env.staging", "DATABASE_URL=staging\nSTAGING_ONLY=fromStaging\n")
	must(".env.local", "DATABASE_URL=local\n")

	// Run in a clean env + cwd so we observe the files
	prev, _ := os.Getwd()
	t.Cleanup(func() { _ = os.Chdir(prev) })
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}

	// Clear the vars we care about
	for _, k := range []string{"DATABASE_URL", "BASE_ONLY", "STAGING_ONLY"} {
		os.Unsetenv(k)
		t.Cleanup(func() { os.Unsetenv(k) })
	}

	loadDotenvFiles("staging")

	if got := os.Getenv("DATABASE_URL"); got != "local" {
		t.Errorf("DATABASE_URL = %q, want local (.env.local should win)", got)
	}
	if got := os.Getenv("STAGING_ONLY"); got != "fromStaging" {
		t.Errorf("STAGING_ONLY = %q, want fromStaging (.env.staging should fill what .env.local doesn't)", got)
	}
	if got := os.Getenv("BASE_ONLY"); got != "fromBase" {
		t.Errorf("BASE_ONLY = %q, want fromBase (.env should fill what neither set)", got)
	}
}

func TestLoadDotenvFiles_ProcessEnvWins(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte("WIN_ME=fromFile\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	prev, _ := os.Getwd()
	t.Cleanup(func() { _ = os.Chdir(prev) })
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}

	os.Setenv("WIN_ME", "fromProcess")
	t.Cleanup(func() { os.Unsetenv("WIN_ME") })

	loadDotenvFiles("")

	if got := os.Getenv("WIN_ME"); got != "fromProcess" {
		t.Errorf("WIN_ME = %q, want fromProcess (process env must not be overwritten)", got)
	}
}

func TestLoadDotenvFiles_NoFilesIsOK(t *testing.T) {
	dir := t.TempDir()
	prev, _ := os.Getwd()
	t.Cleanup(func() { _ = os.Chdir(prev) })
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	loadDotenvFiles("missing") // should not panic
}

// TestLoadDotenvFiles_GindogDirIsRead covers the v1 addition: env
// files inside .gindog/ are loaded as a fallback when the cwd doesn't
// have a corresponding file.
func TestLoadDotenvFiles_GindogDirIsRead(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".gindog"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".gindog", ".env"),
		[]byte("FROM_GINDOG_DIR=yes\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	prev, _ := os.Getwd()
	t.Cleanup(func() { _ = os.Chdir(prev) })
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	os.Unsetenv("FROM_GINDOG_DIR")
	t.Cleanup(func() { os.Unsetenv("FROM_GINDOG_DIR") })

	loadDotenvFiles("")

	if got := os.Getenv("FROM_GINDOG_DIR"); got != "yes" {
		t.Errorf("FROM_GINDOG_DIR = %q, want yes (.gindog/.env should be loaded)", got)
	}
}

// TestLoadDotenvFiles_CwdWinsOverGindogDir confirms the priority rule:
// when the same tier exists at both locations, cwd wins.
func TestLoadDotenvFiles_CwdWinsOverGindogDir(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".gindog"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".env"),
		[]byte("PICK_ME=fromCwd\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".gindog", ".env"),
		[]byte("PICK_ME=fromGindogDir\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	prev, _ := os.Getwd()
	t.Cleanup(func() { _ = os.Chdir(prev) })
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	os.Unsetenv("PICK_ME")
	t.Cleanup(func() { os.Unsetenv("PICK_ME") })

	loadDotenvFiles("")

	if got := os.Getenv("PICK_ME"); got != "fromCwd" {
		t.Errorf("PICK_ME = %q, want fromCwd (project-root .env wins over .gindog/.env)", got)
	}
}

// TestLoadDotenvFiles_CwdLocalWinsOverGindogLocal asserts that the
// tier ordering (.env.local > .env > ...) is preserved across the
// new dual-location lookup. A .gindog/.env.local should NOT be able
// to set a value that the cwd .env.local sets to something else.
func TestLoadDotenvFiles_CwdLocalWinsOverGindogLocal(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".gindog"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".env.local"),
		[]byte("KEY=cwdLocal\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".gindog", ".env.local"),
		[]byte("KEY=gindogLocal\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	prev, _ := os.Getwd()
	t.Cleanup(func() { _ = os.Chdir(prev) })
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	os.Unsetenv("KEY")
	t.Cleanup(func() { os.Unsetenv("KEY") })

	loadDotenvFiles("")

	if got := os.Getenv("KEY"); got != "cwdLocal" {
		t.Errorf("KEY = %q, want cwdLocal (cwd wins within a tier)", got)
	}
}
