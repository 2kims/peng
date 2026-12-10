package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/2kims/peng"
	"github.com/2kims/peng/sqlite"
)

// writeTestConfig writes <root>/.peng/peng.yaml and returns its path.
func writeTestConfig(t *testing.T, root, body string) string {
	t.Helper()
	dir := filepath.Join(root, ".peng")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "peng.yaml")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// canonicalDir resolves symlinks (macOS /var -> /private/var), as
// sqlite.NormalizeDSN does.
func canonicalDir(t *testing.T, dir string) string {
	t.Helper()
	d, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestLoadFileConfig_SQLiteRelativePathResolvedToProjectRoot(t *testing.T) {
	root := t.TempDir()
	cfgPath := writeTestConfig(t, root, "dialect: sqlite\ndatabase_url: sqlite:data/app.db\n")
	if err := os.MkdirAll(filepath.Join(root, "data"), 0o755); err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(canonicalDir(t, root), "data", "app.db")

	check := func(t *testing.T, loadPath string) {
		t.Helper()
		cfg, err := loadFileConfig(loadPath)
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Dialect != peng.DialectSQLite {
			t.Fatalf("dialect = %q", cfg.Dialect)
		}
		if !strings.HasPrefix(cfg.DatabaseURL, "file:") {
			t.Fatalf("DatabaseURL not normalized: %q", cfg.DatabaseURL)
		}
		got, err := sqlite.Path(cfg.DatabaseURL)
		if err != nil {
			t.Fatal(err)
		}
		if !filepath.IsAbs(got) {
			t.Fatalf("database path %q is not absolute", got)
		}
		got = filepath.Join(canonicalDir(t, filepath.Dir(got)), filepath.Base(got))
		if got != want {
			t.Fatalf("database path = %q, want %q (DSN %q)", got, want, cfg.DatabaseURL)
		}
		for _, p := range []string{"busy_timeout", "foreign_keys", "_txlock=immediate"} {
			if !strings.Contains(cfg.DatabaseURL, p) {
				t.Fatalf("normalized DSN %q missing %q", cfg.DatabaseURL, p)
			}
		}
	}

	t.Run("absolute config path, unrelated working directory", func(t *testing.T) {
		t.Chdir(t.TempDir())
		check(t, cfgPath)
	})
	t.Run("relative config path from the project root", func(t *testing.T) {
		t.Chdir(root)
		check(t, filepath.Join(".peng", "peng.yaml"))
	})
	t.Run("relative config path from a subdirectory", func(t *testing.T) {
		sub := filepath.Join(root, "cmd", "app")
		if err := os.MkdirAll(sub, 0o755); err != nil {
			t.Fatal(err)
		}
		t.Chdir(sub)
		check(t, filepath.Join("..", "..", ".peng", "peng.yaml"))
	})
	t.Run("in-memory database is rejected", func(t *testing.T) {
		p := writeTestConfig(t, t.TempDir(), "dialect: sqlite\ndatabase_url: \"sqlite::memory:\"\n")
		if _, err := loadFileConfig(p); err == nil || !strings.Contains(err.Error(), "memory") {
			t.Fatalf("expected in-memory rejection, got %v", err)
		}
	})
}

func TestLoadFileConfig_PostgresURLUnchanged(t *testing.T) {
	t.Setenv("PENG_TEST_PG_PASSWORD", "s3cret")
	cases := []struct {
		name, yamlURL, want string
	}{
		{"url", "postgres://u:p@localhost:5432/app?sslmode=disable", "postgres://u:p@localhost:5432/app?sslmode=disable"},
		{"env expansion", "postgres://u:${PENG_TEST_PG_PASSWORD}@db/app", "postgres://u:s3cret@db/app"},
		{"keyword dsn", "host=localhost dbname=app user=u", "host=localhost dbname=app user=u"},
		{"relative-looking path stays literal", "app.db", "app.db"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			p := writeTestConfig(t, root, "dialect: postgres\ndatabase_url: \""+tc.yamlURL+"\"\n")
			t.Chdir(t.TempDir())
			cfg, err := loadFileConfig(p)
			if err != nil {
				t.Fatal(err)
			}
			if cfg.Dialect != peng.DialectPostgres {
				t.Fatalf("dialect = %q", cfg.Dialect)
			}
			if cfg.DatabaseURL != tc.want {
				t.Fatalf("DatabaseURL = %q, want %q", cfg.DatabaseURL, tc.want)
			}
		})
	}
}
