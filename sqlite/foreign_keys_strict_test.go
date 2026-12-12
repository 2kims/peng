package sqlite

import (
	"strings"
	"testing"
)

const strictDirective = "-- peng:foreign_keys off-strict"

func TestForeignKeysDirective_OffStrict(t *testing.T) {
	cases := []struct {
		body    string
		mode    fkMode
		wantErr string
	}{
		{"-- peng:foreign_keys off-strict\nSELECT 1;", fkOffStrict, ""},
		{"-- PENG:FOREIGN_KEYS OFF-STRICT\n", fkOffStrict, ""},
		{"\n  --peng:foreign_keys\tOff-Strict  \n", fkOffStrict, ""},
		{"\ufeff-- peng:foreign_keys off-strict", fkOffStrict, ""},
		{"-- peng:foreign_keys off-strİct", fkOffStrict, ""}, // strings.ToLower maps U+0130 to i
		{"-- peng:foreign_keys off\n", fkOff, ""},
		{"-- peng:foreign_keys on\n", fkOn, ""},
		{"-- peng:foreign_keys off strict\n", fkOn, ""},
		{"-- peng:foreign_keys off-strict please\n", fkOn, ""},
		{"-- peng:foreign_keys off-strict2\n", fkOn, `unknown value "off-strict2"`},
		{"-- peng:foreign_keys offstrict\n", fkOn, `unknown value "offstrict"`},
		{"-- peng:foreign_keys off_strict\n", fkOn, `unknown value "off_strict"`},
		{"-- peng:foreign_keys off-\n", fkOn, `unknown value "off-"`},
		{"-- peng:foreign_keys strict\n", fkOn, `unknown value "strict"`},
		{"-- peng:foreign_keys off-\u017ftrict\n", fkOn, "unknown value"}, // U+017F does not lower-case to s
		{"SELECT 1;\n-- peng:foreign_keys off-strict\n", fkOn, "must be the first line"},
		{"-- peng:foreign_keys on\n-- peng:foreign_keys off-strict\n", fkOn, "must be the first line"},
	}
	for _, c := range cases {
		mode, err := foreignKeysDirectiveMode("m.up.sql", c.body)
		if c.wantErr != "" {
			if err == nil || !strings.Contains(err.Error(), c.wantErr) {
				t.Errorf("%q: err = %v, want %q", c.body, err, c.wantErr)
			}
			continue
		}
		if err != nil || mode != c.mode {
			t.Errorf("%q: mode = %v, err = %v; want %v", c.body, mode, err, c.mode)
		}
		// The bool form is true for both off values.
		off, err := foreignKeysDirective("m.up.sql", c.body)
		if err != nil || off != (c.mode != fkOn) {
			t.Errorf("%q: off = %v, err = %v", c.body, off, err)
		}
	}
}

// strictEnv applies a parent/child schema and plants orphans outside
// peng.
func strictEnv(t *testing.T, orphans ...string) (*testEnv, *Provider) {
	e := newTestEnv(t)
	e.writeMigration(v1, "schema",
		"CREATE TABLE authors (id INTEGER PRIMARY KEY);\n"+
			"CREATE TABLE notes (author_id INTEGER REFERENCES authors (id), body TEXT NOT NULL);\n"+
			"INSERT INTO authors (id) VALUES (1);\n"+
			"INSERT INTO notes (author_id, body) VALUES (1, 'ok');\n",
		"SELECT 1;\n")
	p := e.singleConnProvider()
	if _, err := p.Up(testCtx(t)); err != nil {
		t.Fatalf("Up v1: %v", err)
	}
	if len(orphans) > 0 {
		e.insertOrphans(orphans...)
	}
	return e, p
}

const rebuildNotes = "CREATE TABLE notes_new (author_id INTEGER REFERENCES authors (id), body TEXT NOT NULL, pinned INTEGER NOT NULL DEFAULT 0);\n" +
	"INSERT INTO notes_new (author_id, body) SELECT author_id, body FROM notes;\n" +
	"DROP TABLE notes;\n" +
	"ALTER TABLE notes_new RENAME TO notes;\n"

