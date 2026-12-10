package sqlite

import (
	"context"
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
	// (the Provider's pool has only that one) ...
	if got := e.fkPragma(p.db); got != 1 {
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
	if got := e.fkPragma(p.db); got != 1 {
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
	if got := e.fkPragma(p.db); got != 1 {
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
	if got := e.fkPragma(p.db); got != 1 {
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
	if got := e.fkPragma(p.db); got != 1 {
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
