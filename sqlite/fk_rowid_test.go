package sqlite

import (
	"strings"
	"testing"
)

// A child table may declare its own column named rowid (or _rowid_, or
// oid, in any case): SQLite then resolves that name to the column, not
// to the rowid PRAGMA foreign_key_check reported. The snapshot reads the
// row through whichever of the three names the table does not declare.
func TestUp_ForeignKeysOffChildDeclaresRowidColumn(t *testing.T) {
	for _, tc := range []struct{ name, cols string }{
		{"rowid", "rowid TEXT"},
		{"rowid_and__rowid_", "RowId TEXT, _ROWID_ TEXT"},
		{"oid", "oid TEXT"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newTestEnv(t)
			e.writeMigration(v1, "schema",
				"CREATE TABLE par (id INTEGER PRIMARY KEY);\n"+
					"CREATE TABLE c ("+tc.cols+", p REFERENCES par (id));\n"+
					"INSERT INTO par (id) VALUES (1);\n"+
					"INSERT INTO c (p) VALUES (1);\n",
				"SELECT 1;\n")
			p := e.provider()
			if _, err := p.Up(testCtx(t)); err != nil {
				t.Fatal(err)
			}
			e.insertOrphans("INSERT INTO c (p) VALUES (777)")

			e.writeMigration(v2, "marker",
				ForeignKeysOffDirective+"\nCREATE TABLE marker (id INTEGER);\n",
				"SELECT 1;\n")
			if _, err := p.Up(testCtx(t)); err != nil {
				t.Fatalf("FK-off migration with a pre-existing orphan in a table with a %s column: %v", tc.name, err)
			}

			e.writeMigration(v3, "new_orphan",
				ForeignKeysOffDirective+"\nINSERT INTO c (p) VALUES (888);\n",
				"SELECT 1;\n")
			_, err := p.Up(testCtx(t))
			if err == nil || !strings.Contains(err.Error(), "new foreign key violation(s): c(p) = (888) → par;") {
				t.Fatalf("new orphan: err = %v", err)
			}
		})
	}
}

// A table that declares rowid, _rowid_ and oid leaves no name for its
// rowid: the snapshot fails with a clear sql error.
func TestUp_ForeignKeysOffChildDeclaresAllRowidNames(t *testing.T) {
	e := newTestEnv(t)
	e.writeMigration(v1, "schema",
		"CREATE TABLE par (id INTEGER PRIMARY KEY);\n"+
			"CREATE TABLE c (rowid TEXT, _rowid_ TEXT, OID TEXT, p REFERENCES par (id));\n",
		"SELECT 1;\n")
	p := e.provider()
	if _, err := p.Up(testCtx(t)); err != nil {
		t.Fatal(err)
	}
	e.insertOrphans("INSERT INTO c (p) VALUES (777)")

	e.writeMigration(v2, "marker",
		ForeignKeysOffDirective+"\nCREATE TABLE marker (id INTEGER);\n",
		"SELECT 1;\n")
	_, err := p.Up(testCtx(t))
	want := "foreign key check before migration: read c rowid 1: the table declares columns named rowid, _rowid_ and oid, so its rowid cannot be selected"
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("err = %v, want it to contain %q", err, want)
	}
	if n := e.queryInt(e.helperDB(), "SELECT COUNT(*) FROM sqlite_schema WHERE name = 'marker'"); n != 0 {
		t.Fatal("the migration was not rolled back")
	}
}

// Table and column names are bytes: a name that is not valid UTF-8 is
// used as it is (the Rust engine's tests pin the same outcome).
func TestUp_ForeignKeysOffNonUTF8Identifiers(t *testing.T) {
	e := newTestEnv(t)
	e.writeMigration(v1, "schema",
		"CREATE TABLE \"par\xff\" (\"id\xfe\" INTEGER PRIMARY KEY);\n"+
			"CREATE TABLE \"c\xff\" (\"p\xff\" REFERENCES \"par\xff\" (\"id\xfe\"));\n"+
			"CREATE TABLE \"w\xff\" (\"p\xff\" INTEGER NOT NULL REFERENCES \"par\xff\", PRIMARY KEY (\"p\xff\")) WITHOUT ROWID;\n"+
			"INSERT INTO \"par\xff\" VALUES (1);\n",
		"SELECT 1;\n")
	p := e.provider()
	if _, err := p.Up(testCtx(t)); err != nil {
		t.Fatal(err)
	}
	e.insertOrphans("INSERT INTO \"c\xff\" VALUES (777)", "INSERT INTO \"w\xff\" VALUES (777)")

	e.writeMigration(v2, "marker",
		ForeignKeysOffDirective+"\nCREATE TABLE marker (id INTEGER);\n",
		"SELECT 1;\n")
	if _, err := p.Up(testCtx(t)); err != nil {
		t.Fatalf("FK-off migration with orphans in tables with non-UTF-8 names: %v", err)
	}

	e.writeMigration(v3, "new_orphans",
		ForeignKeysOffDirective+"\nINSERT INTO \"c\xff\" VALUES (888);\nINSERT INTO \"w\xff\" VALUES (888);\n",
		"SELECT 1;\n")
	_, err := p.Up(testCtx(t))
	want := "new foreign key violation(s): c\xff(p\xff) = (888) → par\xff; w\xff(p\xff) = (888) → par\xff;"
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("err = %v, want it to contain %q", err, want)
	}
}
