package sqlite

import (
	"context"
	"strconv"
	"strings"
	"testing"
)

const (
	v1 = "20260101000001"
	v2 = "20260101000002"
	v3 = "20260101000003"
)

// parentChildSchema creates authors and books, where deleting an
// author cascades to its books.
const parentChildSchema = `CREATE TABLE authors (id INTEGER PRIMARY KEY, name TEXT NOT NULL);
CREATE TABLE books (
    id INTEGER PRIMARY KEY,
    author_id INTEGER NOT NULL REFERENCES authors (id) ON DELETE CASCADE,
    title TEXT NOT NULL
);
INSERT INTO authors (id, name) VALUES (1, 'ann'), (2, 'bob');
INSERT INTO books (id, author_id, title) VALUES (10, 1, 'a1'), (11, 1, 'a2'), (20, 2, 'b1');
`

// rebuildAuthors is the SQLite 12-step rebuild of authors, adding a
// column. With foreign keys on, DROP TABLE authors deletes every
// author first, which cascades to books.
const rebuildAuthors = `CREATE TABLE authors_new (id INTEGER PRIMARY KEY, name TEXT NOT NULL, bio TEXT);
INSERT INTO authors_new (id, name) SELECT id, name FROM authors;
DROP TABLE authors;
ALTER TABLE authors_new RENAME TO authors;
`

func TestUp_ForeignKeysOnByDefault(t *testing.T) {
	e := newTestEnv(t)
	e.writeMigration(v1, "schema", parentChildSchema, "DROP TABLE books;\nDROP TABLE authors;\n")
	e.writeMigration(v2, "drop_ann", "DELETE FROM authors WHERE id = 1;\n", "SELECT 1;\n")
	p := e.singleConnProvider()

	applied, err := p.Up(testCtx(t))
	if err != nil {
		t.Fatalf("Up: %v", err)
	}
	if len(applied) != 2 {
		t.Fatalf("applied %d migrations, want 2", len(applied))
	}
	db := e.helperDB()
	if n := e.queryInt(db, "SELECT COUNT(*) FROM books WHERE author_id = 1"); n != 0 {
		t.Fatalf("ON DELETE CASCADE did not fire during the migration: %d books of author 1 left", n)
	}
	if n := e.queryInt(db, "SELECT COUNT(*) FROM books"); n != 1 {
		t.Fatalf("books = %d, want 1", n)
	}

	// A migration that violates a foreign key fails with FKs on.
	e.writeMigration(v3, "orphan", "INSERT INTO books (id, author_id, title) VALUES (99, 42, 'orphan');\n", "SELECT 1;\n")
	if _, err := p.Up(testCtx(t)); err == nil || !strings.Contains(err.Error(), "FOREIGN KEY") {
		t.Fatalf("Up of an FK-violating migration: err = %v, want a FOREIGN KEY constraint error", err)
	}
	if n := e.queryInt(db, "SELECT COUNT(*) FROM peng_migrations WHERE version = '"+v3+"'"); n != 0 {
		t.Fatalf("failed migration recorded")
	}
}

