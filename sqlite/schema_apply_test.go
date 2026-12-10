package sqlite

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/2kims/peng"
)

// richSchemaMigrations writes three migrations covering tables, a
// foreign key, an index, a view and a trigger.
func richSchemaMigrations(e *testEnv) {
	e.writeMigration("20260101000001", "widgets",
		"CREATE TABLE widgets (\n  id INTEGER PRIMARY KEY AUTOINCREMENT,\n  name TEXT NOT NULL UNIQUE\n);\n",
		"DROP TABLE widgets;\n")
	e.writeMigration("20260101000002", "gadgets",
		"CREATE TABLE gadgets (id INTEGER PRIMARY KEY, widget_id INTEGER NOT NULL REFERENCES widgets(id) ON DELETE CASCADE, note TEXT);\nCREATE INDEX gadgets_widget_idx ON gadgets(widget_id);\n",
		"DROP TABLE gadgets;\n")
	e.writeMigration("20260101000003", "views_and_triggers",
		"ALTER TABLE widgets ADD COLUMN updated_at TEXT;\n"+
			"CREATE VIEW widget_counts AS SELECT w.name, count(g.id) AS n FROM widgets w LEFT JOIN gadgets g ON g.widget_id = w.id GROUP BY w.id;\n"+
			"CREATE TRIGGER widgets_touch AFTER UPDATE OF name ON widgets BEGIN\n  UPDATE widgets SET updated_at = 'now' WHERE id = NEW.id;\nEND;\n",
		"DROP TRIGGER widgets_touch;\nDROP VIEW widget_counts;\n")
}

