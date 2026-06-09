//go:build integration

package pg_test

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/2kims/gindog"
	"github.com/2kims/gindog/internal/integtest"
	"github.com/2kims/gindog/pg"
)

func writeMigration(t *testing.T, dir, version, name, up, down string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, version+"_"+name+".up.sql"), []byte(up), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, version+"_"+name+".down.sql"), []byte(down), 0o644); err != nil {
		t.Fatal(err)
	}
}

// writeSQLSeed writes a top-level <version>_<name>.sql under dir.
// Mirrors writeMigration's role for seeds. Use this for the inline-SQL
// seed path; Go-seed coverage lives in M3+ once the runner exists.
func writeSQLSeed(t *testing.T, dir, version, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, version+"_"+name+".sql"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func newProvider(t *testing.T) (*pg.Provider, string) {
	t.Helper()
	pool := integtest.StartPostgres(t)
	migrationsDir := t.TempDir()
	p, err := pg.NewProvider(gindog.Config{
		Dialect:       gindog.DialectPostgres,
		MigrationsDir: migrationsDir,
	}, pool)
	if err != nil {
		t.Fatal(err)
	}
	return p, migrationsDir
}

// newProviderWithSeeds is newProvider plus a dedicated seedsDir. Seed
// tests get both so they can scaffold migrations + seeds independently.
func newProviderWithSeeds(t *testing.T) (p *pg.Provider, migrationsDir, seedsDir string) {
	t.Helper()
	pool := integtest.StartPostgres(t)
	migrationsDir = t.TempDir()
	seedsDir = t.TempDir()
	var err error
	p, err = pg.NewProvider(gindog.Config{
		Dialect:       gindog.DialectPostgres,
		MigrationsDir: migrationsDir,
		SeedsDir:      seedsDir,
	}, pool)
	if err != nil {
		t.Fatal(err)
	}
	return p, migrationsDir, seedsDir
}

// ── migration up/down/status ─────────────────────────────────────

func TestUp_FromEmpty(t *testing.T) {
	p, dir := newProvider(t)
	writeMigration(t, dir, "20260604010000", "create_widgets",
		"CREATE TABLE widgets (id BIGSERIAL PRIMARY KEY);",
		"DROP TABLE widgets;",
	)
	writeMigration(t, dir, "20260604020000", "add_widget_name",
		"ALTER TABLE widgets ADD COLUMN name TEXT NOT NULL DEFAULT 'unnamed';",
		"ALTER TABLE widgets DROP COLUMN name;",
	)
	ctx := context.Background()

	applied, err := p.Up(ctx)
	if err != nil {
		t.Fatalf("Up: %v", err)
	}
	if len(applied) != 2 {
		t.Errorf("applied %d, want 2", len(applied))
	}

	again, err := p.Up(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(again) != 0 {
		t.Errorf("expected second Up to be no-op, applied %d", len(again))
	}
}

func TestDown_RevertsMostRecent(t *testing.T) {
	p, dir := newProvider(t)
	writeMigration(t, dir, "20260604010000", "create_widgets",
		"CREATE TABLE widgets (id BIGSERIAL PRIMARY KEY);",
		"DROP TABLE widgets;")
	writeMigration(t, dir, "20260604020000", "create_gadgets",
		"CREATE TABLE gadgets (id BIGSERIAL PRIMARY KEY);",
		"DROP TABLE gadgets;")
	ctx := context.Background()
	if _, err := p.Up(ctx); err != nil {
		t.Fatal(err)
	}

	reverted, err := p.Down(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if reverted == nil || reverted.Version != "20260604020000" {
		t.Errorf("reverted = %+v, want 20260604020000", reverted)
	}
}

func TestStatus_EmptyDir(t *testing.T) {
	p, _ := newProvider(t)
	got, err := p.Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Errorf("got %d, want 0", len(got))
	}
}

// ── seed run-once gate ───────────────────────────────────────────

func TestSeed_RunsOnceByDefault(t *testing.T) {
	p, mdir, sdir := newProviderWithSeeds(t)
	writeMigration(t, mdir, "20260604010000", "create_widgets",
		"CREATE TABLE widgets (id BIGSERIAL PRIMARY KEY, name TEXT NOT NULL);",
		"DROP TABLE widgets;")
	ctx := context.Background()
	if _, err := p.Up(ctx); err != nil {
		t.Fatal(err)
	}

	writeSQLSeed(t, sdir, "20260604030000", "test_runs_once",
		"INSERT INTO widgets (name) VALUES ('seeded');")

	res, err := p.ApplySeed(ctx, "test_runs_once")
	if err != nil {
		t.Fatal(err)
	}
	if !res.Applied {
		t.Error("first apply should have run")
	}

	res, err = p.ApplySeed(ctx, "test_runs_once")
	if err != nil {
		t.Fatal(err)
	}
	if res.Applied {
		t.Error("second apply should have been skipped")
	}
	// The second apply should not have re-inserted: count must be 1.
	var n int
	row := p.Pool().QueryRow(ctx, "SELECT COUNT(*) FROM widgets WHERE name = 'seeded'")
	if err := row.Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("widgets count = %d, want 1", n)
	}
}

func TestSeed_ForceReruns(t *testing.T) {
	p, mdir, sdir := newProviderWithSeeds(t)
	writeMigration(t, mdir, "20260604010000", "create_widgets",
		"CREATE TABLE widgets (id BIGSERIAL PRIMARY KEY, name TEXT NOT NULL);",
		"DROP TABLE widgets;")
	ctx := context.Background()
	if _, err := p.Up(ctx); err != nil {
		t.Fatal(err)
	}

	writeSQLSeed(t, sdir, "20260604040000", "test_force_reruns",
		"INSERT INTO widgets (name) VALUES ('forced');")

	if _, err := p.ApplySeed(ctx, "test_force_reruns"); err != nil {
		t.Fatal(err)
	}
	if _, err := p.ApplySeed(ctx, "test_force_reruns", gindog.WithForce()); err != nil {
		t.Fatal(err)
	}
	var n int
	row := p.Pool().QueryRow(ctx, "SELECT COUNT(*) FROM widgets WHERE name = 'forced'")
	if err := row.Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Errorf("widgets count with force = %d, want 2", n)
	}
}

