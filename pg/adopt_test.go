//go:build integration

package pg_test

import (
	"context"
	"testing"

	"github.com/2kims/peng"
)

func TestMarkApplied_BackfillsAndIsDriftClean(t *testing.T) {
	p, migrationsDir := newProvider(t)
	defer p.Close()
	ctx := context.Background()

	// Two migrations on disk, as if just imported by `peng adopt`. They
	// are NOT executed against the database — MarkApplied only records
	// them as done.
	writeMigration(t, migrationsDir, "0001", "init", "CREATE TABLE adopted_t (id int);\n", "DROP TABLE adopted_t;\n")
	writeMigration(t, migrationsDir, "0002", "more", "CREATE TABLE adopted_u (id int);\n", "DROP TABLE adopted_u;\n")

	migs, err := peng.CollectMigrations(migrationsDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.MarkApplied(ctx, migs, false); err != nil {
		t.Fatalf("MarkApplied: %v", err)
	}

	// Every migration now reports as applied.
	statuses, err := p.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range statuses {
		if !s.Applied {
			t.Errorf("%s_%s not marked applied", s.Migration.Version, s.Migration.Name)
		}
	}

	// And drift is clean: MarkApplied stored real checksums.
	report, err := p.Drift(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Issues) != 0 {
		t.Fatalf("expected no drift, got %+v", report.Issues)
	}

	// Up is a no-op now (nothing was actually executed, but bookkeeping
	// says everything is applied).
	applied, err := p.Up(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(applied) != 0 {
		t.Fatalf("expected Up to be a no-op, applied %d", len(applied))
	}
}

func TestMarkApplied_RefusesNonFreshWithoutForce(t *testing.T) {
	p, migrationsDir := newProvider(t)
	defer p.Close()
	ctx := context.Background()

	writeMigration(t, migrationsDir, "0001", "init", "CREATE TABLE adopted_t (id int);\n", "DROP TABLE adopted_t;\n")
	migs, err := peng.CollectMigrations(migrationsDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.MarkApplied(ctx, migs, false); err != nil {
		t.Fatalf("first MarkApplied: %v", err)
	}

	// Second call without force must refuse (rows already present).
	if err := p.MarkApplied(ctx, migs, false); err == nil {
		t.Fatalf("expected refusal on non-fresh database without force")
	}

	// With force, it skips the already-recorded version rather than
	// double-inserting.
	if err := p.MarkApplied(ctx, migs, true); err != nil {
		t.Fatalf("forced MarkApplied: %v", err)
	}
}
