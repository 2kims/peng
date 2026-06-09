package pg

import (
	"os"
	"path/filepath"
	"testing"
)

// writeSeedFile creates an SQL seed file at <dir>/<version>_<name>.sql.
func writeSeedFile(t *testing.T, dir, version, name, body string) string {
	t.Helper()
	p := filepath.Join(dir, version+"_"+name+".sql")
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// writeSeedDir creates a Go-style seed directory at
// <dir>/<version>_<name>/ with a placeholder marker file so the entry
// exists but is otherwise empty (its compiled form is the seed-runner's
// job, not DiscoverSeeds's).
func writeSeedDir(t *testing.T, dir, version, name string) string {
	t.Helper()
	p := filepath.Join(dir, version+"_"+name)
	if err := os.MkdirAll(p, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p, ".keep"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestDiscoverSeeds_MissingDirReturnsEmpty(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "no-such-dir")
	seeds, err := DiscoverSeeds(missing)
	if err != nil {
		t.Fatalf("missing dir should not error: %v", err)
	}
	if len(seeds) != 0 {
		t.Errorf("got %d seeds, want 0", len(seeds))
	}
}

func TestDiscoverSeeds_FindsSQLAndGoSeeds(t *testing.T) {
	dir := t.TempDir()
	writeSeedFile(t, dir, "20260101000000", "first_sql", "SELECT 1;")
	writeSeedDir(t, dir, "20260102000000", "second_go")

	seeds, err := DiscoverSeeds(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(seeds) != 2 {
		t.Fatalf("got %d seeds, want 2", len(seeds))
	}
	if seeds[0].Kind != SeedSQL || seeds[0].Name != "first_sql" {
		t.Errorf("seeds[0] = %+v, want SQL/first_sql", seeds[0])
	}
	if seeds[1].Kind != SeedGo || seeds[1].Name != "second_go" {
		t.Errorf("seeds[1] = %+v, want Go/second_go", seeds[1])
	}
}

func TestDiscoverSeeds_SortedByVersion(t *testing.T) {
	dir := t.TempDir()
	writeSeedFile(t, dir, "20260603160200", "orders", "")
	writeSeedFile(t, dir, "20260603160000", "users", "")
	writeSeedFile(t, dir, "20260603160100", "demo", "")

	seeds, err := DiscoverSeeds(dir)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"20260603160000", "20260603160100", "20260603160200"}
	for i, w := range want {
		if seeds[i].Version != w {
			t.Errorf("seeds[%d].Version = %q, want %q", i, seeds[i].Version, w)
		}
	}
}

func TestDiscoverSeeds_IgnoresNonMatchingEntries(t *testing.T) {
	dir := t.TempDir()
	// no version prefix
	if err := os.WriteFile(filepath.Join(dir, "README.md"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	// non-.sql file with matching prefix — ignored
	if err := os.WriteFile(filepath.Join(dir, "20260101000000_notes.txt"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	// dir that doesn't match the pattern
	if err := os.MkdirAll(filepath.Join(dir, "scratch"), 0o755); err != nil {
		t.Fatal(err)
	}
	// the one valid seed
	writeSeedFile(t, dir, "20260101000000", "ok", "SELECT 1;")

	seeds, err := DiscoverSeeds(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(seeds) != 1 || seeds[0].Name != "ok" {
		t.Errorf("got %+v, want exactly one seed named ok", seeds)
	}
}

func TestFindSeed_Found(t *testing.T) {
	seeds := []Seed{
		{Version: "v1", Name: "users", Kind: SeedSQL},
		{Version: "v2", Name: "demo", Kind: SeedSQL},
	}
	got, err := findSeed(seeds, "demo")
	if err != nil {
		t.Fatal(err)
	}
	if got == nil || got.Name != "demo" {
		t.Errorf("got %+v, want demo", got)
	}
}

func TestFindSeed_NotFound(t *testing.T) {
	seeds := []Seed{{Version: "v1", Name: "users", Kind: SeedSQL}}
	if _, err := findSeed(seeds, "missing"); err == nil {
		t.Fatal("expected error for unknown seed")
	}
}

func TestSeedKind_String(t *testing.T) {
	if SeedSQL.String() != "sql" {
		t.Errorf("SeedSQL.String() = %q, want sql", SeedSQL.String())
	}
	if SeedGo.String() != "go" {
		t.Errorf("SeedGo.String() = %q, want go", SeedGo.String())
	}
}
