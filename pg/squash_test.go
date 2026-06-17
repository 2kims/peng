//go:build integration

package pg_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/2kims/peng"
)

func TestReplaceAppliedMigrations_ReplacesOldRowsAndIsDriftClean(t *testing.T) {
	p, dir := newProvider(t)
	defer p.Close()
	ctx := context.Background()

	writeMigration(t, dir, "20260604010000", "create_widgets",
		"CREATE TABLE widgets (id BIGSERIAL PRIMARY KEY);\n",
		"DROP TABLE widgets;\n",
	)
	writeMigration(t, dir, "20260604020000", "add_widget_name",
		"ALTER TABLE widgets ADD COLUMN name TEXT NOT NULL DEFAULT 'unnamed';\n",
		"ALTER TABLE widgets DROP COLUMN name;\n",
	)
	if _, err := p.Up(ctx); err != nil {
		t.Fatal(err)
	}

	// Simulate `squash create`: old migration files are archived out of
	// the active directory and one schema baseline remains.
	for _, name := range []string{
		"20260604010000_create_widgets.up.sql",
		"20260604010000_create_widgets.down.sql",
		"20260604020000_add_widget_name.up.sql",
		"20260604020000_add_widget_name.down.sql",
	} {
		if err := os.Remove(filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	writeMigration(t, dir, "20260604030000", "squashed",
		"CREATE TABLE widgets (id BIGSERIAL PRIMARY KEY, name TEXT NOT NULL DEFAULT 'unnamed');\n",
		"-- manual down\nSELECT 1;\n",
	)
	migs, err := peng.CollectMigrations(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(migs) != 1 {
		t.Fatalf("migrations = %d, want 1", len(migs))
	}

	if err := p.ReplaceAppliedMigrations(ctx, migs); err != nil {
		t.Fatalf("ReplaceAppliedMigrations: %v", err)
	}

	var count int
	if err := p.Pool().QueryRow(ctx, "SELECT COUNT(*) FROM peng_migrations").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("peng_migrations count = %d, want 1", count)
	}
	var version string
	if err := p.Pool().QueryRow(ctx, "SELECT version FROM peng_migrations").Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version != "20260604030000" {
		t.Fatalf("recorded version = %q, want squashed version", version)
	}

	statuses, err := p.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(statuses) != 1 {
		t.Fatalf("statuses = %d, want 1", len(statuses))
	}
	if !statuses[0].Applied {
		t.Fatal("squashed migration should be marked applied")
	}
	if statuses[0].AppliedChecksum == "" {
		t.Fatal("squashed migration should store a real checksum")
	}
	if statuses[0].AppliedChecksum != statuses[0].CurrentChecksum {
		t.Fatalf("checksum mismatch: applied %s current %s", statuses[0].AppliedChecksum, statuses[0].CurrentChecksum)
	}

	report, err := p.Drift(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Issues) != 0 {
		t.Fatalf("expected no drift after replacement, got %+v", report.Issues)
	}
}

func TestReplaceAppliedMigrations_ChecksumDriftAfterEdit(t *testing.T) {
	p, dir := newProvider(t)
	defer p.Close()
	ctx := context.Background()

	writeMigration(t, dir, "20260604030000", "squashed",
		"CREATE TABLE widgets (id BIGSERIAL PRIMARY KEY);\n",
		"-- manual down\nSELECT 1;\n",
	)
	migs, err := peng.CollectMigrations(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.ReplaceAppliedMigrations(ctx, migs); err != nil {
		t.Fatalf("ReplaceAppliedMigrations: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "20260604030000_squashed.up.sql"),
		[]byte("CREATE TABLE widgets (id BIGSERIAL PRIMARY KEY, name text);\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	report, err := p.Drift(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Issues) != 1 {
		t.Fatalf("drift issues = %d, want 1: %+v", len(report.Issues), report.Issues)
	}
	if report.Issues[0].Kind != peng.DriftChecksumChanged {
		t.Fatalf("drift kind = %v, want checksum_changed", report.Issues[0].Kind)
	}
}
