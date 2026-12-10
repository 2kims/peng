package peng

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCreateMigration_DefaultTemplates(t *testing.T) {
	dir := t.TempDir()
	fixed := time.Date(2026, 6, 6, 12, 34, 56, 0, time.UTC)
	m, err := CreateMigration(dir, "add_users", &CreateMigrationOptions{
		Now: func() time.Time { return fixed },
	})
	if err != nil {
		t.Fatalf("CreateMigration: %v", err)
	}
	if m.Version != "20260606123456" {
		t.Errorf("Version: %q", m.Version)
	}
	if m.Name != "add_users" {
		t.Errorf("Name: %q", m.Name)
	}
	if !strings.HasSuffix(m.UpPath, "20260606123456_add_users.up.sql") {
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
	version := "20260606000000"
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
	dir := t.TempDir()
	fixed := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	opts := &CreateMigrationOptions{Now: func() time.Time { return fixed }}
	a, err := CreateMigration(dir, "first", opts)
	if err != nil {
		t.Fatal(err)
	}
	b, err := CreateMigration(dir, "second", opts)
	if err != nil {
		t.Fatal(err)
	}
	if a.Version != "20260102030405" || b.Version != "20260102030406" {
		t.Fatalf("versions = %s, %s; want 20260102030405, 20260102030406", a.Version, b.Version)
	}
	// A clock behind the newest migration still yields a later version.
	earlier := &CreateMigrationOptions{Now: func() time.Time { return fixed.Add(-time.Hour) }}
	c, err := CreateMigration(dir, "third", earlier)
	if err != nil {
		t.Fatal(err)
	}
	if c.Version != "20260102030407" {
		t.Fatalf("version = %s, want 20260102030407", c.Version)
	}
}