// otherDB returns a test env sharing e's migrations directory but with
// its own, not yet existing, database file.
func otherDB(t *testing.T, e *testEnv) *testEnv {
	t.Helper()
	o := *e
	o.t = t
	var err error
	o.dsn, err = NormalizeDSN(filepath.Join(t.TempDir(), "other.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	o.path = scratchPathOf(t, o.dsn)
	return &o
}

func dumpOf(t *testing.T, dsn string) string {
	t.Helper()
	dump, err := dumpReadOnly(t.Context(), dsn)
	if err != nil {
		t.Fatalf("dump %s: %v", dsn, err)
	}
	return dump
}

func TestSchemaApply_RecreatesSchemaAndBackfillsBookkeeping(t *testing.T) {
	ctx := testCtx(t)
	src := newTestEnv(t)
	richSchemaMigrations(src)
	sp := src.provider()
	if _, err := sp.Up(ctx); err != nil {
		t.Fatal(err)
	}
	snap, err := sp.SchemaDump(ctx, src.dsn)
	if err != nil {
		t.Fatal(err)
	}
	if snap.Dialect != peng.DialectSQLite || snap.HeadVersion != "20260101000003" || snap.SQL == "" {
		t.Fatalf("snapshot = %+v", snap)
	}
	// Round-trip through the snapshot file, as `schema dump` then
	// `schema apply` do.
	snapPath := filepath.Join(t.TempDir(), "schema.sql")
	if err := snap.WriteTo(snapPath); err != nil {
		t.Fatal(err)
	}
	snap, err = peng.ReadSnapshot(snapPath)
	if err != nil {
		t.Fatal(err)
	}

	dst := otherDB(t, src)
	dp := dst.provider()
	if err := dp.SchemaApply(ctx, snap); err != nil {
		t.Fatalf("SchemaApply: %v", err)
	}
	if got := dumpOf(t, dst.dsn); got != snap.SQL {
		t.Fatalf("applied schema differs from the snapshot\n--- snapshot\n%s\n--- applied\n%s", snap.SQL, got)
	}

	applied, err := dp.Store().ListMigrations(ctx, dst.helperDB())
	if err != nil {
		t.Fatal(err)
	}
	if len(applied) != 3 {
		t.Fatalf("backfilled %d rows, want 3: %+v", len(applied), applied)
	}
	for _, r := range applied {
		if r.Checksum != "" {
			t.Errorf("row %s checksum = %q, want empty (snapshot sentinel)", r.Version, r.Checksum)
		}
	}
	statuses, err := dp.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range statuses {
		if !s.Applied || s.ChecksumChanged {
			t.Errorf("status %s: applied=%v checksumChanged=%v", s.Migration.Version, s.Applied, s.ChecksumChanged)
		}
	}
	report, err := dp.Drift(ctx)
	if err != nil || len(report.Issues) != 0 {
		t.Fatalf("drift after SchemaApply = %+v, %v", report.Issues, err)
	}
	// Foreign keys work in the recreated schema.
	db := dst.helperDB()
	dst.exec(db, "INSERT INTO widgets (name) VALUES ('w')")
	dst.exec(db, "INSERT INTO gadgets (widget_id) VALUES (1)")
	dst.exec(db, "DELETE FROM widgets")
	if n := dst.queryInt(db, "SELECT count(*) FROM gadgets"); n != 0 {
		t.Errorf("ON DELETE CASCADE did not fire in the recreated schema (%d gadgets left)", n)
	}

	// A second apply is refused: the database is no longer fresh.
	if err := dp.SchemaApply(ctx, snap); err == nil || !strings.Contains(err.Error(), "non-fresh") {
		t.Fatalf("second SchemaApply error = %v", err)
	}

	// Only migrations up to the snapshot's head are backfilled; a
	// newer one stays pending.
	partial := *snap
	partial.HeadVersion = "20260101000002"
	dst2 := otherDB(t, src)
	dp2 := dst2.provider()
	if err := dp2.SchemaApply(ctx, &partial); err != nil {
		t.Fatalf("SchemaApply(head=2): %v", err)
	}
	applied, err = dp2.Store().ListMigrations(ctx, dst2.helperDB())
	if err != nil {
		t.Fatal(err)
	}
	if len(applied) != 2 || applied[len(applied)-1].Version != "20260101000002" {
		t.Fatalf("backfilled %+v, want versions 1 and 2", applied)
	}
}

func TestSchemaApply_RefusesDatabaseWithSchema(t *testing.T) {
	ctx := testCtx(t)
	e := newTestEnv(t)
	richSchemaMigrations(e)
	snap := &peng.Snapshot{Dialect: peng.DialectSQLite, HeadVersion: "20260101000001", DumpedAt: time.Now(),
		SQL: "CREATE TABLE widgets (id INTEGER PRIMARY KEY);\n"}

	db := e.helperDB()
	e.exec(db, "CREATE TABLE unrelated (x INTEGER)")
	p := e.provider()
	err := p.SchemaApply(ctx, snap)
	if err == nil || !strings.Contains(err.Error(), "already has a schema") {
		t.Fatalf("SchemaApply on a database with tables error = %v", err)
	}
	if n := e.queryInt(db, "SELECT count(*) FROM sqlite_schema WHERE name = 'widgets'"); n != 0 {
		t.Fatal("the snapshot was applied anyway")
	}
	if n := e.queryInt(db, "SELECT count(*) FROM peng_migrations"); n != 0 {
		t.Fatalf("%d bookkeeping rows written by a refused apply", n)
	}
}

func TestSchemaApply_IsAtomic(t *testing.T) {
	ctx := testCtx(t)
	e := newTestEnv(t)
	richSchemaMigrations(e)
	p := e.provider()
	snap := &peng.Snapshot{Dialect: peng.DialectSQLite, HeadVersion: "20260101000003",
		SQL: "CREATE TABLE ok (x INTEGER);\nCREATE TABLE broken (x INTEGER REFERENCES;\n"}
	if err := p.SchemaApply(ctx, snap); err == nil {
		t.Fatal("SchemaApply of broken SQL succeeded")
	}
	db := e.helperDB()
	if n := e.queryInt(db, "SELECT count(*) FROM sqlite_schema WHERE name = 'ok'"); n != 0 {
		t.Fatal("part of a failed snapshot was committed")
	}
	if n := e.queryInt(db, "SELECT count(*) FROM peng_migrations"); n != 0 {
		t.Fatalf("%d bookkeeping rows committed by a failed apply", n)
	}

	// Transaction control in the snapshot is refused before anything
	// runs.
	snap.SQL = "CREATE TABLE ok (x INTEGER);\nCOMMIT;\n"
	if err := p.SchemaApply(ctx, snap); err == nil || !strings.Contains(err.Error(), "COMMIT") {
		t.Fatalf("SchemaApply with COMMIT error = %v", err)
	}
}

func TestSchemaApply_RejectsOtherDialect(t *testing.T) {
	ctx := testCtx(t)
	e := newTestEnv(t)
	richSchemaMigrations(e)
	p := e.provider()

	err := p.SchemaApply(ctx, &peng.Snapshot{Dialect: peng.DialectPostgres, HeadVersion: "20260101000001",
		SQL: "CREATE TABLE widgets (id integer);\n"})
	if err == nil {
		t.Fatal("SchemaApply accepted a postgres snapshot")
	}
	for _, want := range []string{`"postgres"`, "sqlite"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not mention %s", err, want)
		}
	}
	if err := p.SchemaApply(ctx, &peng.Snapshot{SQL: "CREATE TABLE t (x);"}); err == nil {
		t.Fatal("SchemaApply accepted a snapshot without a dialect")
	}
	if err := p.SchemaApply(ctx, nil); err == nil {
		t.Fatal("SchemaApply accepted a nil snapshot")
	}
	// The database was not touched, not even created.
	if _, err := os.Stat(e.path); !os.IsNotExist(err) {
		t.Fatalf("a refused SchemaApply created the database (stat err %v)", err)
	}
}
