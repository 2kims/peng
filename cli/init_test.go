package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// withTempProject sets up a temp dir with a go.mod and chdirs into it.
// It returns the dir and registers cleanup to restore cwd.
func withTempProject(t *testing.T, modulePath string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module "+modulePath+"\n\ngo 1.25\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	prev, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chdir(prev); err != nil {
			t.Logf("restore cwd: %v", err)
		}
	})
	return dir
}

func TestRunInit_CreatesScaffold(t *testing.T) {
	dir := withTempProject(t, "my-saas")

	var buf bytes.Buffer
	if err := runInitTo(&buf, nil); err != nil {
		t.Fatal(err)
	}

	wantFiles := []string{
		".peng/migrations/.gitkeep",
		".peng/seeds/.gitkeep",
		".peng/peng.yaml",
		".peng/go.mod",
		".peng/.gitignore",
	}
	for _, p := range wantFiles {
		full := filepath.Join(dir, p)
		if _, err := os.Stat(full); err != nil {
			t.Errorf("expected file not created: %s (%v)", p, err)
		}
	}

	if !strings.Contains(buf.String(), "Next steps:") {
		t.Errorf("expected next-steps output, got:\n%s", buf.String())
	}
}

func TestRunInit_GoModDeclaresStandaloneModule(t *testing.T) {
	dir := withTempProject(t, "example.com/myapp")

	if err := runInitTo(&bytes.Buffer{}, nil); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(filepath.Join(dir, ".peng", "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	// The module name is decoupled from the parent's module path so the
	// seed-runner build survives parent module renames.
	if !strings.Contains(string(body), "module peng-cli") {
		t.Errorf(".peng/go.mod should declare module peng-cli:\n%s", body)
	}
	if !strings.Contains(string(body), "github.com/jackc/pgx/v5") {
		t.Errorf(".peng/go.mod should require pgx:\n%s", body)
	}
}

func TestRunInit_IdempotentWithoutForce(t *testing.T) {
	withTempProject(t, "testmod")

	if err := runInitTo(&bytes.Buffer{}, nil); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := runInitTo(&buf, nil); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "already exists") {
		t.Errorf("second run should report already-exists, got:\n%s", buf.String())
	}
	if !strings.Contains(buf.String(), "already initialized") {
		t.Errorf("expected 'already initialized' summary, got:\n%s", buf.String())
	}
}

func TestRunInit_ForceOverwrites(t *testing.T) {
	dir := withTempProject(t, "testmod")

	if err := runInitTo(&bytes.Buffer{}, nil); err != nil {
		t.Fatal(err)
	}
	// Modify .peng/peng.yaml and re-init with --force
	custom := []byte("custom content\n")
	if err := os.WriteFile(filepath.Join(dir, ".peng", "peng.yaml"), custom, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := runInitTo(&bytes.Buffer{}, []string{"--force"}); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(dir, ".peng", "peng.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) == "custom content\n" {
		t.Error("--force did not overwrite .peng/peng.yaml")
	}
}

func TestRunInit_UsesCwdWithoutGoMod(t *testing.T) {
	prev, _ := os.Getwd()
	dir := t.TempDir() // no go.mod
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(prev) })

	if err := runInitTo(&bytes.Buffer{}, nil); err != nil {
		t.Fatal(err)
	}

	wantFiles := []string{
		".peng/migrations/.gitkeep",
		".peng/seeds/.gitkeep",
		".peng/peng.yaml",
		".peng/go.mod",
		".peng/.gitignore",
	}
	for _, p := range wantFiles {
		if _, err := os.Stat(filepath.Join(dir, p)); err != nil {
			t.Errorf("expected file not created without go.mod: %s (%v)", p, err)
		}
	}
}

