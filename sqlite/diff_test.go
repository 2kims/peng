package sqlite

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/2kims/peng"
)

const (
	migWidgetsUp   = "CREATE TABLE widgets (id INTEGER PRIMARY KEY, name TEXT NOT NULL);\nINSERT INTO widgets (name) VALUES ('w1');\n"
	migWidgetsDown = "DROP TABLE widgets;\n"
	migGadgetsUp   = "CREATE TABLE gadgets (\n  id INTEGER PRIMARY KEY,\n  widget_id INTEGER NOT NULL REFERENCES widgets(id)\n);\nCREATE INDEX gadgets_widget_idx ON gadgets(widget_id);\n"
	migGadgetsDown = "DROP TABLE gadgets;\n"
)

// envWithPending returns a test env whose live database has the
// widgets migration applied and the gadgets migration pending.
func envWithPending(t *testing.T) (*testEnv, *Provider) {
	t.Helper()
	e := newTestEnv(t)
	e.writeMigration("20260101000001", "widgets", migWidgetsUp, migWidgetsDown)
	p := e.provider()
	if _, err := p.Up(t.Context()); err != nil {
		t.Fatal(err)
	}
	e.writeMigration("20260101000002", "gadgets", migGadgetsUp, migGadgetsDown)
	return e, p
}

// scratchIn returns the DSN of a not-yet-existing database file in
// its own directory.
func scratchIn(t *testing.T) (dsn, path string) {
	t.Helper()
	dsn, err := NormalizeDSN(filepath.Join(t.TempDir(), "scratch.db"), "")
	if err != nil {
		t.Fatal(err)
	}
	return dsn, scratchPathOf(t, dsn)
}