func TestUp_ForeignKeysOffDirective(t *testing.T) {
	e := newTestEnv(t)
	e.writeMigration(v1, "schema", parentChildSchema, "DROP TABLE books;\nDROP TABLE authors;\n")
	e.writeMigration(v2, "rebuild_authors", ForeignKeysOffDirective+"\n"+rebuildAuthors, "SELECT 1;\n")
	p := e.singleConnProvider()

	applied, err := p.Up(testCtx(t))
	if err != nil {
		t.Fatalf("Up: %v", err)
	}
	if len(applied) != 2 {
		t.Fatalf("applied %d migrations, want 2", len(applied))
	}

	helper := e.helperDB()
	if n := e.queryInt(helper, "SELECT COUNT(*) FROM books"); n != 3 {
		t.Fatalf("books after the rebuild = %d, want 3 (foreign keys were not off: DROP TABLE cascaded)", n)
	}
	if n := e.queryInt(helper, "SELECT COUNT(*) FROM pragma_table_info('authors') WHERE name = 'bio'"); n != 1 {
		t.Fatalf("rebuilt authors has no bio column")
	}
	if n := e.queryInt(helper, "SELECT COUNT(*) FROM peng_migrations"); n != 2 {
		t.Fatalf("peng_migrations rows = %d, want 2", n)
	}

	// Foreign keys are back on: on the connection the migration used
	// (the Provider's write pool has only that one, marked) ...
	if got := e.fkOnSameConn(p); got != 1 {
		t.Fatalf("PRAGMA foreign_keys on the migration's connection = %d, want 1", got)
	}
	// ... and on a new connection.
	fresh, err := Open(context.Background(), e.dsn, false)
	if err != nil {
		t.Fatal(err)
	}
	defer fresh.Close()
	if got := e.fkPragma(fresh); got != 1 {
		t.Fatalf("PRAGMA foreign_keys on a new connection = %d, want 1", got)
	}
	// And they are enforced again through the Provider: deleting an
	// author cascades.
	if _, err := p.RunSQL(testCtx(t), "DELETE FROM authors WHERE id = 1", 0); err != nil {
		t.Fatal(err)
	}
	if n := e.queryInt(helper, "SELECT COUNT(*) FROM books"); n != 1 {
		t.Fatalf("books after deleting author 1 = %d, want 1 (cascade did not fire)", n)
	}
}

func TestUp_ForeignKeysOffRejectsNewViolations(t *testing.T) {
	e := newTestEnv(t)
	e.writeMigration(v1, "schema", parentChildSchema, "DROP TABLE books;\nDROP TABLE authors;\n")
	e.writeMigration(v2, "bad_rebuild",
		ForeignKeysOffDirective+"\n"+rebuildAuthors+
			"CREATE TABLE marker (id INTEGER);\n"+
			"INSERT INTO books (id, author_id, title) VALUES (99, 42, 'orphan');\n",
		"SELECT 1;\n")
	p := e.singleConnProvider()

	applied, err := p.Up(testCtx(t))
	if err == nil {
		t.Fatal("Up succeeded although the migration left a dangling foreign key")
	}
	for _, want := range []string{"foreign key violation", "books", "authors", "rolled back"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not mention %q", err, want)
		}
	}
	if len(applied) != 1 || applied[0].Version != v1 {
		t.Fatalf("Up returned %+v, want only v1", applied)
	}

	helper := e.helperDB()
	if n := e.queryInt(helper, "SELECT COUNT(*) FROM sqlite_schema WHERE name IN ('marker', 'authors_new')"); n != 0 {
		t.Fatalf("the failed migration's DDL was not rolled back")
	}
	if n := e.queryInt(helper, "SELECT COUNT(*) FROM books WHERE id = 99"); n != 0 {
		t.Fatalf("the orphan row was not rolled back")
	}
	if n := e.queryInt(helper, "SELECT COUNT(*) FROM pragma_table_info('authors') WHERE name = 'bio'"); n != 0 {
		t.Fatalf("the rebuild was not rolled back")
	}
	if n := e.queryInt(helper, "SELECT COUNT(*) FROM peng_migrations WHERE version = '"+v2+"'"); n != 0 {
		t.Fatalf("the failed migration has a bookkeeping row")
	}
	if got := e.fkOnSameConn(p); got != 1 {
		t.Fatalf("PRAGMA foreign_keys after the failure = %d, want 1", got)
	}
	st, err := p.Status(testCtx(t))
	if err != nil {
		t.Fatal(err)
	}
	if len(st) != 2 || !st[0].Applied || st[1].Applied {
		t.Fatalf("Status = %+v, want v1 applied and v2 pending", st)
	}
}

