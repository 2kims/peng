package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/2kims/peng"
	"github.com/2kims/peng/sqlite"
)

// recordServeOpens wraps serveOpenProvider. When passThrough is true
// it calls the real openProvider after recording the config;
// otherwise it returns errStopServe so no database is contacted.
func recordServeOpens(t *testing.T, passThrough bool) *[]fileConfig {
	t.Helper()
	old := serveOpenProvider
	t.Cleanup(func() { serveOpenProvider = old })
	var seen []fileConfig
	serveOpenProvider = func(ctx context.Context, cfg *fileConfig) (Provider, error) {
		seen = append(seen, *cfg)
		if passThrough {
			return openProvider(ctx, cfg)
		}
		return nil, errStopServe
	}
	return &seen
}

var errStopServe = errors.New("test: stop before opening a database")

func TestServe_LiveDSNSQLiteGoesThroughOpenProvider(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)

	t.Run("sqlite: DSN is inferred and reaches openSQLiteProvider", func(t *testing.T) {
		seen := recordServeOpens(t, true)
		err := runServe(context.Background(), []string{"--http", "127.0.0.1:0", "--live-dsn", "sqlite:data/app.db"})
		if err == nil || !strings.Contains(err.Error(), "sqlite provider is not available yet") {
			t.Fatalf("expected the sqlite not-available error, got %v", err)
		}
		if strings.Contains(err.Error(), "pgx") || strings.Contains(err.Error(), "parse") {
			t.Fatalf("sqlite DSN went to the Postgres driver: %v", err)
		}
		if len(*seen) != 1 {
			t.Fatalf("openProvider calls = %d, want 1", len(*seen))
		}
		cfg := (*seen)[0]
		if cfg.Dialect != peng.DialectSQLite {
			t.Fatalf("dialect = %q, want sqlite", cfg.Dialect)
		}
		path, err := sqlite.Path(cfg.DatabaseURL)
		if err != nil {
			t.Fatalf("DSN not normalized: %v", err)
		}
		if !filepath.IsAbs(path) || filepath.Base(path) != "app.db" || filepath.Base(filepath.Dir(path)) != "data" {
			t.Fatalf("database path = %q, want an absolute .../data/app.db", path)
		}
		if cfg.MigrationsDir != peng.DefaultMigrationsDir {
			t.Fatalf("migrations dir = %q", cfg.MigrationsDir)
		}
	})

	t.Run("--dialect overrides inference", func(t *testing.T) {
		seen := recordServeOpens(t, true)
		err := runServe(context.Background(), []string{"--http", "127.0.0.1:0", "--live-dsn", "data/app.bin", "--dialect", "sqlite", "--migrations-dir", "m"})
		if err == nil || !strings.Contains(err.Error(), "sqlite provider is not available yet") {
			t.Fatalf("expected the sqlite not-available error, got %v", err)
		}
		if len(*seen) != 1 || (*seen)[0].Dialect != peng.DialectSQLite || (*seen)[0].MigrationsDir != "m" {
			t.Fatalf("openProvider configs = %+v", *seen)
		}
	})

	t.Run("postgres DSN goes through openProvider unchanged", func(t *testing.T) {
		seen := recordServeOpens(t, false)
		dsn := "postgres://u:p@localhost:5432/app?sslmode=disable"
		err := runServe(context.Background(), []string{"--http", "127.0.0.1:0", "--live-dsn", dsn})
		if !errors.Is(err, errStopServe) {
			t.Fatalf("expected the seam's error, got %v", err)
		}
		if len(*seen) != 1 || (*seen)[0].Dialect != peng.DialectPostgres || (*seen)[0].DatabaseURL != dsn {
			t.Fatalf("openProvider configs = %+v", *seen)
		}
	})

	t.Run("peng.yaml startup goes through openProvider", func(t *testing.T) {
		root := t.TempDir()
		cfgPath := writeTestConfig(t, root, "dialect: sqlite\ndatabase_url: sqlite:app.db\n")
		seen := recordServeOpens(t, true)
		err := runServe(context.Background(), []string{"--http", "127.0.0.1:0", "--config", cfgPath})
		if err == nil || !strings.Contains(err.Error(), "sqlite provider is not available yet") {
			t.Fatalf("expected the sqlite not-available error, got %v", err)
		}
		if len(*seen) != 1 || (*seen)[0].Dialect != peng.DialectSQLite {
			t.Fatalf("openProvider configs = %+v", *seen)
		}
		path, err := sqlite.Path((*seen)[0].DatabaseURL)
		if err != nil {
			t.Fatal(err)
		}
		if got, want := canonicalDir(t, filepath.Dir(path)), canonicalDir(t, root); got != want {
			t.Fatalf("database dir = %q, want project root %q", got, want)
		}
	})

	t.Run("--no-db opens nothing", func(t *testing.T) {
		seen := recordServeOpens(t, false)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if err := runServe(ctx, []string{"--http", "127.0.0.1:0", "--no-db", "--migrations-dir", filepath.Join(dir, "none")}); err != nil {
			t.Fatal(err)
		}
		if len(*seen) != 0 {
			t.Fatalf("openProvider called with --no-db: %+v", *seen)
		}
	})
}