func TestApplyAllSeeds_StopsOnFirstFailure(t *testing.T) {
	p, mdir, sdir := newProviderWithSeeds(t)
	writeMigration(t, mdir, "20260604010000", "create_widgets",
		"CREATE TABLE widgets (id BIGSERIAL PRIMARY KEY, name TEXT NOT NULL UNIQUE);",
		"DROP TABLE widgets;")
	ctx := context.Background()
	if _, err := p.Up(ctx); err != nil {
		t.Fatal(err)
	}

	// b fails because it re-inserts 'a' against the UNIQUE constraint.
	writeSQLSeed(t, sdir, "20260604050001", "stopsonfail_a",
		"INSERT INTO widgets (name) VALUES ('a');")
	writeSQLSeed(t, sdir, "20260604050002", "stopsonfail_b",
		"INSERT INTO widgets (name) VALUES ('a');")
	writeSQLSeed(t, sdir, "20260604050003", "stopsonfail_c",
		"INSERT INTO widgets (name) VALUES ('c');")

	results, err := p.ApplyAllSeeds(ctx)
	if err == nil {
		t.Fatal("expected error from failing seed B")
	}
	if !strings.Contains(err.Error(), "stopsonfail_b") {
		t.Errorf("error should mention failing seed: %v", err)
	}

	var sawA, sawB, sawC bool
	for _, r := range results {
		switch r.Name {
		case "stopsonfail_a":
			sawA = true
		case "stopsonfail_b":
			sawB = true
		case "stopsonfail_c":
			sawC = true
		}
	}
	if !sawA {
		t.Error("seed A should appear in results")
	}
	if sawB || sawC {
		t.Error("B should not appear (failed); C never attempted")
	}
}

func TestApplySeed_BodyErrorLeavesNoBookkeeping(t *testing.T) {
	p, mdir, sdir := newProviderWithSeeds(t)
	writeMigration(t, mdir, "20260604010000", "create_widgets",
		"CREATE TABLE widgets (id BIGSERIAL PRIMARY KEY);",
		"DROP TABLE widgets;")
	ctx := context.Background()
	if _, err := p.Up(ctx); err != nil {
		t.Fatal(err)
	}

	// References a function that does not exist — guaranteed runtime error.
	writeSQLSeed(t, sdir, "20260604060000", "errors_out",
		"SELECT does_not_exist();")

	if _, err := p.ApplySeed(ctx, "errors_out"); err == nil {
		t.Fatal("expected error")
	}
	if _, err := p.ApplySeed(ctx, "errors_out"); err == nil {
		t.Error("expected second attempt to re-run (no bookkeeping)")
	}
}

func TestDown_ErrorsWhenFileMissing(t *testing.T) {
	p, dir := newProvider(t)
	writeMigration(t, dir, "20260604010000", "create_widgets",
		"CREATE TABLE widgets (id BIGSERIAL PRIMARY KEY);",
		"DROP TABLE widgets;")
	ctx := context.Background()
	if _, err := p.Up(ctx); err != nil {
		t.Fatal(err)
	}

	if err := os.Remove(filepath.Join(dir, "20260604010000_create_widgets.up.sql")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "20260604010000_create_widgets.down.sql")); err != nil {
		t.Fatal(err)
	}

	_, err := p.Down(ctx)
	if err == nil {
		t.Fatal("expected error when files missing")
	}
	if !strings.Contains(err.Error(), "missing from") {
		t.Errorf("error should explain missing files: %v", err)
	}
}

