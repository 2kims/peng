package cli

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// repoRoot returns the peng repository root (the parent of cli/),
// independent of the working directory tests chdir into.
func repoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	return filepath.Dir(filepath.Dir(file))
}

func writeConfig(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "peng.yaml")
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestDetectDialect(t *testing.T) {
	t.Setenv("PENG_DATABASE_URL", "") // database_url expands to empty: must not matter
	cases := []struct {
		name, body, want string
	}{
		{"sqlite without database_url", "dialect: sqlite\n", "sqlite"},
		{"sqlite with unset env placeholder", "dialect: sqlite\ndatabase_url: ${PENG_DATABASE_URL}\n", "sqlite"},
		{"postgres", "dialect: postgres\ndatabase_url: ${PENG_DATABASE_URL}\n", "postgres"},
		{"no dialect key", "database_url: postgres://x\n", "postgres"},
		{"empty file", "", "postgres"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := detectDialect(writeConfig(t, c.body))
			if err != nil {
				t.Fatal(err)
			}
			if got != c.want {
				t.Errorf("got %q, want %q", got, c.want)
			}
		})
	}
}

func TestDetectDialect_MissingFileIsPostgres(t *testing.T) {
	got, err := detectDialect(filepath.Join(t.TempDir(), "nope", "peng.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if got != "postgres" {
		t.Errorf("got %q, want postgres", got)
	}
}

func TestDetectDialect_Errors(t *testing.T) {
	if _, err := detectDialect(writeConfig(t, "dialect: mysql\n")); err == nil || !strings.Contains(err.Error(), "mysql") {
		t.Errorf("unknown dialect: want error naming it, got %v", err)
	}
	if _, err := detectDialect(writeConfig(t, "dialect: [unterminated\n")); err == nil {
		t.Error("malformed yaml: want error")
	}
}