func TestLiveDSNDialect(t *testing.T) {
	cases := []struct {
		dsn, override, want string
		wantErr             bool
	}{
		{dsn: "postgres://u@h/db", want: peng.DialectPostgres},
		{dsn: "postgresql://u@h/db", want: peng.DialectPostgres},
		{dsn: "host=h dbname=db", want: peng.DialectPostgres},
		{dsn: "user=app dbname=app.db", want: peng.DialectPostgres}, // keyword DSN, even with a .db value
		{dsn: "user=u", want: peng.DialectPostgres},                 // not inferable: Postgres, as before SQLite support
		{dsn: "sqlite:app.db", want: peng.DialectSQLite},
		{dsn: "file:/tmp/app.db", want: peng.DialectSQLite},
		{dsn: "app.sqlite3", want: peng.DialectSQLite},
		{dsn: "app.db", override: "postgres", want: peng.DialectPostgres},
		{dsn: "anything", override: "sqlite", want: peng.DialectSQLite},
		{dsn: "postgres://u@h/db", override: "mysql", wantErr: true},
	}
	for _, tc := range cases {
		got, err := liveDSNDialect(tc.dsn, tc.override)
		if tc.wantErr {
			if err == nil {
				t.Errorf("liveDSNDialect(%q, %q) = %q, want error", tc.dsn, tc.override, got)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("liveDSNDialect(%q, %q) = %q, %v; want %q", tc.dsn, tc.override, got, err, tc.want)
		}
	}
}

func TestServe_UnsupportedDialectFlag(t *testing.T) {
	seen := recordServeOpens(t, false)
	err := runServe(context.Background(), []string{"--http", "127.0.0.1:0", "--live-dsn", "x.db", "--dialect", "mysql"})
	if err == nil || !strings.Contains(err.Error(), "--dialect") {
		t.Fatalf("expected a --dialect error, got %v", err)
	}
	if len(*seen) != 0 {
		t.Fatalf("openProvider should not be called, got %+v", *seen)
	}
}

func TestServe_LiveDSNAlreadyNormalizedPassesThroughUnchanged(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "proj #1")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	normalized, err := sqlite.NormalizeDSN(filepath.Join(dir, "app#2.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(normalized, "%23") {
		t.Fatalf("test setup: expected an escaped '#' in %q", normalized)
	}
	t.Chdir(t.TempDir())

	var reached []fileConfig
	old := serveOpenProvider
	t.Cleanup(func() { serveOpenProvider = old })
	serveOpenProvider = func(ctx context.Context, cfg *fileConfig) (Provider, error) {
		p, err := openProvider(ctx, cfg)
		if err != nil && strings.Contains(err.Error(), "sqlite provider is not available yet") {
			reached = append(reached, *cfg)
		}
		return p, err
	}

	err = runServe(context.Background(), []string{"--http", "127.0.0.1:0", "--live-dsn", normalized})
	if err == nil || !strings.Contains(err.Error(), "sqlite provider is not available yet") {
		t.Fatalf("expected the sqlite not-available error, got %v", err)
	}
	if len(reached) != 1 {
		t.Fatalf("openSQLiteProvider reached %d times, want 1", len(reached))
	}
	if reached[0].DatabaseURL != normalized {
		t.Fatalf("DSN changed on the way to openSQLiteProvider:\n got  %q\n want %q", reached[0].DatabaseURL, normalized)
	}
	path, err := sqlite.Path(reached[0].DatabaseURL)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(path) != "app#2.db" || filepath.Base(filepath.Dir(path)) != "proj #1" {
		t.Fatalf("database path = %q", path)
	}
}
