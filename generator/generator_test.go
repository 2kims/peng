package generator

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func mkSeedDir(t *testing.T, root, name string, withQuerySQL bool) {
	t.Helper()
	dir := filepath.Join(root, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if withQuerySQL {
		if err := os.WriteFile(filepath.Join(dir, "query.sql"), []byte("-- name: Noop :exec\nSELECT 1;\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestDiscoverSeeds_OnlyMatchingDirsWithQuerySQL(t *testing.T) {
	seedsDir := t.TempDir()
	mkSeedDir(t, seedsDir, "20260603160000_demo_org", true)
	mkSeedDir(t, seedsDir, "20260603160500_users", true)
	mkSeedDir(t, seedsDir, "no_version_prefix", true)
	mkSeedDir(t, seedsDir, "20260603161000_no_query_yet", false)
	// stray file
	if err := os.WriteFile(filepath.Join(seedsDir, "README.md"), []byte("ignore"), 0o644); err != nil {
		t.Fatal(err)
	}

	seeds, err := DiscoverSeeds(seedsDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(seeds) != 2 {
		t.Fatalf("got %d seeds, want 2", len(seeds))
	}
	if seeds[0].Name != "demo_org" || seeds[1].Name != "users" {
		t.Errorf("unexpected order/names: %+v", seeds)
	}
	if seeds[0].PackageName != "demo_org" {
		t.Errorf("PackageName = %q, want %q", seeds[0].PackageName, "demo_org")
	}
}

func TestDiscoverSeeds_SortedByVersion(t *testing.T) {
	seedsDir := t.TempDir()
	mkSeedDir(t, seedsDir, "20260603161000_c", true)
	mkSeedDir(t, seedsDir, "20260603160000_a", true)
	mkSeedDir(t, seedsDir, "20260603160500_b", true)

	seeds, err := DiscoverSeeds(seedsDir)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"a", "b", "c"}
	for i, w := range want {
		if seeds[i].Name != w {
			t.Errorf("seeds[%d].Name = %q, want %q", i, seeds[i].Name, w)
		}
	}
}

func TestDiscoverSeeds_MissingDirReturnsEmpty(t *testing.T) {
	out, err := DiscoverSeeds(filepath.Join(t.TempDir(), "nope"))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(out) != 0 {
		t.Errorf("got %d, want 0", len(out))
	}
}

func TestWriteConfig_EmptySeeds(t *testing.T) {
	dot := t.TempDir() // stands in for peng
	if err := os.MkdirAll(filepath.Join(dot, "seeds"), 0o755); err != nil {
		t.Fatal(err)
	}
	g := New(filepath.Join(dot, "seeds"), filepath.Join(dot, "migrations"))
	if err := g.WriteConfig(); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(g.SqlcConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(got), `version: "2"`) {
		t.Errorf("config missing version: %s", got)
	}
	if strings.Contains(string(got), "sql:") {
		t.Errorf("config should not contain sql block when no seeds present:\n%s", got)
	}
}

func TestWriteConfig_OneBlockPerSeed(t *testing.T) {
	dot := t.TempDir() // peng
	seedsDir := filepath.Join(dot, "seeds")
	mkSeedDir(t, seedsDir, "20260603160000_demo_org", true)
	mkSeedDir(t, seedsDir, "20260603160500_users", true)

	g := New(seedsDir, filepath.Join(dot, "migrations"))
	if err := g.WriteConfig(); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(g.SqlcConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	body := string(got)

	checks := []string{
		`version: "2"`,
		"sql:",
		"package: demo_org",
		"package: users",
		"engine: postgresql",
		"sql_package: pgx/v5",
		`out: "seeds/20260603160000_demo_org"`,
		`out: "seeds/20260603160500_users"`,
	}
	for _, want := range checks {
		if !strings.Contains(body, want) {
			t.Errorf("config missing %q:\n%s", want, body)
		}
	}
}

func TestWriteConfig_PathsAreRelativeToConfig(t *testing.T) {
	dot := t.TempDir()
	seedsDir := filepath.Join(dot, "seeds")
	mkSeedDir(t, seedsDir, "20260603160000_demo_org", true)

	g := New(seedsDir, filepath.Join(dot, "migrations"))
	if err := g.WriteConfig(); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(g.SqlcConfigPath)
	body := string(got)

	// Paths should be relative — not absolute — because sqlc resolves
	// them from the config file's directory.
	if strings.Contains(body, dot) {
		t.Errorf("config contains absolute path %q; should be relative:\n%s", dot, body)
	}
	if !strings.Contains(body, `schema: "migrations/*.up.sql"`) {
		t.Errorf("schema path not relative as expected:\n%s", body)
	}
}

func TestWriteConfig_SQLite(t *testing.T) {
	dot := t.TempDir()
	seedsDir := filepath.Join(dot, "seeds")
	mkSeedDir(t, seedsDir, "20260603160000_demo_org", true)
	mkSeedDir(t, seedsDir, "20260603160500_users", true)

	g := NewForDialect(seedsDir, filepath.Join(dot, "migrations"), "sqlite")
	if g.Dialect != "sqlite" {
		t.Fatalf("Dialect = %q, want sqlite", g.Dialect)
	}
	if want := filepath.Join(dot, "sqlc.yaml"); g.SqlcConfigPath != want {
		t.Errorf("SqlcConfigPath = %q, want %q", g.SqlcConfigPath, want)
	}
	if err := g.WriteConfig(); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(g.SqlcConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	body := string(got)

	// One engine line per seed, all sqlite.
	if n := strings.Count(body, "    engine: sqlite\n"); n != 2 {
		t.Errorf("want 2 `engine: sqlite` lines, got %d:\n%s", n, body)
	}
	for _, want := range []string{
		`version: "2"`,
		`schema: "migrations/*.up.sql"`,
		`queries: "seeds/20260603160000_demo_org/query.sql"`,
		`out: "seeds/20260603160000_demo_org"`,
		"package: demo_org",
		`out: "seeds/20260603160500_users"`,
		"package: users",
		"emit_empty_slices: true",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("config missing %q:\n%s", want, body)
		}
	}
	// database/sql is sqlc's default; pgx must not leak in, and no
	// postgres engine either.
	for _, bad := range []string{"sql_package", "pgx", "postgresql"} {
		if strings.Contains(body, bad) {
			t.Errorf("sqlite config must not contain %q:\n%s", bad, body)
		}
	}
}

func TestWriteConfig_ExplicitPostgresMatchesNew(t *testing.T) {
	dot := t.TempDir()
	seedsDir := filepath.Join(dot, "seeds")
	mkSeedDir(t, seedsDir, "20260603160000_demo_org", true)
	migDir := filepath.Join(dot, "migrations")

	write := func(g *Generator) string {
		t.Helper()
		if err := g.WriteConfig(); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(g.SqlcConfigPath)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	viaNew := write(New(seedsDir, migDir))
	viaDialect := write(NewForDialect(seedsDir, migDir, "postgres"))
	// A zero-value Dialect (struct literal built by an older caller)
	// also means postgres.
	viaLiteral := write(&Generator{SeedsDir: seedsDir, MigrationsDir: migDir, SqlcConfigPath: filepath.Join(dot, "sqlc.yaml")})
	if viaNew != viaDialect || viaNew != viaLiteral {
		t.Errorf("postgres configs differ:\nNew:\n%s\nNewForDialect:\n%s\nliteral:\n%s", viaNew, viaDialect, viaLiteral)
	}
	if !strings.Contains(viaNew, "engine: postgresql") || !strings.Contains(viaNew, "sql_package: pgx/v5") {
		t.Errorf("postgres config lost engine/sql_package:\n%s", viaNew)
	}
}

func TestWriteConfig_RejectsUnknownDialect(t *testing.T) {
	dot := t.TempDir()
	seedsDir := filepath.Join(dot, "seeds")
	mkSeedDir(t, seedsDir, "20260603160000_demo_org", true)
	g := NewForDialect(seedsDir, filepath.Join(dot, "migrations"), "mysql")
	err := g.WriteConfig()
	if err == nil || !strings.Contains(err.Error(), "mysql") {
		t.Fatalf("want unsupported-dialect error, got %v", err)
	}
	if _, statErr := os.Stat(g.SqlcConfigPath); statErr == nil {
		t.Error("sqlc.yaml must not be written for an unknown dialect")
	}
}