// ── drift detection ──────────────────────────────────────────────

func TestDrift_NoIssues(t *testing.T) {
	p, dir := newProvider(t)
	writeMigration(t, dir, "20260604010000", "create_widgets",
		"CREATE TABLE widgets (id BIGSERIAL PRIMARY KEY);",
		"DROP TABLE widgets;")
	ctx := context.Background()
	if _, err := p.Up(ctx); err != nil {
		t.Fatal(err)
	}
	report, err := p.Drift(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Issues) != 0 {
		t.Errorf("expected no issues, got: %+v", report.Issues)
	}
}

func TestDrift_ChecksumChangedDetected(t *testing.T) {
	p, dir := newProvider(t)
	writeMigration(t, dir, "20260604010000", "create_widgets",
		"CREATE TABLE widgets (id BIGSERIAL PRIMARY KEY);",
		"DROP TABLE widgets;")
	ctx := context.Background()
	if _, err := p.Up(ctx); err != nil {
		t.Fatal(err)
	}

	// Modify the up.sql file post-apply
	tampered := "CREATE TABLE widgets (id BIGSERIAL PRIMARY KEY, modified TEXT);\n"
	if err := os.WriteFile(filepath.Join(dir, "20260604010000_create_widgets.up.sql"),
		[]byte(tampered), 0o644); err != nil {
		t.Fatal(err)
	}

	report, err := p.Drift(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Issues) != 1 {
		t.Fatalf("expected 1 issue, got %d: %+v", len(report.Issues), report.Issues)
	}
	if report.Issues[0].Kind != gindog.DriftChecksumChanged {
		t.Errorf("kind = %v, want DriftChecksumChanged", report.Issues[0].Kind)
	}

	// Status should also flag it
	statuses, err := p.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !statuses[0].ChecksumChanged {
		t.Error("Status should flag ChecksumChanged=true")
	}
}

func TestDrift_OrphanDetected(t *testing.T) {
	p, dir := newProvider(t)
	writeMigration(t, dir, "20260604010000", "create_widgets",
		"CREATE TABLE widgets (id BIGSERIAL PRIMARY KEY);",
		"DROP TABLE widgets;")
	ctx := context.Background()
	if _, err := p.Up(ctx); err != nil {
		t.Fatal(err)
	}

	// Delete the migration file but leave the bookkeeping row in place.
	if err := os.Remove(filepath.Join(dir, "20260604010000_create_widgets.up.sql")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "20260604010000_create_widgets.down.sql")); err != nil {
		t.Fatal(err)
	}

	report, err := p.Drift(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Issues) != 1 {
		t.Fatalf("expected 1 issue, got %d: %+v", len(report.Issues), report.Issues)
	}
	if report.Issues[0].Kind != gindog.DriftOrphaned {
		t.Errorf("kind = %v, want DriftOrphaned", report.Issues[0].Kind)
	}
}

func TestDrift_OutOfOrderDetected(t *testing.T) {
	p, dir := newProvider(t)
	writeMigration(t, dir, "20260604020000", "second",
		"CREATE TABLE t2 (id BIGSERIAL PRIMARY KEY);",
		"DROP TABLE t2;")
	ctx := context.Background()
	if _, err := p.Up(ctx); err != nil {
		t.Fatal(err)
	}
	// Add an OLDER version after the newer one has applied.
	writeMigration(t, dir, "20260604010000", "first",
		"CREATE TABLE t1 (id BIGSERIAL PRIMARY KEY);",
		"DROP TABLE t1;")

	report, err := p.Drift(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Issues) != 1 {
		t.Fatalf("expected 1 issue, got %d: %+v", len(report.Issues), report.Issues)
	}
	if report.Issues[0].Kind != gindog.DriftOutOfOrder {
		t.Errorf("kind = %v, want DriftOutOfOrder", report.Issues[0].Kind)
	}
	if report.Issues[0].Version != "20260604010000" {
		t.Errorf("issue version = %q, want the older 20260604010000", report.Issues[0].Version)
	}
}

// ── out-of-order policy ──────────────────────────────────────────

func TestUp_RejectsOutOfOrderByDefault(t *testing.T) {
	p, dir := newProvider(t)
	writeMigration(t, dir, "20260604020000", "second",
		"CREATE TABLE t2 (id BIGSERIAL PRIMARY KEY);",
		"DROP TABLE t2;")
	ctx := context.Background()
	if _, err := p.Up(ctx); err != nil {
		t.Fatal(err)
	}
	writeMigration(t, dir, "20260604010000", "first",
		"CREATE TABLE t1 (id BIGSERIAL PRIMARY KEY);",
		"DROP TABLE t1;")

	_, err := p.Up(ctx)
	if err == nil {
		t.Fatal("expected error for out-of-order pending under default policy")
	}
	if !strings.Contains(err.Error(), "out-of-order") {
		t.Errorf("error should mention out-of-order: %v", err)
	}
}