func TestUp_ForeignKeysOffStrictRejectsPreexistingOrphan(t *testing.T) {
	e, p := strictEnv(t, "INSERT INTO notes (author_id, body) VALUES (777, 'orphan')")
	e.writeMigration(v2, "rebuild_notes", strictDirective+"\n"+rebuildNotes, "SELECT 1;\n")
	_, err := p.Up(testCtx(t))
	want := v2 + "_rebuild_notes.up.sql ran with foreign keys off-strict and left foreign key violation(s): notes(author_id) = (777) → authors (existing rows: 1, new rows: 0); the migration was rolled back"
	if err == nil || !strings.HasSuffix(err.Error(), want) {
		t.Fatalf("Up: err = %v\nwant suffix of %s", err, want)
	}
	helper := e.helperDB()
	if n := e.queryInt(helper, "SELECT COUNT(*) FROM pragma_table_info('notes') WHERE name = 'pinned'"); n != 0 {
		t.Fatalf("the rebuild was not rolled back")
	}
	if n := e.queryInt(helper, "SELECT COUNT(*) FROM peng_migrations WHERE version = '"+v2+"'"); n != 0 {
		t.Fatalf("failed migration recorded")
	}
	if got := e.fkOnSameConn(p); got != 1 {
		t.Fatalf("PRAGMA foreign_keys after the failure = %d, want 1", got)
	}

	// The same rebuild under plain off passes.
	e.writeMigration(v2, "rebuild_notes", ForeignKeysOffDirective+"\n"+rebuildNotes, "SELECT 1;\n")
	if _, err := p.Up(testCtx(t)); err != nil {
		t.Fatalf("Up under off: %v", err)
	}
}

func TestUp_ForeignKeysOffStrictCountsExistingAndNew(t *testing.T) {
	e, p := strictEnv(t, "INSERT INTO notes (author_id, body) VALUES (777, 'orphan')")
	e.writeMigration(v2, "more", strictDirective+"\n"+
		"INSERT INTO notes (author_id, body) VALUES (777, 'again'), (888, 'new');\n", "SELECT 1;\n")
	_, err := p.Up(testCtx(t))
	want := "ran with foreign keys off-strict and left foreign key violation(s): notes(author_id) = (777) → authors (existing rows: 1, new rows: 1); notes(author_id) = (888) → authors (existing rows: 0, new rows: 1); the migration was rolled back"
	if err == nil || !strings.HasSuffix(err.Error(), want) {
		t.Fatalf("Up: err = %v\nwant suffix %s", err, want)
	}
}

func TestUp_ForeignKeysOffStrictCleanDatabasePasses(t *testing.T) {
	e, p := strictEnv(t)
	e.writeMigration(v2, "rebuild_notes", strictDirective+"\n"+rebuildNotes, "SELECT 1;\n")
	if _, err := p.Up(testCtx(t)); err != nil {
		t.Fatalf("Up: %v", err)
	}
	if n := e.queryInt(e.helperDB(), "SELECT COUNT(*) FROM pragma_table_info('notes') WHERE name = 'pinned'"); n != 1 {
		t.Fatalf("the rebuild was not applied")
	}
	if got := e.fkOnSameConn(p); got != 1 {
		t.Fatalf("PRAGMA foreign_keys = %d, want 1", got)
	}
}

func TestUp_ForeignKeysOffStrictFixingOrphanPasses(t *testing.T) {
	// A strict migration that deletes the orphan leaves none and passes.
	e, p := strictEnv(t, "INSERT INTO notes (author_id, body) VALUES (777, 'orphan')")
	e.writeMigration(v2, "fix", strictDirective+"\nDELETE FROM notes WHERE author_id = 777;\n", "SELECT 1;\n")
	if _, err := p.Up(testCtx(t)); err != nil {
		t.Fatalf("Up: %v", err)
	}
	if n := e.queryInt(e.helperDB(), "SELECT COUNT(*) FROM pragma_foreign_key_check"); n != 0 {
		t.Fatalf("foreign_key_check rows = %d, want 0", n)
	}
}
