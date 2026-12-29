//go:build integration

package pg_test

import (
	"context"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/2kims/peng"
	"github.com/2kims/peng/internal/integtest"
	"github.com/2kims/peng/internal/order"
	"github.com/2kims/peng/pg"
)

// writeOrder writes an order file with the given versions of the
// migrations in dir.
func writeOrder(t *testing.T, dir string, versions ...string) {
	t.Helper()
	migs, err := peng.CollectMigrations(dir)
	if err != nil {
		t.Fatal(err)
	}
	var entries []order.Entry
	for _, v := range versions {
		for _, m := range migs {
			if m.Version == v {
				entries = append(entries, order.EntryFor(m))
			}
		}
	}
	if err := os.WriteFile(order.Path(dir), []byte(order.Format(entries)), 0o644); err != nil {
		t.Fatal(err)
	}
}

func appliedVersions(t *testing.T) func([]peng.Migration, error) []string {
	t.Helper()
	return func(ms []peng.Migration, err error) []string {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, m := range ms {
			out = append(out, m.Version)
		}
		return out
	}
}

func TestOrder_LateMergeAcrossDatabases(t *testing.T) {
	ctx := context.Background()
	staging, dir := newProvider(t)
	writeMigration(t, dir, "1005", "b", "CREATE TABLE b (id INT);", "DROP TABLE b;")
	writeOrder(t, dir, "1005")
	if got := appliedVersions(t)(staging.Up(ctx)); !reflect.DeepEqual(got, []string{"1005"}) {
		t.Fatalf("staging = %v", got)
	}
	// 1000 merges late and needs 1005: version order would fail.
	writeMigration(t, dir, "1000", "a", "CREATE TABLE a AS SELECT id FROM b;", "DROP TABLE a;")
	if err := staging.CheckUp(ctx, false); err == nil || !strings.Contains(err.Error(), "1000_a") {
		t.Fatalf("CheckUp with an unordered migration: %v", err)
	}
	if _, err := staging.Up(ctx); err == nil || !strings.Contains(err.Error(), "1000_a") {
		t.Fatalf("up with an unordered migration: %v", err)
	}
	writeOrder(t, dir, "1005", "1000")
	if got := appliedVersions(t)(staging.Up(ctx)); !reflect.DeepEqual(got, []string{"1000"}) {
		t.Fatalf("staging = %v", got)
	}

	production, err := pg.NewProvider(peng.Config{Dialect: peng.DialectPostgres, MigrationsDir: dir, RequireOrder: true}, integtest.StartPostgres(t))
	if err != nil {
		t.Fatal(err)
	}
	if got := appliedVersions(t)(production.Up(ctx)); !reflect.DeepEqual(got, []string{"1005", "1000"}) {
		t.Fatalf("production = %v", got)
	}
	report, err := production.Drift(ctx)
	if err != nil || len(report.Issues) != 0 {
		t.Fatalf("drift = %+v, %v", report, err)
	}
	for _, want := range []string{"1000", "1005"} {
		m, err := production.Down(ctx)
		if err != nil || m == nil || m.Version != want {
			t.Fatalf("down = %+v, %v; want %s", m, err, want)
		}
	}
	if err := os.Remove(order.Path(dir)); err != nil {
		t.Fatal(err)
	}
	if _, err := production.Up(ctx); err == nil || !strings.Contains(err.Error(), "is missing") {
		t.Fatalf("up without a required order file: %v", err)
	}
}

