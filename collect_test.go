package peng

import (
	"os"
	"path/filepath"
	"testing"
)

func writeFile(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestCollectMigrations_PairsByStem(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "20260603154200_users.up.sql", "CREATE TABLE users();")
	writeFile(t, dir, "20260603154200_users.down.sql", "DROP TABLE users;")
	writeFile(t, dir, "20260603154500_orders.up.sql", "CREATE TABLE orders();")
	writeFile(t, dir, "20260603154500_orders.down.sql", "DROP TABLE orders;")

	got, err := CollectMigrations(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d migrations, want 2", len(got))
	}
	if got[0].Version != "20260603154200" || got[0].Name != "users" {
		t.Errorf("got[0] = %+v", got[0])
	}
	if got[0].UpSQL != "CREATE TABLE users();" || got[0].DownSQL != "DROP TABLE users;" {
		t.Errorf("SQL bodies not loaded correctly: up=%q down=%q", got[0].UpSQL, got[0].DownSQL)
	}
	if got[1].Version != "20260603154500" || got[1].Name != "orders" {
		t.Errorf("got[1] = %+v", got[1])
	}
}

func TestCollectMigrations_SortedAscending(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "20260603154500_b.up.sql", "select 1;")
	writeFile(t, dir, "20260603154500_b.down.sql", "select 1;")
	writeFile(t, dir, "20260603154200_a.up.sql", "select 1;")
	writeFile(t, dir, "20260603154200_a.down.sql", "select 1;")
	writeFile(t, dir, "20260603154700_c.up.sql", "select 1;")
	writeFile(t, dir, "20260603154700_c.down.sql", "select 1;")

	got, err := CollectMigrations(dir)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"20260603154200", "20260603154500", "20260603154700"}
	if len(got) != len(want) {
		t.Fatalf("got %d, want %d", len(got), len(want))
	}
	for i, w := range want {
		if got[i].Version != w {
			t.Errorf("got[%d].Version = %q, want %q", i, got[i].Version, w)
		}
	}
}

func TestCollectMigrations_ErrorsOnMissingDown(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "20260603154200_users.up.sql", "select 1;")

	_, err := CollectMigrations(dir)
	if err == nil {
		t.Fatal("expected error for missing down file")
	}
}

func TestCollectMigrations_ErrorsOnMissingUp(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "20260603154200_users.down.sql", "select 1;")

	_, err := CollectMigrations(dir)
	if err == nil {
		t.Fatal("expected error for missing up file")
	}
}

func TestCollectMigrations_IgnoresNonMatchingFiles(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "20260603154200_users.up.sql", "select 1;")
	writeFile(t, dir, "20260603154200_users.down.sql", "select 1;")
	writeFile(t, dir, "README.md", "ignore")
	writeFile(t, dir, "not_a_migration.sql", "ignore")
	writeFile(t, dir, "20260603154200_users.bak", "ignore")
	writeFile(t, dir, "schema.sql", "ignore")

	got, err := CollectMigrations(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("got %d, want 1", len(got))
	}
}

func TestCollectMigrations_MissingDirReturnsEmpty(t *testing.T) {
	got, err := CollectMigrations(filepath.Join(t.TempDir(), "does_not_exist"))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(got) != 0 {
		t.Errorf("got %d, want 0", len(got))
	}
}

func TestCollectMigrations_LoadsBothBodies(t *testing.T) {
	dir := t.TempDir()
	up := "CREATE TABLE foo (id BIGSERIAL PRIMARY KEY);\n"
	down := "DROP TABLE foo;\n"
	writeFile(t, dir, "20260603154200_create_foo.up.sql", up)
	writeFile(t, dir, "20260603154200_create_foo.down.sql", down)

	got, err := CollectMigrations(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("got %d", len(got))
	}
	if got[0].UpSQL != up {
		t.Errorf("UpSQL = %q, want %q", got[0].UpSQL, up)
	}
	if got[0].DownSQL != down {
		t.Errorf("DownSQL = %q, want %q", got[0].DownSQL, down)
	}
	if got[0].UpPath == "" || got[0].DownPath == "" {
		t.Errorf("paths not populated: up=%q down=%q", got[0].UpPath, got[0].DownPath)
	}
}

func TestCollectMigrations_DuplicateVersionRejected(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "20260603154200_users.up.sql", "select 1;")
	writeFile(t, dir, "20260603154200_users.down.sql", "select 1;")
	writeFile(t, dir, "20260603154200_accounts.up.sql", "select 1;")
	writeFile(t, dir, "20260603154200_accounts.down.sql", "select 1;")

	// Map iteration used to make the result order random; run it enough
	// times that a nondeterministic answer would show up.
	const want = "migrations 20260603154200_accounts and 20260603154200_users share version 20260603154200 (every migration needs its own version)"
	for i := 0; i < 50; i++ {
		got, err := CollectMigrations(dir)
		if err == nil {
			t.Fatalf("expected an error for a duplicate version, got %d migrations", len(got))
		}
		if err.Error() != want {
			t.Fatalf("error = %q, want %q", err.Error(), want)
		}
	}
}

func TestCollectMigrations_FirstErrorIsLowestKey(t *testing.T) {
	dir := t.TempDir()
	// Three broken pairs; the reported one must always be the lowest.
	writeFile(t, dir, "20260603154700_c.up.sql", "select 1;")
	writeFile(t, dir, "20260603154200_a.down.sql", "select 1;")
	writeFile(t, dir, "20260603154500_b.up.sql", "select 1;")

	const want = "migration 20260603154200_a is missing its .up.sql file"
	for i := 0; i < 50; i++ {
		_, err := CollectMigrations(dir)
		if err == nil || err.Error() != want {
			t.Fatalf("error = %v, want %q", err, want)
		}
	}
}
