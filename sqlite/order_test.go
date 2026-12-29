package sqlite

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/2kims/peng"
	"github.com/2kims/peng/internal/order"
)

// orderMigration writes a migration that creates table t<version>.
func orderMigration(t *testing.T, dir, version, up string) peng.Migration {
	t.Helper()
	m, err := peng.WriteMigrationPair(dir, peng.Migration{Version: version, Name: "m", UpSQL: up, DownSQL: "DROP TABLE t" + version + ";\n"})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func writeOrder(t *testing.T, dir string, ms ...peng.Migration) {
	t.Helper()
	var entries []order.Entry
	for _, m := range ms {
		entries = append(entries, order.EntryFor(m))
	}
	if err := os.WriteFile(order.Path(dir), []byte(order.Format(entries)), 0o644); err != nil {
		t.Fatal(err)
	}
}

// upVersions returns the versions Up applied: upVersions(t)(p.Up(ctx)).
func upVersions(t *testing.T) func([]peng.Migration, error) []string {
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
	staging := newTestEnv(t)
	dir := staging.migDir
	m1005 := orderMigration(t, dir, "1005", "CREATE TABLE t1005 (id INTEGER);\n")
	writeOrder(t, dir, m1005)
	sp := staging.provider()
	if got := upVersions(t)(sp.Up(ctx)); !reflect.DeepEqual(got, []string{"1005"}) {
		t.Fatalf("staging = %v", got)
	}

	// 1000 merges late and needs 1005: version order would fail.
	m1000 := orderMigration(t, dir, "1000", "CREATE TABLE t1000 AS SELECT id FROM t1005;\n")
	if _, err := sp.Up(ctx); err == nil || !strings.Contains(err.Error(), "1000_m") {
		t.Fatalf("up with an unordered migration: %v", err)
	}
	writeOrder(t, dir, m1005, m1000)
	if got := upVersions(t)(sp.Up(ctx)); !reflect.DeepEqual(got, []string{"1000"}) {
		t.Fatalf("staging = %v", got)
	}

	prod := newTestEnv(t)
	prod.migDir = dir
	pp := prod.provider()
	if got := upVersions(t)(pp.Up(ctx)); !reflect.DeepEqual(got, []string{"1005", "1000"}) {
		t.Fatalf("production = %v", got)
	}
	report, err := pp.Drift(ctx)
	if err != nil || len(report.Issues) != 0 {
		t.Fatalf("drift = %+v, %v", report, err)
	}
	for _, want := range []string{"1000", "1005"} {
		m, err := pp.Down(ctx)
		if err != nil || m == nil || m.Version != want {
			t.Fatalf("down = %+v, %v; want %s", m, err, want)
		}
	}
}

func TestOrder_DevelopmentDatabase(t *testing.T) {
	ctx := context.Background()
	e := newTestEnv(t)
	writeOrder(t, e.migDir)
	m1000 := orderMigration(t, e.migDir, "1000", "CREATE TABLE t1000 (id INTEGER);\n")
	p := e.provider()
	if err := p.CheckUp(ctx, false); err == nil {
		t.Fatal("CheckUp accepted an unordered migration")
	}
	if _, err := os.Stat(e.path); !os.IsNotExist(err) {
		t.Fatalf("CheckUp created the database: %v", err)
	}
	if got := upVersions(t)(p.UpUnordered(ctx)); !reflect.DeepEqual(got, []string{"1000"}) {
		t.Fatalf("up = %v", got)
	}

	// Main moves: 1005, then 1000, are now in the file.
	m1005 := orderMigration(t, e.migDir, "1005", "CREATE TABLE t1005 (id INTEGER);\n")
	writeOrder(t, e.migDir, m1005, m1000)
	statuses, err := p.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if statuses[0].Migration.Version != "1005" || !statuses[0].OutOfOrder || statuses[0].Unordered {
		t.Fatalf("status = %+v", statuses[0])
	}
	if _, err := p.Up(ctx); err == nil || !strings.Contains(err.Error(), "did not follow") {
		t.Fatalf("strict up on a gap: %v", err)
	}
	if got := upVersions(t)(p.UpUnordered(ctx)); !reflect.DeepEqual(got, []string{"1005"}) {
		t.Fatalf("up = %v", got)
	}
	if _, err := p.Up(ctx); err != nil {
		t.Fatalf("up to date: %v", err)
	}
}

// A snapshot must not record a migration that merged after it was taken,
// whatever its version.
func TestOrder_SnapshotThenLateMerge(t *testing.T) {
	ctx := context.Background()
	e := newTestEnv(t)
	m1005 := orderMigration(t, e.migDir, "1005", "CREATE TABLE t1005 (id INTEGER);\n")
	writeOrder(t, e.migDir, m1005)
	p := e.provider()
	if _, err := p.Up(ctx); err != nil {
		t.Fatal(err)
	}
	snap, err := p.SchemaDump(ctx, e.dsn)
	if err != nil {
		t.Fatal(err)
	}

	m1000 := orderMigration(t, e.migDir, "1000", "CREATE TABLE t1000 (id INTEGER);\n")
	writeOrder(t, e.migDir, m1005, m1000)
	fresh := newTestEnv(t)
	fresh.migDir = e.migDir
	fp := fresh.provider()
	if err := fp.SchemaApply(ctx, snap); err != nil {
		t.Fatal(err)
	}
	if got := upVersions(t)(fp.Up(ctx)); !reflect.DeepEqual(got, []string{"1000"}) {
		t.Fatalf("up after snapshot = %v, want the late migration", got)
	}
}

func TestOrder_GuardsAndPreview(t *testing.T) {
	ctx := context.Background()
	e := newTestEnv(t)
	m1005 := orderMigration(t, e.migDir, "1005", "CREATE TABLE t1005 (id INTEGER);\n")
	m1000 := orderMigration(t, e.migDir, "1000", "CREATE TABLE t1000 AS SELECT id FROM t1005;\n")
	writeOrder(t, e.migDir, m1005, m1000)
	p := e.provider(WithNewer(PolicyError), WithAtomic())
	if got := upVersions(t)(p.Up(ctx)); !reflect.DeepEqual(got, []string{"1005", "1000"}) {
		t.Fatalf("atomic up = %v", got)
	}

	// An older build without 1000: the database is newer although 1000 is
	// below its highest version.
	for _, path := range []string{m1000.UpPath, m1000.DownPath} {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	writeOrder(t, e.migDir, m1005)
	var newer *NewerDatabaseError
	if _, err := p.Up(ctx); !errors.As(err, &newer) || newer.Head != "1000" {
		t.Fatalf("up on a newer database: %v", err)
	}

	// The preview covers a migration that is not in the file yet.
	branch := newTestEnv(t)
	orderMigration(t, branch.migDir, "1010", "CREATE TABLE t1010 (id INTEGER);\n")
	writeOrder(t, branch.migDir)
	diff, err := branch.provider().SchemaPreview(ctx, branch.dsn, filepath.Join(branch.dir, "scratch.db"))
	if err != nil || !strings.Contains(diff, "t1010") {
		t.Fatalf("preview = %q, %v", diff, err)
	}
}

func TestOrder_DriftAndStatus(t *testing.T) {
	ctx := context.Background()
	e := newTestEnv(t)
	m1005 := orderMigration(t, e.migDir, "1005", "CREATE TABLE t1005 (id INTEGER);\n")
	m1000 := orderMigration(t, e.migDir, "1000", "CREATE TABLE t1000 (id INTEGER);\n")
	writeOrder(t, e.migDir, m1000)
	p := e.provider()
	if _, err := p.UpUnordered(ctx); err != nil {
		t.Fatal(err)
	}
	statuses, err := p.Status(ctx)
	if err != nil || len(statuses) != 2 || statuses[0].Unordered || !statuses[1].Unordered {
		t.Fatalf("status = %+v, %v", statuses, err)
	}

	// 1001 is added before the applied 1005, and 1000 is edited.
	m1001 := orderMigration(t, e.migDir, "1001", "CREATE TABLE t1001 (id INTEGER);\n")
	writeOrder(t, e.migDir, m1000, m1001, m1005)
	if err := os.WriteFile(m1000.UpPath, []byte("SELECT 1;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	report, err := p.Drift(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := map[peng.DriftKind]string{}
	for _, x := range report.Issues {
		got[x.Kind] = x.Version
	}
	want := map[peng.DriftKind]string{peng.DriftChecksumChanged: "1000", peng.DriftOutOfOrder: "1001", peng.DriftOrderMismatch: "1000"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("drift = %+v", report.Issues)
	}
}

// Without an order file, a dump reads only the database, so an unfinished
// migration on disk does not stop it.
func TestSchemaDump_UnfinishedMigrationOnDisk(t *testing.T) {
	ctx := context.Background()
	e := newTestEnv(t)
	orderMigration(t, e.migDir, "1000", "CREATE TABLE t1000 (id INTEGER);\n")
	p := e.provider()
	if _, err := p.Up(ctx); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(e.migDir, "1001_wip.up.sql"), []byte("SELECT 1;"), 0o644); err != nil {
		t.Fatal(err)
	}
	snap, err := p.SchemaDump(ctx, e.dsn)
	if err != nil || snap.HeadVersion != "1000" {
		t.Fatalf("dump = %+v, %v", snap, err)
	}
}