func TestUp_ForeignKeysOffIgnoresPreexistingOrphans(t *testing.T) {
	e := newTestEnv(t)
	// notes has no INTEGER PRIMARY KEY, so rebuilding it renumbers its
	// rowids: the check must not mistake the moved orphan for a new one.
	e.writeMigration(v1, "schema",
		"CREATE TABLE authors (id INTEGER PRIMARY KEY);\n"+
			"CREATE TABLE notes (author_id INTEGER REFERENCES authors (id), body TEXT NOT NULL);\n"+
			"INSERT INTO authors (id) VALUES (1);\n"+
			"INSERT INTO notes (author_id, body) VALUES (1, 'ok-1'), (1, 'ok-2');\n",
		"SELECT 1;\n")
	p := e.singleConnProvider()
	if _, err := p.Up(testCtx(t)); err != nil {
		t.Fatalf("Up v1: %v", err)
	}

	// An orphan the database already has, inserted outside peng with
	// foreign keys off.
	helper := e.helperDB()
	conn, err := helper.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"PRAGMA foreign_keys = OFF", "INSERT INTO notes (author_id, body) VALUES (777, 'orphan')", "PRAGMA foreign_keys = ON"} {
		if _, err := conn.ExecContext(context.Background(), q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	_ = conn.Close()
	if n := e.queryInt(helper, "SELECT COUNT(*) FROM pragma_foreign_key_check"); n != 1 {
		t.Fatalf("setup: foreign_key_check rows = %d, want 1", n)
	}

	e.writeMigration(v2, "rebuild_notes",
		ForeignKeysOffDirective+"\n"+
			"CREATE TABLE notes_new (author_id INTEGER REFERENCES authors (id), body TEXT NOT NULL, pinned INTEGER NOT NULL DEFAULT 0);\n"+
			"INSERT INTO notes_new (author_id, body) SELECT author_id, body FROM notes ORDER BY rowid DESC;\n"+
			"DROP TABLE notes;\n"+
			"ALTER TABLE notes_new RENAME TO notes;\n",
		"SELECT 1;\n")
	applied, err := p.Up(testCtx(t))
	if err != nil {
		t.Fatalf("Up with a pre-existing orphan: %v", err)
	}
	if len(applied) != 1 || applied[0].Version != v2 {
		t.Fatalf("Up applied %+v, want v2", applied)
	}
	if n := e.queryInt(helper, "SELECT COUNT(*) FROM notes"); n != 3 {
		t.Fatalf("notes = %d, want 3", n)
	}
	if n := e.queryInt(helper, "SELECT COUNT(*) FROM pragma_foreign_key_check"); n != 1 {
		t.Fatalf("foreign_key_check rows after the migration = %d, want the 1 pre-existing orphan", n)
	}
	if got := e.fkOnSameConn(p); got != 1 {
		t.Fatalf("PRAGMA foreign_keys after the migration = %d, want 1", got)
	}

	// A second orphan in the same table is still caught.
	e.writeMigration(v3, "another_orphan",
		ForeignKeysOffDirective+"\nINSERT INTO notes (author_id, body) VALUES (888, 'new orphan');\n", "SELECT 1;\n")
	if _, err := p.Up(testCtx(t)); err == nil || !strings.Contains(err.Error(), "foreign key violation") {
		t.Fatalf("Up adding a second orphan: err = %v, want a foreign key violation", err)
	}
}

func TestDown_ForeignKeysOffDirective(t *testing.T) {
	e := newTestEnv(t)
	e.writeMigration(v1, "schema", parentChildSchema, "DROP TABLE books;\nDROP TABLE authors;\n")
	// Up adds a column in place; down removes it with a rebuild, which
	// needs foreign keys off.
	e.writeMigration(v2, "author_bio",
		"ALTER TABLE authors ADD COLUMN bio TEXT;\n",
		ForeignKeysOffDirective+"\n"+
			"CREATE TABLE authors_new (id INTEGER PRIMARY KEY, name TEXT NOT NULL);\n"+
			"INSERT INTO authors_new (id, name) SELECT id, name FROM authors;\n"+
			"DROP TABLE authors;\n"+
			"ALTER TABLE authors_new RENAME TO authors;\n")
	p := e.singleConnProvider()
	if _, err := p.Up(testCtx(t)); err != nil {
		t.Fatalf("Up: %v", err)
	}

	m, err := p.Down(testCtx(t))
	if err != nil {
		t.Fatalf("Down: %v", err)
	}
	if m == nil || m.Version != v2 {
		t.Fatalf("Down reverted %+v, want v2", m)
	}
	helper := e.helperDB()
	if n := e.queryInt(helper, "SELECT COUNT(*) FROM books"); n != 3 {
		t.Fatalf("books after the down rebuild = %d, want 3 (foreign keys were not off)", n)
	}
	if n := e.queryInt(helper, "SELECT COUNT(*) FROM pragma_table_info('authors') WHERE name = 'bio'"); n != 0 {
		t.Fatalf("down did not remove the bio column")
	}
	if n := e.queryInt(helper, "SELECT COUNT(*) FROM peng_migrations WHERE version = '"+v2+"'"); n != 0 {
		t.Fatalf("v2 still recorded after Down")
	}
	if got := e.fkOnSameConn(p); got != 1 {
		t.Fatalf("PRAGMA foreign_keys after Down = %d, want 1", got)
	}

	// A down that leaves a dangling reference fails and keeps the
	// migration applied.
	if _, err := p.Up(testCtx(t)); err != nil {
		t.Fatalf("re-Up: %v", err)
	}
	e.writeMigration(v2, "author_bio",
		"ALTER TABLE authors ADD COLUMN bio TEXT;\n",
		ForeignKeysOffDirective+"\nDELETE FROM authors WHERE id = 2;\nALTER TABLE authors DROP COLUMN bio;\n")
	if _, err := p.Down(testCtx(t)); err == nil || !strings.Contains(err.Error(), "foreign key violation") {
		t.Fatalf("Down leaving an orphan: err = %v, want a foreign key violation", err)
	}
	if n := e.queryInt(helper, "SELECT COUNT(*) FROM authors WHERE id = 2"); n != 1 {
		t.Fatalf("the failed down was not rolled back")
	}
	if n := e.queryInt(helper, "SELECT COUNT(*) FROM peng_migrations WHERE version = '"+v2+"'"); n != 1 {
		t.Fatalf("v2 lost its bookkeeping row after a failed Down")
	}
	if got := e.fkOnSameConn(p); got != 1 {
		t.Fatalf("PRAGMA foreign_keys after the failed Down = %d, want 1", got)
	}
}

func TestForeignKeysDirective_Parsing(t *testing.T) {
	cases := []struct {
		body    string
		off     bool
		wantErr string
	}{
		{"-- peng:foreign_keys off\nSELECT 1;", true, ""},
		{"\n\n  -- PENG:FOREIGN_KEYS OFF  \nSELECT 1;", true, ""},
		{"--peng:foreign_keys off\nSELECT 1;", true, ""},
		{"-- peng:foreign_keys on\nSELECT 1;", false, ""},
		{"SELECT 1;", false, ""},
		{"-- just a comment\nSELECT 1;", false, ""},
		{"SELECT 1;\n-- peng:foreign_keys off\n", false, "must be the first line"},
		{"-- peng:foreign_keys of\nSELECT 1;", false, "unknown value"},
	}
	for _, c := range cases {
		off, err := foreignKeysDirective("m.up.sql", c.body)
		if c.wantErr != "" {
			if err == nil || !strings.Contains(err.Error(), c.wantErr) {
				t.Errorf("%q: err = %v, want %q", c.body, err, c.wantErr)
			}
			continue
		}
		if err != nil || off != c.off {
			t.Errorf("%q: off = %v, err = %v; want %v", c.body, off, err, c.off)
		}
	}
}

// insertOrphans adds rows to a table outside peng with foreign keys
// off, so the database already violates its foreign keys.
func (e *testEnv) insertOrphans(stmts ...string) {
	e.t.Helper()
	conn, err := e.helperDB().Conn(context.Background())
	if err != nil {
		e.t.Fatal(err)
	}
	defer conn.Close()
	all := append(append([]string{"PRAGMA foreign_keys = OFF"}, stmts...), "PRAGMA foreign_keys = ON")
	for _, q := range all {
		if _, err := conn.ExecContext(context.Background(), q); err != nil {
			e.t.Fatalf("%s: %v", q, err)
		}
	}
}

// orphanSchema is authors and notes (no INTEGER PRIMARY KEY, so a
// rebuild renumbers rowids), with one valid note.
const orphanSchema = "CREATE TABLE authors (id INTEGER PRIMARY KEY);\n" +
	"CREATE TABLE notes (author_id INTEGER REFERENCES authors (id), body TEXT NOT NULL);\n" +
	"INSERT INTO authors (id) VALUES (1);\n" +
	"INSERT INTO notes (author_id, body) VALUES (1, 'ok');\n"

func TestUp_ForeignKeysOffRejectsSwappedOrphan(t *testing.T) {
	e := newTestEnv(t)
	e.writeMigration(v1, "schema", orphanSchema, "SELECT 1;\n")
	p := e.singleConnProvider()
	if _, err := p.Up(testCtx(t)); err != nil {
		t.Fatalf("Up v1: %v", err)
	}
	e.insertOrphans("INSERT INTO notes (author_id, body) VALUES (777, 'old orphan')")

	// Same (notes, authors) pair, same number of violations, but a
	// different dangling key: the database gained a violation.
	e.writeMigration(v2, "swap_orphan",
		ForeignKeysOffDirective+"\n"+
			"DELETE FROM notes WHERE author_id = 777;\n"+
			"INSERT INTO notes (author_id, body) VALUES (888, 'new orphan');\n",
		"SELECT 1;\n")
	applied, err := p.Up(testCtx(t))
	if err == nil {
		t.Fatal("Up succeeded although the migration replaced an orphan with a new one")
	}
	if want := "notes(author_id) = (888) → authors"; !strings.Contains(err.Error(), want) {
		t.Errorf("error %q does not name the new violation %q", err, want)
	}
	// Match the formatted key, not the bare digits: the temp-dir path in
	// the message is random and can contain "777".
	if strings.Contains(err.Error(), "= (777)") {
		t.Errorf("error %q reports the pre-existing orphan as new", err)
	}
	if len(applied) != 0 {
		t.Fatalf("Up applied %+v", applied)
	}
	helper := e.helperDB()
	if n := e.queryInt(helper, "SELECT COUNT(*) FROM peng_migrations WHERE version = '"+v2+"'"); n != 0 {
		t.Fatal("the failed migration has a bookkeeping row")
	}
	if n := e.queryInt(helper, "SELECT COUNT(*) FROM notes WHERE author_id = 777"); n != 1 {
		t.Fatal("the old orphan was not restored: the migration was not rolled back")
	}
	if n := e.queryInt(helper, "SELECT COUNT(*) FROM notes WHERE author_id = 888"); n != 0 {
		t.Fatal("the new orphan survived the rollback")
	}
	if got := e.fkOnSameConn(p); got != 1 {
		t.Fatalf("PRAGMA foreign_keys after the failure = %d, want 1", got)
	}
}

func TestUp_ForeignKeysOffRebuildWithOrphansPasses(t *testing.T) {
	e := newTestEnv(t)
	e.writeMigration(v1, "schema", orphanSchema, "SELECT 1;\n")
	p := e.singleConnProvider()
	if _, err := p.Up(testCtx(t)); err != nil {
		t.Fatalf("Up v1: %v", err)
	}
	e.insertOrphans(
		"INSERT INTO notes (author_id, body) VALUES (777, 'orphan a')",
		"INSERT INTO notes (author_id, body) VALUES (778, 'orphan b')",
	)
	helper := e.helperDB()
	rowidsBefore := e.queryInt(helper, "SELECT group_concat(rowid) = '2,3' FROM (SELECT rowid FROM notes WHERE author_id > 1 ORDER BY author_id)")
	if rowidsBefore != 1 {
		t.Fatal("setup: unexpected orphan rowids")
	}

	// The rebuild copies the rows in reverse, so every rowid changes.
	e.writeMigration(v2, "rebuild_notes",
		ForeignKeysOffDirective+"\n"+
			"CREATE TABLE notes_new (author_id INTEGER REFERENCES authors (id), body TEXT NOT NULL, pinned INTEGER NOT NULL DEFAULT 0);\n"+
			"INSERT INTO notes_new (author_id, body) SELECT author_id, body FROM notes ORDER BY rowid DESC;\n"+
			"DROP TABLE notes;\n"+
			"ALTER TABLE notes_new RENAME TO notes;\n",
		"SELECT 1;\n")
	applied, err := p.Up(testCtx(t))
	if err != nil {
		t.Fatalf("Up of a rebuild carrying two pre-existing orphans: %v", err)
	}
	if len(applied) != 1 || applied[0].Version != v2 {
		t.Fatalf("Up applied %+v, want v2", applied)
	}
	if n := e.queryInt(helper, "SELECT group_concat(rowid) = '2,3' FROM (SELECT rowid FROM notes WHERE author_id > 1 ORDER BY author_id)"); n != 0 {
		t.Fatal("test setup: the rebuild did not renumber the orphans' rowids")
	}
	if n := e.queryInt(helper, "SELECT COUNT(*) FROM pragma_foreign_key_check"); n != 2 {
		t.Fatalf("foreign_key_check rows = %d, want the 2 pre-existing orphans", n)
	}
	if n := e.queryInt(helper, "SELECT COUNT(*) FROM peng_migrations WHERE version = '"+v2+"'"); n != 1 {
		t.Fatal("v2 not recorded")
	}
}

// A rebuild that changes the FK column's affinity turns the stored
// value 777 into the text '777'. That is the same orphan, not a new one.
func TestUp_ForeignKeysOffAffinityChangeKeepsOrphanKey(t *testing.T) {
	e := newTestEnv(t)
	e.writeMigration(v1, "schema", orphanSchema, "SELECT 1;\n")
	p := e.singleConnProvider()
	if _, err := p.Up(testCtx(t)); err != nil {
		t.Fatalf("Up v1: %v", err)
	}
	e.insertOrphans("INSERT INTO notes (author_id, body) VALUES (777, 'orphan')")
	helper := e.helperDB()
	if n := e.queryInt(helper, "SELECT COUNT(*) FROM notes WHERE typeof(author_id) = 'integer' AND author_id = 777"); n != 1 {
		t.Fatal("setup: the orphan is not stored as an integer")
	}

	e.writeMigration(v2, "text_author_id",
		ForeignKeysOffDirective+"\n"+
			"CREATE TABLE notes_new (author_id TEXT REFERENCES authors (id), body TEXT NOT NULL);\n"+
			"INSERT INTO notes_new (author_id, body) SELECT author_id, body FROM notes;\n"+
			"DROP TABLE notes;\n"+
			"ALTER TABLE notes_new RENAME TO notes;\n",
		"SELECT 1;\n")
	if _, err := p.Up(testCtx(t)); err != nil {
		t.Fatalf("Up of a rebuild that only changes the orphan's affinity: %v", err)
	}
	if n := e.queryInt(helper, "SELECT COUNT(*) FROM notes WHERE typeof(author_id) = 'text' AND author_id = '777'"); n != 1 {
		t.Fatal("test setup: the rebuild did not store the orphan as text")
	}
	if n := e.queryInt(helper, "SELECT COUNT(*) FROM peng_migrations WHERE version = '"+v2+"'"); n != 1 {
		t.Fatal("v2 not recorded")
	}
}

// A TEXT key in a DATE-typed column is reported as the stored text, not
// as the time.Time the driver would scan it into.
func TestUp_ForeignKeysOffDateColumnKeyIsStoredText(t *testing.T) {
	e := newTestEnv(t)
	e.writeMigration(v1, "schema",
		"CREATE TABLE days (d DATE PRIMARY KEY);\n"+
			"CREATE TABLE events (id INTEGER PRIMARY KEY, d DATE REFERENCES days (d));\n"+
			"INSERT INTO days VALUES ('2026-01-01');\n"+
			"INSERT INTO events (d) VALUES ('2026-01-01');\n",
		"SELECT 1;\n")
	e.writeMigration(v2, "more_events",
		ForeignKeysOffDirective+"\n"+
			"INSERT INTO events (d) VALUES ('2026-03-03');\n",
		"SELECT 1;\n")
	p := e.singleConnProvider()
	_, err := p.Up(testCtx(t))
	if err == nil {
		t.Fatal("Up accepted a migration that left an orphan date key")
	}
	if !strings.Contains(err.Error(), `events(d) = ("2026-03-03")`) {
		t.Fatalf("error %q does not show the stored text key", err)
	}
	if strings.Contains(err.Error(), "UTC") {
		t.Fatalf("error %q shows a converted time", err)
	}
}

func TestEncodeFKValues(t *testing.T) {
	for _, tc := range []struct {
		vals []any
		want string
	}{
		{[]any{int64(42)}, "(42)"},
		{[]any{"42"}, "(42)"},
		{[]any{float64(1.5)}, "(1.5)"},
		{[]any{"1.5"}, "(1.5)"},
		{[]any{float64(42)}, "(42)"},
		{[]any{int64(-7), "-7"}, "(-7, -7)"},
		// Text that does not print exactly like a number stays text.
		{[]any{"042"}, `("042")`},
		{[]any{" 42"}, `(" 42")`},
		{[]any{"42.0"}, `("42.0")`},
		{[]any{"1e3"}, `("1e3")`},
		{[]any{"-0"}, "(-0)"}, // how float -0 prints
		{[]any{"NaN"}, `("NaN")`},
		{[]any{"+Inf"}, `("+Inf")`},
		{[]any{"abc"}, `("abc")`},
		{[]any{nil, []byte{0x2a}}, "(NULL, x'2a')"},
	} {
		if got := encodeFKValues(tc.vals); got != tc.want {
			t.Errorf("encodeFKValues(%#v) = %s, want %s", tc.vals, got, tc.want)
		}
	}
}

// A second row with the same dangling key as a pre-existing orphan is
// a new violation too: the key's count rose.
func TestUp_ForeignKeysOffRejectsDuplicateOfExistingOrphan(t *testing.T) {
	e := newTestEnv(t)
	e.writeMigration(v1, "schema", orphanSchema, "SELECT 1;\n")
	p := e.singleConnProvider()
	if _, err := p.Up(testCtx(t)); err != nil {
		t.Fatal(err)
	}
	e.insertOrphans("INSERT INTO notes (author_id, body) VALUES (777, 'orphan')")
	e.writeMigration(v2, "same_key",
		ForeignKeysOffDirective+"\nINSERT INTO notes (author_id, body) VALUES (777, 'another');\n", "SELECT 1;\n")
	if _, err := p.Up(testCtx(t)); err == nil || !strings.Contains(err.Error(), "notes(author_id) = (777) → authors") {
		t.Fatalf("Up adding a second row with an existing dangling key: err = %v", err)
	}
}

func TestUp_ForeignKeysOffErrorListsAtMostFiveViolations(t *testing.T) {
	e := newTestEnv(t)
	e.writeMigration(v1, "schema",
		"CREATE TABLE authors (id INTEGER PRIMARY KEY, org TEXT, UNIQUE (id, org));\n"+
			"CREATE TABLE books (id INTEGER PRIMARY KEY, author_id INTEGER, org TEXT, FOREIGN KEY (author_id, org) REFERENCES authors (id, org));\n",
		"SELECT 1;\n")
	var inserts strings.Builder
	for i := 1; i <= 7; i++ {
		inserts.WriteString("INSERT INTO books (author_id, org) VALUES (" + strconv.Itoa(100+i) + ", 'acme');\n")
	}
	e.writeMigration(v2, "many_orphans", ForeignKeysOffDirective+"\n"+inserts.String(), "SELECT 1;\n")
	p := e.provider()
	_, err := p.Up(testCtx(t))
	if err == nil {
		t.Fatal("Up succeeded with 7 new orphans")
	}
	msg := err.Error()
	for _, want := range []string{
		`books(author_id, org) = (101, "acme") → authors`,
		`books(author_id, org) = (105, "acme") → authors`,
		"and 2 more",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("error %q does not contain %q", msg, want)
		}
	}
	if strings.Contains(msg, "(106,") || strings.Contains(msg, "(107,") {
		t.Errorf("error %q lists more than 5 violations", msg)
	}
}