func appliedCount(t *testing.T, e *testEnv) int64 {
	t.Helper()
	db, err := openReadOnly(t.Context(), e.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	return e.queryInt(db, "SELECT count(*) FROM peng_migrations")
}

func TestSchemaDiff_PendingMigrationShowsUp(t *testing.T) {
	ctx := testCtx(t)
	e, p := envWithPending(t)
	scratch, _ := scratchIn(t)
	before := fileChecksum(t, e.path)

	diff, err := p.SchemaDiff(ctx, e.dsn, scratch)
	if err != nil {
		t.Fatalf("SchemaDiff: %v", err)
	}
	for _, want := range []string{
		"--- live\n",
		"+++ migrations\n",
		"+CREATE TABLE gadgets (\n",
		"+CREATE INDEX gadgets_widget_idx ON gadgets(widget_id);\n",
	} {
		if !strings.Contains(diff, want) {
			t.Errorf("diff missing %q:\n%s", want, diff)
		}
	}
	if strings.Contains(diff, "-CREATE TABLE widgets") || strings.Contains(diff, "+CREATE TABLE widgets") {
		t.Errorf("widgets is in both databases and must not be a change:\n%s", diff)
	}
	if strings.Contains(diff, "peng_migrations") {
		t.Errorf("bookkeeping tables leaked into the diff:\n%s", diff)
	}

	// Live is untouched: nothing was applied to it.
	if fileChecksum(t, e.path) != before {
		t.Error("SchemaDiff changed the live database file")
	}
	if n := appliedCount(t, e); n != 1 {
		t.Errorf("live has %d applied migrations, want 1", n)
	}

	// A manual change to live shows up as a `-` line.
	e.exec(e.helperDB(), "CREATE TABLE manual_edit (x INTEGER)")
	scratch2, _ := scratchIn(t)
	diff, err = p.SchemaDiff(ctx, e.dsn, scratch2)
	if err != nil {
		t.Fatalf("SchemaDiff: %v", err)
	}
	if !strings.Contains(diff, "-CREATE TABLE manual_edit (x INTEGER);\n") {
		t.Errorf("diff does not show the table only live has:\n%s", diff)
	}
}

func TestSchemaDiff_NoPendingIsEmpty(t *testing.T) {
	ctx := testCtx(t)
	e, p := envWithPending(t)
	if _, err := p.Up(ctx); err != nil {
		t.Fatal(err)
	}
	scratch, scratchPath := scratchIn(t)

	diff, err := p.SchemaDiff(ctx, e.dsn, scratch)
	if err != nil {
		t.Fatalf("SchemaDiff: %v", err)
	}
	if diff != "" {
		t.Fatalf("diff = %q, want empty when live matches the migrations", diff)
	}
	// The scratch really got the migrations: the empty diff is not two
	// empty dumps.
	db, err := openReadOnly(ctx, scratch)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	dump, err := DumpSchema(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(dump, "CREATE TABLE gadgets") || !strings.Contains(dump, "CREATE TABLE widgets") {
		t.Fatalf("scratch %s dump lacks the migrated tables:\n%s", scratchPath, dump)
	}
}

func TestSchemaDiff_InsideWithScratchComparesAgainstAllMigrations(t *testing.T) {
	ctx := testCtx(t)
	isolateTempDir(t)
	e, p := envWithPending(t)
	e.exec(e.helperDB(), "CREATE TABLE manual_edit (x INTEGER)")

	// WithScratch hands out a copy of live; SchemaDiff must still build
	// the "migrations" side from an empty database, or manual_edit
	// would be on both sides.
	var diff string
	err := p.WithScratch(ctx, e.dsn, func(scratch string) error {
		var err error
		diff, err = p.SchemaDiff(ctx, e.dsn, scratch)
		return err
	})
	if err != nil {
		t.Fatalf("SchemaDiff in WithScratch: %v", err)
	}
	if !strings.Contains(diff, "-CREATE TABLE manual_edit") || !strings.Contains(diff, "+CREATE TABLE gadgets") {
		t.Fatalf("diff should drop manual_edit and add gadgets:\n%s", diff)
	}
}

func TestSchemaDiff_RejectsSameOrNonEmptyScratch(t *testing.T) {
	ctx := testCtx(t)
	e, p := envWithPending(t)

	if _, err := p.SchemaDiff(ctx, e.dsn, e.path); err == nil || !strings.Contains(err.Error(), "different databases") {
		t.Fatalf("SchemaDiff(live, live) error = %v", err)
	}
	if _, err := p.SchemaDiff(ctx, e.dsn, ""); err == nil {
		t.Fatal("SchemaDiff with an empty scratch DSN succeeded")
	}

	// A scratch the caller supplied that already has a schema is not
	// overwritten.
	scratch, scratchPath := scratchIn(t)
	db, err := Open(ctx, scratch, true)
	if err != nil {
		t.Fatal(err)
	}
	e.exec(db, "CREATE TABLE precious (x INTEGER)")
	_ = db.Close()
	if _, err := p.SchemaDiff(ctx, e.dsn, scratch); err == nil || !strings.Contains(err.Error(), "not empty") {
		t.Fatalf("SchemaDiff on a non-empty scratch error = %v", err)
	}
	db, err = openReadOnly(ctx, scratch)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if n := e.queryInt(db, "SELECT count(*) FROM sqlite_schema WHERE name = 'gadgets'"); n != 0 {
		t.Fatalf("migrations were applied to the non-empty scratch %s", scratchPath)
	}
}

func TestSchemaPreview_LiveUnchanged(t *testing.T) {
	ctx := testCtx(t)
	tmp := isolateTempDir(t)
	e, p := envWithPending(t)
	before := fileChecksum(t, e.path)

	var diff string
	err := p.WithScratch(ctx, e.dsn, func(scratch string) error {
		var err error
		diff, err = p.SchemaPreview(ctx, e.dsn, scratch)
		return err
	})
	if err != nil {
		t.Fatalf("SchemaPreview: %v", err)
	}
	for _, want := range []string{
		"--- before (live)\n",
		"+++ after (live + pending)\n",
		"+CREATE TABLE gadgets (\n",
		"+CREATE INDEX gadgets_widget_idx ON gadgets(widget_id);\n",
	} {
		if !strings.Contains(diff, want) {
			t.Errorf("preview missing %q:\n%s", want, diff)
		}
	}
	if strings.Contains(diff, "+CREATE TABLE widgets") {
		t.Errorf("the applied migration shows up as pending:\n%s", diff)
	}

	if after := fileChecksum(t, e.path); after != before {
		t.Fatal("SchemaPreview changed the live database file")
	}
	if n := appliedCount(t, e); n != 1 {
		t.Errorf("live has %d applied migrations, want 1", n)
	}
	assertDirEmpty(t, tmp)

	// Nothing pending: an empty preview.
	if _, err := p.Up(ctx); err != nil {
		t.Fatal(err)
	}
	err = p.WithScratch(ctx, e.dsn, func(scratch string) error {
		var err error
		diff, err = p.SchemaPreview(ctx, e.dsn, scratch)
		return err
	})
	if err != nil || diff != "" {
		t.Fatalf("SchemaPreview with nothing pending = %q, %v; want empty", diff, err)
	}
}

func TestSchemaPreview_ExternalScratch(t *testing.T) {
	ctx := testCtx(t)
	e, p := envWithPending(t)
	before := fileChecksum(t, e.path)

	t.Run("missing file is a copy of live", func(t *testing.T) {
		scratch, _ := scratchIn(t)
		diff, err := p.SchemaPreview(ctx, e.dsn, scratch)
		if err != nil {
			t.Fatalf("SchemaPreview: %v", err)
		}
		if !strings.Contains(diff, "+CREATE TABLE gadgets (\n") || strings.Contains(diff, "+CREATE TABLE widgets") {
			t.Fatalf("preview:\n%s", diff)
		}
		db, err := openReadOnly(ctx, scratch)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		if n := e.queryInt(db, "SELECT count(*) FROM widgets"); n != 1 {
			t.Errorf("scratch copy has %d widgets, want live's 1 row", n)
		}
	})

	t.Run("empty database gets live's schema and bookkeeping", func(t *testing.T) {
		scratch, _ := scratchIn(t)
		db, err := Open(ctx, scratch, true)
		if err != nil {
			t.Fatal(err)
		}
		e.exec(db, "PRAGMA user_version = 7") // a non-zero-length, schema-less file
		_ = db.Close()

		diff, err := p.SchemaPreview(ctx, e.dsn, scratch)
		if err != nil {
			t.Fatalf("SchemaPreview: %v", err)
		}
		if !strings.Contains(diff, "+CREATE TABLE gadgets (\n") || strings.Contains(diff, "+CREATE TABLE widgets") {
			t.Fatalf("preview:\n%s", diff)
		}
	})

	t.Run("relative path resolves against the working directory", func(t *testing.T) {
		t.Chdir(t.TempDir())
		diff, err := p.SchemaPreview(ctx, e.dsn, "sqlite:scratch.db")
		if err != nil {
			t.Fatalf("SchemaPreview: %v", err)
		}
		if !strings.Contains(diff, "+CREATE TABLE gadgets (\n") {
			t.Fatalf("preview:\n%s", diff)
		}
		if _, err := os.Stat("scratch.db"); err != nil {
			t.Fatalf("scratch not created in the working directory: %v", err)
		}
	})

	if fileChecksum(t, e.path) != before {
		t.Fatal("SchemaPreview changed the live database file")
	}
}

func TestSchemaPreview_MissingLive(t *testing.T) {
	ctx := testCtx(t)
	isolateTempDir(t)
	e := newTestEnv(t)
	e.writeMigration("20260101000001", "widgets", migWidgetsUp, migWidgetsDown)
	p := e.provider()

	var diff string
	err := p.WithScratch(ctx, e.dsn, func(scratch string) error {
		var err error
		diff, err = p.SchemaPreview(ctx, e.dsn, scratch)
		return err
	})
	if err != nil {
		t.Fatalf("SchemaPreview: %v", err)
	}
	if !strings.Contains(diff, "+CREATE TABLE widgets") {
		t.Fatalf("preview on a missing live database:\n%s", diff)
	}
	if _, err := os.Stat(e.path); !os.IsNotExist(err) {
		t.Fatalf("SchemaPreview created the live database (stat err %v)", err)
	}
}

func TestSchemaPreviewModels_BeforeAfter(t *testing.T) {
	ctx := testCtx(t)
	isolateTempDir(t)
	e, p := envWithPending(t)
	liveSum := fileChecksum(t, e.path)

	var (
		diff          string
		before, after *peng.Schema
	)
	err := p.WithScratch(ctx, e.dsn, func(scratch string) error {
		var err error
		diff, before, after, err = p.SchemaPreviewModels(ctx, e.dsn, scratch)
		return err
	})
	if err != nil {
		t.Fatalf("SchemaPreviewModels: %v", err)
	}
	if !strings.Contains(diff, "+CREATE TABLE gadgets (\n") {
		t.Errorf("diff:\n%s", diff)
	}
	tableNames := func(s *peng.Schema) []string {
		var out []string
		for _, tb := range s.Tables {
			out = append(out, tb.Name)
		}
		return out
	}
	if before == nil || after == nil {
		t.Fatalf("before = %v, after = %v; want both models", before, after)
	}
	if got := strings.Join(tableNames(before), ","); got != "widgets" {
		t.Errorf("before tables = %s, want widgets", got)
	}
	if got := strings.Join(tableNames(after), ","); got != "gadgets,widgets" {
		t.Errorf("after tables = %s, want gadgets,widgets", got)
	}
	if before.Dialect != peng.DialectSQLite || after.Dialect != peng.DialectSQLite {
		t.Errorf("dialects = %q, %q", before.Dialect, after.Dialect)
	}
	if len(before.ForeignKeys) != 0 || len(after.ForeignKeys) != 1 {
		t.Errorf("foreign keys before/after = %d/%d, want 0/1", len(before.ForeignKeys), len(after.ForeignKeys))
	}

	// The before model is exactly what the live database reports.
	liveModel, err := p.SchemaModel(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := strings.Join(tableNames(liveModel), ","), strings.Join(tableNames(before), ","); got != want {
		t.Errorf("live model tables %s != before %s", got, want)
	}
	if fileChecksum(t, e.path) != liveSum {
		t.Fatal("SchemaPreviewModels changed the live database file")
	}
}