func TestInit_SQLiteDialect(t *testing.T) {
	dir := withTempProject(t, "example.com/myapp")

	var buf bytes.Buffer
	if err := runInitTo(&buf, []string{"--dialect=sqlite"}); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{
		".peng/migrations/.gitkeep",
		".peng/seeds/.gitkeep",
		".peng/peng.yaml",
		".peng/go.mod",
		".peng/.gitignore",
	} {
		if _, err := os.Stat(filepath.Join(dir, p)); err != nil {
			t.Errorf("expected file not created: %s (%v)", p, err)
		}
	}

	yamlBody := readFile(t, filepath.Join(dir, ".peng", "peng.yaml"))
	for _, want := range []string{
		"\ndialect: sqlite\n",
		"\ndatabase_url: ${PENG_DATABASE_URL}\n",
		"PENG_DATABASE_URL=sqlite:dev.db",
		"project root",
	} {
		if !strings.Contains(yamlBody, want) {
			t.Errorf("peng.yaml missing %q:\n%s", want, yamlBody)
		}
	}
	if strings.Contains(yamlBody, "dialect: postgres") {
		t.Errorf("sqlite peng.yaml must not say postgres:\n%s", yamlBody)
	}
	// The offline detector (seed create / build / generate) must read
	// the scaffolded file as sqlite.
	if d, err := detectDialect(filepath.Join(dir, ".peng", "peng.yaml")); err != nil || d != "sqlite" {
		t.Errorf("detectDialect = %q, %v; want sqlite", d, err)
	}

	modBody := readFile(t, filepath.Join(dir, ".peng", "go.mod"))
	if !strings.Contains(modBody, "module peng-cli\n") {
		t.Errorf(".peng/go.mod should declare module peng-cli:\n%s", modBody)
	}
	if !strings.Contains(modBody, "require modernc.org/sqlite v1.59.0\n") {
		t.Errorf(".peng/go.mod should require modernc.org/sqlite v1.59.0:\n%s", modBody)
	}
	if strings.Contains(modBody, "pgx") {
		t.Errorf(".peng/go.mod for sqlite must not require pgx:\n%s", modBody)
	}

	// The pinned driver version must match peng's own go.mod (D1).
	rootMod, err := os.ReadFile(filepath.Join(repoRoot(t), "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rootMod), "modernc.org/sqlite "+sqliteDriverVersion+"\n") {
		t.Errorf("peng's go.mod does not pin modernc.org/sqlite %s; keep the init template in step", sqliteDriverVersion)
	}
}

func TestInit_DefaultDialectIsPostgres(t *testing.T) {
	defDir := withTempProject(t, "testmod")
	if err := runInitTo(&bytes.Buffer{}, nil); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, filepath.Join(defDir, ".peng", "peng.yaml")); got != pengYAMLTemplate {
		t.Errorf("default peng.yaml changed:\n%s", got)
	}
	if got := readFile(t, filepath.Join(defDir, ".peng", "go.mod")); got != pengGoModTemplate {
		t.Errorf("default go.mod changed:\n%s", got)
	}

	explicitDir := withTempProject(t, "testmod")
	if err := runInitTo(&bytes.Buffer{}, []string{"--dialect=postgres"}); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"peng.yaml", "go.mod", ".gitignore"} {
		a := readFile(t, filepath.Join(defDir, ".peng", f))
		b := readFile(t, filepath.Join(explicitDir, ".peng", f))
		if a != b {
			t.Errorf("--dialect=postgres %s differs from the default:\n%s\n---\n%s", f, a, b)
		}
	}
}

func TestInit_RejectsUnknownDialect(t *testing.T) {
	dir := withTempProject(t, "testmod")

	var buf bytes.Buffer
	err := runInitTo(&buf, []string{"--dialect=mysql"})
	if err == nil {
		t.Fatal("expected an error for --dialect=mysql")
	}
	if !strings.Contains(err.Error(), `"mysql"`) || !strings.Contains(err.Error(), "sqlite") {
		t.Errorf("error should name the bad dialect and the supported ones, got: %v", err)
	}
	// Nothing may be scaffolded for a rejected dialect.
	if _, statErr := os.Stat(filepath.Join(dir, ".peng")); statErr == nil {
		t.Error(".peng/ was created despite the rejected dialect")
	}
}