func TestUp_WithOutOfOrderWarn_AppliesAnyway(t *testing.T) {
	pool := integtest.StartPostgres(t)
	migrationsDir := t.TempDir()
	p, err := pg.NewProvider(gindog.Config{
		Dialect:       gindog.DialectPostgres,
		MigrationsDir: migrationsDir,
	}, pool, pg.WithOutOfOrder(gindog.OutOfOrderWarn))
	if err != nil {
		t.Fatal(err)
	}

	writeMigration(t, migrationsDir, "20260604020000", "second",
		"CREATE TABLE t2 (id BIGSERIAL PRIMARY KEY);",
		"DROP TABLE t2;")
	ctx := context.Background()
	if _, err := p.Up(ctx); err != nil {
		t.Fatal(err)
	}
	writeMigration(t, migrationsDir, "20260604010000", "first",
		"CREATE TABLE t1 (id BIGSERIAL PRIMARY KEY);",
		"DROP TABLE t1;")

	applied, err := p.Up(ctx)
	if err != nil {
		t.Fatalf("expected Warn policy to apply, got error: %v", err)
	}
	if len(applied) != 1 || applied[0].Version != "20260604010000" {
		t.Errorf("expected the OOO migration to be applied, got: %+v", applied)
	}
}

// ── schema snapshot ──────────────────────────────────────────────

func requirePgDump(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("pg_dump"); err != nil {
		t.Skip("pg_dump not on PATH; skipping schema snapshot tests")
	}
}

// connStringFromPool reconstructs a pg_dump-compatible connection
// string from the pool's config. Used so the schema test doesn't
// need to know how integtest built the DSN.
func connStringFromPool(pool *pgxpool.Pool) string {
	c := pool.Config().ConnConfig
	return fmt.Sprintf("postgres://%s:%s@%s:%d/%s?sslmode=disable",
		c.User, c.Password, c.Host, c.Port, c.Database)
}

