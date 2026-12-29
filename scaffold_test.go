package peng

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fixVersionSuffix makes CreateMigration use the given suffixes in turn.
func fixVersionSuffix(t *testing.T, suffixes ...string) {
	t.Helper()
	old := randomVersionSuffix
	t.Cleanup(func() { randomVersionSuffix = old })
	i := 0
	randomVersionSuffix = func() string {
		s := suffixes[i%len(suffixes)]
		i++
		return s
	}
}

func TestCreateMigration_DefaultTemplates(t *testing.T) {
	fixVersionSuffix(t, "0042")
	dir := t.TempDir()
	fixed := time.Date(2026, 6, 6, 12, 34, 56, 0, time.UTC)
	m, err := CreateMigration(dir, "add_users", &CreateMigrationOptions{
		Now: func() time.Time { return fixed },
	})
	if err != nil {
		t.Fatalf("CreateMigration: %v", err)
	}
	if m.Version != "202606061234560042" {
		t.Errorf("Version: %q", m.Version)
	}
	if m.Name != "add_users" {
		t.Errorf("Name: %q", m.Name)
	}
	if !strings.HasSuffix(m.UpPath, "202606061234560042_add_users.up.sql") {
		t.Errorf("UpPath: %q", m.UpPath)
	}
	// Files written with template bodies.
	up, err := os.ReadFile(m.UpPath)
	if err != nil {
		t.Fatalf("read up: %v", err)
	}
	if !strings.Contains(string(up), "add_users (up)") {
		t.Errorf("up template: %q", up)
	}
	down, _ := os.ReadFile(m.DownPath)
	if !strings.Contains(string(down), "add_users (down)") {
		t.Errorf("down template: %q", down)
	}
}

func TestCreateMigration_CustomBodies(t *testing.T) {
	dir := t.TempDir()
	m, err := CreateMigration(dir, "x", &CreateMigrationOptions{
		UpSQL:   "CREATE TABLE x (id int);",
		DownSQL: "DROP TABLE x;",
		Now:     func() time.Time { return time.Unix(0, 0).UTC() },
	})
	if err != nil {
		t.Fatalf("CreateMigration: %v", err)
	}
	up, _ := os.ReadFile(m.UpPath)
	if string(up) != "CREATE TABLE x (id int);" {
		t.Errorf("up: %q", up)
	}
	down, _ := os.ReadFile(m.DownPath)
	if string(down) != "DROP TABLE x;" {
		t.Errorf("down: %q", down)
	}
}

func TestCreateMigration_InvalidName(t *testing.T) {
	dir := t.TempDir()
	cases := []string{"AddUsers", "1_table", "_x", "with-dash", ""}
	for _, n := range cases {
		t.Run(n, func(t *testing.T) {
			_, err := CreateMigration(dir, n, nil)
			if !errors.Is(err, ErrInvalidMigrationName) {
				t.Errorf("name %q: want ErrInvalidMigrationName, got %v", n, err)
			}
		})
	}
}

func TestCreateMigration_PartialFailureCleansUp(t *testing.T) {
	// Make dir read-only-ish so that the *first* WriteFile succeeds
	// and the second fails — exercising the up.sql-cleanup path. We
	// achieve this by pre-creating the down path as a directory; the
	// down WriteFile then fails with EISDIR. The up.sql write succeeds
	// then gets removed in the cleanup branch.
	dir := t.TempDir()
	fixVersionSuffix(t, "0042")
	version := "202606060000000042"
	fixed := time.Date(2026, 6, 6, 0, 0, 0, 0, time.UTC)
	downPath := filepath.Join(dir, version+"_x.down.sql")
	if err := os.Mkdir(downPath, 0o755); err != nil {
		t.Fatalf("setup: %v", err)
	}
	_, err := CreateMigration(dir, "x", &CreateMigrationOptions{
		Now: func() time.Time { return fixed },
	})
	if err == nil {
		t.Fatal("want error, got nil")
	}
	upPath := filepath.Join(dir, version+"_x.up.sql")
	if _, err := os.Stat(upPath); !os.IsNotExist(err) {
		t.Errorf("up.sql was not cleaned up after partial failure (stat err: %v)", err)
	}
}

func TestCreateMigration_SameSecondGetsNextVersion(t *testing.T) {
	// Descending suffixes: the order must come from the timestamp.
	fixVersionSuffix(t, "9999", "5000", "0000")
	dir := t.TempDir()
	fixed := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	opts := &CreateMigrationOptions{Now: func() time.Time { return fixed }}
	// A clock behind the newest migration still yields a later version.
	earlier := &CreateMigrationOptions{Now: func() time.Time { return fixed.Add(-time.Hour) }}
	for _, tc := range []struct {
		name string
		opts *CreateMigrationOptions
		want string
	}{
		{"first", opts, "202601020304059999"},
		{"second", opts, "202601020304065000"},
		{"third", earlier, "202601020304070000"},
	} {
		m, err := CreateMigration(dir, tc.name, tc.opts)
		if err != nil {
			t.Fatal(err)
		}
		if m.Version != tc.want {
			t.Fatalf("%s: version = %s, want %s", tc.name, m.Version, tc.want)
		}
	}
}

// Versions written before the random digits still order new ones.
func TestCreateMigration_AfterVersionWithoutSuffix(t *testing.T) {
	fixVersionSuffix(t, "0000")
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "20260102030405_old.up.sql"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	fixed := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	m, err := CreateMigration(dir, "new", &CreateMigrationOptions{Now: func() time.Time { return fixed }})
	if err != nil {
		t.Fatal(err)
	}
	if m.Version != "202601020304060000" {
		t.Fatalf("version = %s, want 202601020304060000", m.Version)
	}
}

// Two branches creating a migration in the same second do not see each
// other's files; the random digits keep the merged directory valid.
func TestCreateMigration_SameSecondOnTwoBranches(t *testing.T) {
	fixVersionSuffix(t, "0001", "0002")
	fixed := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	opts := &CreateMigrationOptions{Now: func() time.Time { return fixed }}
	merged := t.TempDir()
	for _, name := range []string{"a", "b"} {
		m, err := CreateMigration(t.TempDir(), name, opts)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range []string{m.UpPath, m.DownPath} {
			if err := os.Rename(p, filepath.Join(merged, filepath.Base(p))); err != nil {
				t.Fatal(err)
			}
		}
	}
	migs, err := CollectMigrations(merged)
	if err != nil {
		t.Fatal(err)
	}
	if len(migs) != 2 {
		t.Fatalf("got %d migrations, want 2", len(migs))
	}
}

func TestRandomVersionSuffixShape(t *testing.T) {
	for range 1000 {
		s := randomVersionSuffix()
		if len(s) != versionSuffixDigits || strings.Trim(s, "0123456789") != "" {
			t.Fatalf("suffix = %q, want %d digits", s, versionSuffixDigits)
		}
	}
}