func TestOrder_DevelopmentDatabase(t *testing.T) {
	ctx := context.Background()
	p, dir := newProvider(t)
	writeMigration(t, dir, "1000", "a", "CREATE TABLE a (id INT);", "DROP TABLE a;")
	writeOrder(t, dir)
	if got := appliedVersions(t)(p.UpUnordered(ctx)); !reflect.DeepEqual(got, []string{"1000"}) {
		t.Fatalf("up = %v", got)
	}
	writeMigration(t, dir, "1005", "b", "CREATE TABLE b (id INT);", "DROP TABLE b;")
	writeOrder(t, dir, "1005", "1000")
	statuses, err := p.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if statuses[0].Migration.Version != "1005" || !statuses[0].OutOfOrder {
		t.Fatalf("status = %+v", statuses[0])
	}
	if _, err := p.Up(ctx); err == nil || !strings.Contains(err.Error(), "did not follow") {
		t.Fatalf("strict up on a gap: %v", err)
	}
	if got := appliedVersions(t)(p.UpUnordered(ctx)); !reflect.DeepEqual(got, []string{"1005"}) {
		t.Fatalf("up = %v", got)
	}
}

// A snapshot must not record a migration that merged after it was taken,
// whatever its version.
func TestOrder_SnapshotThenLateMerge(t *testing.T) {
	requirePgDump(t)
	ctx := context.Background()
	pool := integtest.StartPostgres(t)
	dir := t.TempDir()
	cfg := peng.Config{Dialect: peng.DialectPostgres, MigrationsDir: dir}
	p, err := pg.NewProvider(cfg, pool)
	if err != nil {
		t.Fatal(err)
	}
	writeMigration(t, dir, "1005", "b", "CREATE TABLE b (id INT);", "DROP TABLE b;")
	writeOrder(t, dir, "1005")
	if _, err := p.Up(ctx); err != nil {
		t.Fatal(err)
	}
	snap, err := p.SchemaDump(ctx, connStringFromPool(pool))
	if err != nil {
		t.Fatal(err)
	}
	writeMigration(t, dir, "1000", "a", "CREATE TABLE a (id INT);", "DROP TABLE a;")
	writeOrder(t, dir, "1005", "1000")
	fresh, err := pg.NewProvider(cfg, integtest.StartPostgres(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := fresh.SchemaApply(ctx, snap); err != nil {
		t.Fatal(err)
	}
	if got := appliedVersions(t)(fresh.Up(ctx)); !reflect.DeepEqual(got, []string{"1000"}) {
		t.Fatalf("up after snapshot = %v, want the late migration", got)
	}
}

func TestOrder_DownDriftAndDump(t *testing.T) {
	ctx := context.Background()
	pool := integtest.StartPostgres(t)
	dir := t.TempDir()
	p, err := pg.NewProvider(peng.Config{Dialect: peng.DialectPostgres, MigrationsDir: dir}, pool)
	if err != nil {
		t.Fatal(err)
	}
	writeMigration(t, dir, "1000", "a", "CREATE TABLE a (id INT);", "DROP TABLE a;")
	writeMigration(t, dir, "1005", "b", "CREATE TABLE b (id INT);", "DROP TABLE b;")
	writeOrder(t, dir, "1005")
	if _, err := p.UpUnordered(ctx); err != nil {
		t.Fatal(err)
	}
	statuses, err := p.Status(ctx)
	if err != nil || len(statuses) != 2 || !statuses[1].Unordered {
		t.Fatalf("status = %+v, %v", statuses, err)
	}
	if _, err := p.SchemaDump(ctx, connStringFromPool(pool)); err == nil || !strings.Contains(err.Error(), "first lines") {
		t.Fatalf("dump of a database with an unordered migration: %v", err)
	}
	if m, err := p.Down(ctx); err != nil || m == nil || m.Version != "1000" {
		t.Fatalf("down = %+v, %v; want the unordered 1000", m, err)
	}
	writeMigration(t, dir, "1005", "b", "SELECT 1;", "DROP TABLE b;")
	report, err := p.Drift(ctx)
	if err != nil {
		t.Fatal(err)
	}
	mismatch := false
	for _, x := range report.Issues {
		mismatch = mismatch || x.Kind == peng.DriftOrderMismatch
	}
	if !mismatch {
		t.Fatalf("drift = %+v, want order_mismatch", report.Issues)
	}
}