func TestSchemaDump_AndApply_RoundTrip(t *testing.T) {
	requirePgDump(t)

	// Source DB: apply a couple migrations + a seed, then dump.
	srcPool := integtest.StartPostgres(t)
	srcDir := t.TempDir()
	srcDSN := connStringFromPool(srcPool)
	src, err := pg.NewProvider(gindog.Config{
		Dialect:       gindog.DialectPostgres,
		MigrationsDir: srcDir,
	}, srcPool)
	if err != nil {
		t.Fatal(err)
	}
	writeMigration(t, srcDir, "20260604010000", "create_widgets",
		"CREATE TABLE widgets (id BIGSERIAL PRIMARY KEY, name TEXT NOT NULL);",
		"DROP TABLE widgets;")
	writeMigration(t, srcDir, "20260604020000", "add_widget_color",
		"ALTER TABLE widgets ADD COLUMN color TEXT NOT NULL DEFAULT 'gray';",
		"ALTER TABLE widgets DROP COLUMN color;")
	ctx := context.Background()
	if _, err := src.Up(ctx); err != nil {
		t.Fatal(err)
	}

	snap, err := src.SchemaDump(ctx, srcDSN)
	if err != nil {
		t.Fatal(err)
	}
	if snap.HeadVersion != "20260604020000" {
		t.Errorf("head_version = %q, want 20260604020000", snap.HeadVersion)
	}
	if !strings.Contains(snap.SQL, "widgets") {
		t.Errorf("dump SQL should mention widgets table:\n%s", snap.SQL[:min(400, len(snap.SQL))])
	}
	if strings.Contains(snap.SQL, "gindog_migrations") {
		t.Errorf("dump should exclude gindog_migrations table:\n%s", snap.SQL[:min(400, len(snap.SQL))])
	}

	// Destination DB: fresh, apply the snapshot, verify backfill.
	destPool := integtest.StartPostgres(t)
	destDir := t.TempDir()
	dest, err := pg.NewProvider(gindog.Config{
		Dialect:       gindog.DialectPostgres,
		MigrationsDir: destDir,
	}, destPool)
	if err != nil {
		t.Fatal(err)
	}
	// Mirror the source migration files so SchemaApply can backfill.
	writeMigration(t, destDir, "20260604010000", "create_widgets",
		"CREATE TABLE widgets (id BIGSERIAL PRIMARY KEY, name TEXT NOT NULL);",
		"DROP TABLE widgets;")
	writeMigration(t, destDir, "20260604020000", "add_widget_color",
		"ALTER TABLE widgets ADD COLUMN color TEXT NOT NULL DEFAULT 'gray';",
		"ALTER TABLE widgets DROP COLUMN color;")

	if err := dest.SchemaApply(ctx, snap); err != nil {
		t.Fatalf("SchemaApply: %v", err)
	}

	// Bookkeeping should show both migrations as applied.
	statuses, err := dest.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range statuses {
		if !s.Applied {
			t.Errorf("after SchemaApply, %s should be Applied=true", s.Migration.Version)
		}
		if s.AppliedChecksum != "" {
			t.Errorf("snapshot-applied row should have empty checksum (got %q)", s.AppliedChecksum)
		}
	}

	// Subsequent Up should be a no-op.
	applied, err := dest.Up(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(applied) != 0 {
		t.Errorf("Up after SchemaApply applied %d migrations, want 0", len(applied))
	}

	// Add a new (post-snapshot) migration. Up should apply only it.
	writeMigration(t, destDir, "20260604030000", "post_snapshot",
		"CREATE TABLE post (id BIGSERIAL PRIMARY KEY);",
		"DROP TABLE post;")
	applied, err = dest.Up(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(applied) != 1 || applied[0].Version != "20260604030000" {
		t.Errorf("post-snapshot Up applied %+v, want just 20260604030000", applied)
	}
}

func TestSchemaApply_RefusesNonFreshDB(t *testing.T) {
	requirePgDump(t)

	p, dir := newProvider(t)
	writeMigration(t, dir, "20260604010000", "create_widgets",
		"CREATE TABLE widgets (id BIGSERIAL PRIMARY KEY);",
		"DROP TABLE widgets;")
	ctx := context.Background()
	if _, err := p.Up(ctx); err != nil {
		t.Fatal(err)
	}

	snap := &gindog.Snapshot{
		Dialect:     gindog.DialectPostgres,
		HeadVersion: "20260604010000",
		SQL:         "SELECT 1;",
	}
	err := p.SchemaApply(ctx, snap)
	if err == nil {
		t.Fatal("expected refusal — gindog_migrations already has rows")
	}
	if !strings.Contains(err.Error(), "non-fresh") {
		t.Errorf("error should mention non-fresh DB: %v", err)
	}
}

func TestSchemaDiff_DetectsNoDriftWhenInSync(t *testing.T) {
	requirePgDump(t)

	livePool := integtest.StartPostgres(t)
	dir := t.TempDir()
	live, err := pg.NewProvider(gindog.Config{
		Dialect:       gindog.DialectPostgres,
		MigrationsDir: dir,
	}, livePool)
	if err != nil {
		t.Fatal(err)
	}
	writeMigration(t, dir, "20260604010000", "create_widgets",
		"CREATE TABLE widgets (id BIGSERIAL PRIMARY KEY, name TEXT NOT NULL);",
		"DROP TABLE widgets;")
	ctx := context.Background()
	if _, err := live.Up(ctx); err != nil {
		t.Fatal(err)
	}

	scratchPool := integtest.StartPostgres(t)
	defer scratchPool.Close()

	diff, err := live.SchemaDiff(ctx, connStringFromPool(livePool), connStringFromPool(scratchPool))
	if err != nil {
		t.Fatalf("SchemaDiff: %v", err)
	}
	if diff != "" {
		t.Errorf("expected no drift, got diff:\n%s", diff)
	}
}

func TestSchemaDiff_DetectsManualEdit(t *testing.T) {
	requirePgDump(t)

	livePool := integtest.StartPostgres(t)
	dir := t.TempDir()
	live, err := pg.NewProvider(gindog.Config{
		Dialect:       gindog.DialectPostgres,
		MigrationsDir: dir,
	}, livePool)
	if err != nil {
		t.Fatal(err)
	}
	writeMigration(t, dir, "20260604010000", "create_widgets",
		"CREATE TABLE widgets (id BIGSERIAL PRIMARY KEY, name TEXT NOT NULL);",
		"DROP TABLE widgets;")
	ctx := context.Background()
	if _, err := live.Up(ctx); err != nil {
		t.Fatal(err)
	}

	// Simulate manual drift: add an out-of-band column to live.
	conn, _ := livePool.Acquire(ctx)
	_, err = conn.Exec(ctx, "ALTER TABLE widgets ADD COLUMN sneaky_column INT")
	conn.Release()
	if err != nil {
		t.Fatal(err)
	}

	scratchPool := integtest.StartPostgres(t)
	defer scratchPool.Close()

	diff, err := live.SchemaDiff(ctx, connStringFromPool(livePool), connStringFromPool(scratchPool))
	if err != nil {
		t.Fatalf("SchemaDiff: %v", err)
	}
	if diff == "" {
		t.Fatal("expected drift to be detected")
	}
	if !strings.Contains(diff, "sneaky_column") {
		t.Errorf("diff should mention the drifted column:\n%s", diff)
	}
}

func TestSchemaPreview_ShowsPendingMigrationEffects(t *testing.T) {
	requirePgDump(t)

	livePool := integtest.StartPostgres(t)
	dir := t.TempDir()
	live, err := pg.NewProvider(gindog.Config{
		Dialect:       gindog.DialectPostgres,
		MigrationsDir: dir,
	}, livePool)
	if err != nil {
		t.Fatal(err)
	}
	// One applied migration (live is at version 1).
	writeMigration(t, dir, "20260604010000", "create_widgets",
		"CREATE TABLE widgets (id BIGSERIAL PRIMARY KEY, name TEXT NOT NULL);",
		"DROP TABLE widgets;")
	ctx := context.Background()
	if _, err := live.Up(ctx); err != nil {
		t.Fatal(err)
	}

	// Two PENDING migrations not yet applied to live.
	writeMigration(t, dir, "20260604020000", "add_widget_color",
		"ALTER TABLE widgets ADD COLUMN color TEXT NOT NULL DEFAULT 'gray';",
		"ALTER TABLE widgets DROP COLUMN color;")
	writeMigration(t, dir, "20260604030000", "add_widget_tags_table",
		"CREATE TABLE widget_tags (widget_id BIGINT, tag TEXT);",
		"DROP TABLE widget_tags;")

	scratchPool := integtest.StartPostgres(t)
	defer scratchPool.Close()

	diff, err := live.SchemaPreview(ctx, connStringFromPool(livePool), connStringFromPool(scratchPool))
	if err != nil {
		t.Fatalf("SchemaPreview: %v", err)
	}
	if diff == "" {
		t.Fatal("expected diff showing pending migrations' effects")
	}
	for _, want := range []string{"color", "widget_tags"} {
		if !strings.Contains(diff, want) {
			t.Errorf("diff should mention %q (from pending migration):\n%s", want, diff)
		}
	}
}

func TestSchemaPreview_EmptyWhenNoPendingMigrations(t *testing.T) {
	requirePgDump(t)

	livePool := integtest.StartPostgres(t)
	dir := t.TempDir()
	live, err := pg.NewProvider(gindog.Config{
		Dialect:       gindog.DialectPostgres,
		MigrationsDir: dir,
	}, livePool)
	if err != nil {
		t.Fatal(err)
	}
	writeMigration(t, dir, "20260604010000", "create_widgets",
		"CREATE TABLE widgets (id BIGSERIAL PRIMARY KEY);",
		"DROP TABLE widgets;")
	ctx := context.Background()
	if _, err := live.Up(ctx); err != nil {
		t.Fatal(err)
	}

	scratchPool := integtest.StartPostgres(t)
	defer scratchPool.Close()

	diff, err := live.SchemaPreview(ctx, connStringFromPool(livePool), connStringFromPool(scratchPool))
	if err != nil {
		t.Fatal(err)
	}
	if diff != "" {
		t.Errorf("expected no diff when nothing pending, got:\n%s", diff)
	}
}

func TestWithAutoScratch_CreatesAndDropsTransientDB(t *testing.T) {
	livePool := integtest.StartPostgres(t)
	ctx := context.Background()
	dsn := connStringFromPool(livePool)

	var seenScratchDSN string
	err := pg.WithAutoScratch(ctx, dsn, func(scratchDSN string) error {
		seenScratchDSN = scratchDSN
		// Verify we can actually connect + run something against the scratch.
		sp, err := pgxpool.New(ctx, scratchDSN)
		if err != nil {
			return err
		}
		defer sp.Close()
		_, err = sp.Exec(ctx, "CREATE TABLE marker (id INT)")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if seenScratchDSN == "" || !strings.Contains(seenScratchDSN, "gindog_diff_") {
		t.Errorf("scratch DSN should contain auto-generated name: %q", seenScratchDSN)
	}

	// After return, the scratch database should be gone.
	// Try to connect — should fail because the database no longer exists.
	pingPool, err := pgxpool.New(ctx, seenScratchDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer pingPool.Close()
	if err := pingPool.Ping(ctx); err == nil {
		t.Error("expected scratch database to be dropped after WithAutoScratch returned, but ping succeeded")
	}
}

func TestSchemaPreview_WithAutoScratch_E2E(t *testing.T) {
	requirePgDump(t)

	livePool := integtest.StartPostgres(t)
	dir := t.TempDir()
	live, err := pg.NewProvider(gindog.Config{
		Dialect:       gindog.DialectPostgres,
		MigrationsDir: dir,
	}, livePool)
	if err != nil {
		t.Fatal(err)
	}
	writeMigration(t, dir, "20260604010000", "create_widgets",
		"CREATE TABLE widgets (id BIGSERIAL PRIMARY KEY, name TEXT NOT NULL);",
		"DROP TABLE widgets;")
	ctx := context.Background()
	if _, err := live.Up(ctx); err != nil {
		t.Fatal(err)
	}
	writeMigration(t, dir, "20260604020000", "add_widget_color",
		"ALTER TABLE widgets ADD COLUMN color TEXT NOT NULL DEFAULT 'gray';",
		"ALTER TABLE widgets DROP COLUMN color;")

	dsn := connStringFromPool(livePool)
	var diff string
	err = pg.WithAutoScratch(ctx, dsn, func(scratchDSN string) error {
		var inner error
		diff, inner = live.SchemaPreview(ctx, dsn, scratchDSN)
		return inner
	})
	if err != nil {
		t.Fatal(err)
	}
	if diff == "" {
		t.Fatal("expected diff showing pending migration's effect")
	}
	if !strings.Contains(diff, "color") {
		t.Errorf("diff should mention color column:\n%s", diff)
	}
}

// ── schema model ─────────────────────────────────────────────────

func TestSchemaModel_TablesColumnsPKsAndFKs(t *testing.T) {
	p, dir := newProvider(t)
	writeMigration(t, dir, "20260604010000", "create_users",
		"CREATE TABLE users (id BIGSERIAL PRIMARY KEY, email TEXT NOT NULL UNIQUE);",
		"DROP TABLE users;")
	writeMigration(t, dir, "20260604020000", "create_orders",
		`CREATE TABLE orders (
			id BIGSERIAL PRIMARY KEY,
			user_id BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
			total_cents BIGINT NOT NULL
		);`,
		"DROP TABLE orders;")
	ctx := context.Background()
	if _, err := p.Up(ctx); err != nil {
		t.Fatal(err)
	}

	model, err := p.SchemaModel(ctx)
	if err != nil {
		t.Fatal(err)
	}

	if model.Version != gindog.SchemaWireVersion {
		t.Errorf("Version = %d, want %d", model.Version, gindog.SchemaWireVersion)
	}
	if model.Dialect != gindog.DialectPostgres {
		t.Errorf("Dialect = %q, want %q", model.Dialect, gindog.DialectPostgres)
	}

	if len(model.Tables) != 2 {
		t.Fatalf("expected 2 user tables, got %d: %+v", len(model.Tables), model.Tables)
	}

	byName := map[string]gindog.Table{}
	for _, t := range model.Tables {
		byName[t.Name] = t
	}

	users, ok := byName["users"]
	if !ok {
		t.Fatal("users table not in model")
	}
	if len(users.PrimaryKey) != 1 || users.PrimaryKey[0] != "id" {
		t.Errorf("users PK = %v, want [id]", users.PrimaryKey)
	}
	var emailCol *gindog.Column
	for i := range users.Columns {
		if users.Columns[i].Name == "email" {
			emailCol = &users.Columns[i]
		}
	}
	if emailCol == nil {
		t.Fatal("email column missing")
	}
	if emailCol.Nullable {
		t.Error("email should be non-nullable")
	}

	if len(model.ForeignKeys) != 1 {
		t.Fatalf("expected 1 FK, got %d: %+v", len(model.ForeignKeys), model.ForeignKeys)
	}
	fk := model.ForeignKeys[0]
	if fk.FromTable != "public.orders" || fk.ToTable != "public.users" {
		t.Errorf("FK qualification wrong: %+v", fk)
	}
	if len(fk.FromColumns) != 1 || fk.FromColumns[0] != "user_id" {
		t.Errorf("FK from_columns = %v, want [user_id]", fk.FromColumns)
	}
	if fk.OnDelete != "CASCADE" {
		t.Errorf("FK on_delete = %q, want CASCADE", fk.OnDelete)
	}
}

func TestSchemaModel_Indexes(t *testing.T) {
	p, dir := newProvider(t)
	writeMigration(t, dir, "20260604010000", "create_users",
		`CREATE TABLE users (
			id BIGSERIAL PRIMARY KEY,
			email TEXT NOT NULL,
			tenant_id BIGINT NOT NULL
		);
		CREATE UNIQUE INDEX users_email_uniq ON users (email);
		CREATE INDEX users_tenant_idx ON users (tenant_id);`,
		"DROP TABLE users;")
	ctx := context.Background()
	if _, err := p.Up(ctx); err != nil {
		t.Fatal(err)
	}

	model, err := p.SchemaModel(ctx)
	if err != nil {
		t.Fatal(err)
	}

	var users *gindog.Table
	for i := range model.Tables {
		if model.Tables[i].Name == "users" {
			users = &model.Tables[i]
		}
	}
	if users == nil {
		t.Fatal("users table missing")
	}

	// The PK-backing index must NOT show up here.
	for _, idx := range users.Indexes {
		if idx.Name == "users_pkey" {
			t.Errorf("PK index leaked into Indexes: %+v", idx)
		}
	}

	byName := map[string]gindog.Index{}
	for _, idx := range users.Indexes {
		byName[idx.Name] = idx
	}

	emailIdx, ok := byName["users_email_uniq"]
	if !ok {
		t.Fatalf("users_email_uniq missing; got %+v", users.Indexes)
	}
	if !emailIdx.Unique {
		t.Error("users_email_uniq should be unique")
	}
	if len(emailIdx.Columns) != 1 || emailIdx.Columns[0] != "email" {
		t.Errorf("email index columns = %v, want [email]", emailIdx.Columns)
	}
	if emailIdx.Method != "btree" {
		t.Errorf("email index method = %q, want btree", emailIdx.Method)
	}

	tenantIdx, ok := byName["users_tenant_idx"]
	if !ok {
		t.Fatalf("users_tenant_idx missing")
	}
	if tenantIdx.Unique {
		t.Error("users_tenant_idx should not be unique")
	}
}

func TestSchemaModel_ViewsFunctionsEnums(t *testing.T) {
	p, dir := newProvider(t)
	writeMigration(t, dir, "20260604010000", "create_users",
		"CREATE TABLE users (id BIGSERIAL PRIMARY KEY, email TEXT NOT NULL);",
		"DROP TABLE users;")
	writeMigration(t, dir, "20260604020000", "create_user_emails_view",
		"CREATE VIEW user_emails AS SELECT id, email FROM users;",
		"DROP VIEW user_emails;")
	writeMigration(t, dir, "20260604030000", "create_status_enum",
		"CREATE TYPE order_status AS ENUM ('pending', 'paid', 'shipped');",
		"DROP TYPE order_status;")
	writeMigration(t, dir, "20260604040000", "create_double_fn",
		"CREATE FUNCTION double_it(n int) RETURNS int LANGUAGE sql AS $$ SELECT n * 2 $$;",
		"DROP FUNCTION double_it(int);")
	ctx := context.Background()
	if _, err := p.Up(ctx); err != nil {
		t.Fatal(err)
	}

	model, err := p.SchemaModel(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// Views
	var view *gindog.View
	for i := range model.Views {
		if model.Views[i].Name == "user_emails" {
			view = &model.Views[i]
		}
	}
	if view == nil {
		t.Fatalf("user_emails view missing; got %+v", model.Views)
	}
	if view.Schema != "public" {
		t.Errorf("view schema = %q, want public", view.Schema)
	}
	if view.Definition == "" {
		t.Error("view definition is empty")
	}

	// Enums
	var enum *gindog.Enum
	for i := range model.Enums {
		if model.Enums[i].Name == "order_status" {
			enum = &model.Enums[i]
		}
	}
	if enum == nil {
		t.Fatalf("order_status enum missing; got %+v", model.Enums)
	}
	wantValues := []string{"pending", "paid", "shipped"}
	if len(enum.Values) != len(wantValues) {
		t.Fatalf("enum values = %v, want %v", enum.Values, wantValues)
	}
	for i, v := range wantValues {
		if enum.Values[i] != v {
			t.Errorf("enum.Values[%d] = %q, want %q", i, enum.Values[i], v)
		}
	}

	// Functions
	var fn *gindog.Function
	for i := range model.Functions {
		if model.Functions[i].Name == "double_it" {
			fn = &model.Functions[i]
		}
	}
	if fn == nil {
		t.Fatalf("double_it function missing; got %+v", model.Functions)
	}
	if fn.Returns != "integer" {
		t.Errorf("fn.Returns = %q, want integer", fn.Returns)
	}
	if fn.Signature == "" {
		t.Error("fn.Signature is empty (should have 'n integer'-ish)")
	}
}

func TestSchemaModel_ExcludesGindogBookkeeping(t *testing.T) {
	p, dir := newProvider(t)
	writeMigration(t, dir, "20260604010000", "create_widgets",
		"CREATE TABLE widgets (id BIGSERIAL PRIMARY KEY);",
		"DROP TABLE widgets;")
	ctx := context.Background()
	if _, err := p.Up(ctx); err != nil {
		t.Fatal(err)
	}

	model, err := p.SchemaModel(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, tbl := range model.Tables {
		if tbl.Name == "gindog_migrations" || tbl.Name == "gindog_seeds" {
			t.Errorf("gindog bookkeeping table leaked into model: %q", tbl.Name)
		}
	}
}

// ── locking ───────────────────────────────────────────────────────

func TestLock_ConcurrentRunsSerialize(t *testing.T) {
	p, dir := newProvider(t)
	writeMigration(t, dir, "20260604010000", "create_widgets",
		"CREATE TABLE widgets (id BIGSERIAL PRIMARY KEY);",
		"DROP TABLE widgets;")
	ctx := context.Background()

	var wg sync.WaitGroup
	results := make([][]gindog.Migration, 2)
	errs := make([]error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			results[idx], errs[idx] = p.Up(ctx)
		}(i)
	}
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Errorf("goroutine %d: %v", i, err)
		}
	}
	total := len(results[0]) + len(results[1])
	if total != 1 {
		t.Errorf("expected one of two parallel Up calls to apply (total %d, want 1)", total)
	}
}