// WITHOUT ROWID tables report no rowid in foreign_key_check; their
// violations are still keyed by content.
func TestUp_ForeignKeysOffWithoutRowidTable(t *testing.T) {
	e := newTestEnv(t)
	e.writeMigration(v1, "schema",
		"CREATE TABLE authors (id INTEGER PRIMARY KEY);\n"+
			"CREATE TABLE tags (author_id INTEGER NOT NULL REFERENCES authors, tag TEXT NOT NULL, PRIMARY KEY (author_id, tag)) WITHOUT ROWID;\n"+
			"INSERT INTO authors (id) VALUES (1);\n"+
			"INSERT INTO tags VALUES (1, 'ok');\n",
		"SELECT 1;\n")
	p := e.provider()
	if _, err := p.Up(testCtx(t)); err != nil {
		t.Fatal(err)
	}
	e.insertOrphans("INSERT INTO tags VALUES (777, 'orphan')")

	e.writeMigration(v2, "rebuild_tags",
		ForeignKeysOffDirective+"\n"+
			"CREATE TABLE tags_new (author_id INTEGER NOT NULL REFERENCES authors, tag TEXT NOT NULL, note TEXT, PRIMARY KEY (author_id, tag)) WITHOUT ROWID;\n"+
			"INSERT INTO tags_new (author_id, tag) SELECT author_id, tag FROM tags;\n"+
			"DROP TABLE tags;\n"+
			"ALTER TABLE tags_new RENAME TO tags;\n",
		"SELECT 1;\n")
	if _, err := p.Up(testCtx(t)); err != nil {
		t.Fatalf("rebuild of a WITHOUT ROWID table carrying an orphan: %v", err)
	}

	e.writeMigration(v3, "swap_tag_orphan",
		ForeignKeysOffDirective+"\nDELETE FROM tags WHERE author_id = 777;\nINSERT INTO tags (author_id, tag) VALUES (888, 'new');\n",
		"SELECT 1;\n")
	if _, err := p.Up(testCtx(t)); err == nil || !strings.Contains(err.Error(), "tags(author_id) = (888) → authors") {
		t.Fatalf("swapped orphan in a WITHOUT ROWID table: err = %v", err)
	}
	if n := e.queryInt(e.helperDB(), "SELECT COUNT(*) FROM tags WHERE author_id = 777"); n != 1 {
		t.Fatal("not rolled back")
	}
}

