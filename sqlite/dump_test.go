package sqlite

import (
	"context"
	"database/sql"
	"reflect"
	"strings"
	"testing"
)

func dump(t *testing.T, db *sql.DB) string {
	t.Helper()
	s, err := DumpSchema(context.Background(), db)
	if err != nil {
		t.Fatalf("DumpSchema: %v", err)
	}
	return s
}

// expectedFixtureDump is the dump of the fixture, built from its
// statements (already in dump order): each ends with ";", one blank
// line between them, and a final newline.
func expectedFixtureDump() string {
	return strings.Join(fixtureStatements, ";\n\n") + ";\n"
}

func TestDumpSchema_Deterministic(t *testing.T) {
	db, _ := newTestDB(t)
	execAll(t, db, fixtureStatements...)

	first, second := dump(t, db), dump(t, db)
	if first != second {
		t.Fatalf("two dumps differ:\n--- first ---\n%s\n--- second ---\n%s", first, second)
	}
	if want := expectedFixtureDump(); first != want {
		t.Errorf("dump:\n%s\nwant:\n%s", first, want)
	}

	// Same objects created in a different order (view before its
	// table, child table before its parent, indexes reversed, trigger
	// before the indexes) give the same dump.
	other, _ := newTestDB(t)
	execAll(t, other,
		fixtureOrderTotals,
		fixtureOrders,
		fixtureOrdersTouch,
		fixtureOrdersCustomerIdx,
		fixtureCustomers,
		fixtureCustomersNameKey,
	)
	if got := dump(t, other); got != first {
		t.Errorf("dump depends on creation order:\n--- reordered ---\n%s\n--- original ---\n%s", got, first)
	}
}

func TestDumpSchema_RoundTrip(t *testing.T) {
	ctx := context.Background()
	src, _ := newTestDB(t)
	execAll(t, src, fixtureStatements...)
	// More shapes: WITHOUT ROWID, AUTOINCREMENT (creates
	// sqlite_sequence), a partial and an expression index, a view on a
	// view, an INSTEAD OF trigger on a view, a column added by ALTER.
	execAll(t, src,
		`CREATE TABLE tags (name TEXT PRIMARY KEY, weight REAL NOT NULL DEFAULT 1.0) WITHOUT ROWID`,
		`CREATE TABLE audit (id INTEGER PRIMARY KEY AUTOINCREMENT, msg TEXT)`,
		`ALTER TABLE audit ADD COLUMN at TEXT DEFAULT CURRENT_TIMESTAMP`,
		`CREATE INDEX audit_recent ON audit (at) WHERE msg IS NOT NULL`,
		`CREATE INDEX tags_lower ON tags (lower(name), weight DESC)`,
		`CREATE VIEW big_totals AS SELECT * FROM order_totals WHERE total > 100`,
		`CREATE TRIGGER big_totals_insert INSTEAD OF INSERT ON big_totals BEGIN INSERT INTO audit (msg) VALUES ('blocked'); END`,
	)
	first := dump(t, src)
	if first == "" {
		t.Fatal("empty dump")
	}

	dst, _ := newTestDB(t)
	if _, err := dst.ExecContext(ctx, first); err != nil {
		t.Fatalf("replaying the dump on an empty database: %v\n%s", err, first)
	}
	if second := dump(t, dst); second != first {
		t.Errorf("dump after replay differs:\n--- replayed ---\n%s\n--- original ---\n%s", second, first)
	}

	srcModel, dstModel := schemaModel(t, src), schemaModel(t, dst)
	if !reflect.DeepEqual(srcModel, dstModel) {
		t.Errorf("schema models differ after replay:\n--- replayed ---\n%s\n--- original ---\n%s",
			mustJSON(t, dstModel), mustJSON(t, srcModel))
	}
	if len(srcModel.Tables) != 4 || len(srcModel.Views) != 2 {
		t.Errorf("source model has %d tables and %d views, want 4 and 2", len(srcModel.Tables), len(srcModel.Views))
	}
}

func TestDumpSchema_ExcludesInternalObjects(t *testing.T) {
	db, _ := newTestDB(t)
	execAll(t, db,
		`CREATE TABLE peng_migrations (version TEXT PRIMARY KEY, applied_at TEXT NOT NULL)`,
		`CREATE TABLE peng_seeds (name TEXT PRIMARY KEY, checksum TEXT)`,
		// Objects on peng's tables whose own names don't say so.
		`CREATE INDEX bookkeeping_applied ON peng_migrations (applied_at)`,
		`CREATE TRIGGER bookkeeping_guard BEFORE DELETE ON peng_seeds BEGIN SELECT RAISE(ABORT, 'no'); END`,
		// AUTOINCREMENT creates sqlite_sequence, UNIQUE an autoindex,
		// ANALYZE sqlite_stat1.
		`CREATE TABLE events (id INTEGER PRIMARY KEY AUTOINCREMENT, kind TEXT UNIQUE)`,
		`INSERT INTO events (kind) VALUES ('created')`,
		`ANALYZE`,
	)
	var internal int
	if err := db.QueryRow(`SELECT count(*) FROM sqlite_schema WHERE name IN ('sqlite_sequence', 'sqlite_stat1', 'sqlite_autoindex_events_1')`).Scan(&internal); err != nil || internal != 3 {
		t.Fatalf("setup: internal objects missing (n=%d, err=%v)", internal, err)
	}

	got := dump(t, db)
	want := "CREATE TABLE events (id INTEGER PRIMARY KEY AUTOINCREMENT, kind TEXT UNIQUE);\n"
	if got != want {
		t.Errorf("dump:\n%s\nwant:\n%s", got, want)
	}

	// An empty schema dumps as nothing.
	empty, _ := newTestDB(t)
	if got := dump(t, empty); got != "" {
		t.Errorf("empty database dump = %q, want \"\"", got)
	}
}

// A virtual table's shadow tables are created by CREATE VIRTUAL TABLE,
// so the dump leaves them out; otherwise it would not replay.
func TestDumpSchema_VirtualTableReplays(t *testing.T) {
	ctx := context.Background()
	src, _ := newTestDB(t)
	execAll(t, src, `CREATE VIRTUAL TABLE docs USING fts5(title, body)`)
	got := dump(t, src)
	if want := "CREATE VIRTUAL TABLE docs USING fts5(title, body);\n"; got != want {
		t.Fatalf("dump:\n%s\nwant:\n%s", got, want)
	}
	dst, _ := newTestDB(t)
	if _, err := dst.ExecContext(ctx, got); err != nil {
		t.Fatalf("replay: %v", err)
	}
	if again := dump(t, dst); again != got {
		t.Errorf("dump after replay = %q, want %q", again, got)
	}
}

// Only line endings and trailing whitespace are normalized; the
// statement text is otherwise kept as written.
func TestDumpSchema_NormalizesWhitespaceOnly(t *testing.T) {
	db, _ := newTestDB(t)
	execAll(t, db,
		"CREATE TABLE t (  \r\n    a   INT,\t\r\n    b TEXT DEFAULT 'x'  \r\n)",
		"CREATE VIEW v AS SELECT   a\rFROM t   ",
	)
	got := dump(t, db)
	want := "CREATE TABLE t (\n    a   INT,\n    b TEXT DEFAULT 'x'\n);\n\nCREATE VIEW v AS SELECT   a\nFROM t;\n"
	if got != want {
		t.Errorf("dump = %q, want %q", got, want)
	}
}