// SQLite resolves REFERENCES names case-insensitively; a valid row in a
// WITHOUT ROWID child of "REFERENCES P" with table p is not a violation.
func TestUp_ForeignKeysOffWithoutRowidParentNameCase(t *testing.T) {
	e := newTestEnv(t)
	e.writeMigration(v1, "schema",
		"CREATE TABLE p (a INTEGER PRIMARY KEY);\n"+
			"CREATE TABLE w (k TEXT PRIMARY KEY, x REFERENCES P (a)) WITHOUT ROWID;\n"+
			"INSERT INTO p VALUES (1);\n",
		"SELECT 1;\n")
	p := e.singleConnProvider()
	if _, err := p.Up(testCtx(t)); err != nil {
		t.Fatal(err)
	}
	// A pre-existing orphan makes foreign_key_check report w, which sends
	// the check down the WITHOUT ROWID re-derivation.
	e.insertOrphans("INSERT INTO w VALUES ('orphan', 99)")
	e.writeMigration(v2, "valid_row",
		ForeignKeysOffDirective+"\n"+
			"INSERT INTO w VALUES ('ok', 1);\n",
		"SELECT 1;\n")
	if _, err := p.Up(testCtx(t)); err != nil {
		t.Fatalf("Up rejected a valid row: %v", err)
	}
}

// A WITHOUT ROWID child whose FK names a missing parent without columns:
// every non-NULL row is a violation (contract 5.7), not an error.
func TestUp_ForeignKeysOffWithoutRowidMissingParentImplicitKey(t *testing.T) {
	e := newTestEnv(t)
	e.writeMigration(v1, "schema",
		"CREATE TABLE w2 (k TEXT PRIMARY KEY, x REFERENCES gone) WITHOUT ROWID;\n",
		"SELECT 1;\n")
	e.writeMigration(v2, "orphan",
		ForeignKeysOffDirective+"\n"+
			"INSERT INTO w2 VALUES ('a', 5);\n",
		"SELECT 1;\n")
	_, err := e.singleConnProvider().Up(testCtx(t))
	if err == nil || !strings.Contains(err.Error(), "left new foreign key violation(s): w2(x) = (5) → gone") {
		t.Fatalf("got %v, want a violation of w2(x) = (5) → gone", err)
	}
}
