package sqlite

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/2kims/peng"
)

// Fixture statements, in the order the dump must list them: tables,
// then indexes, views and triggers, each by name. Each is written the
// way SQLite stores it in sqlite_schema (upper-case CREATE ..., no IF
// NOT EXISTS), so the expected dump can be built from them.
const (
	fixtureCustomers = `CREATE TABLE customers (
    region TEXT NOT NULL,
    id INTEGER NOT NULL,
    name TEXT DEFAULT 'anon',
    note,
    PRIMARY KEY (id, region)
)`
	fixtureOrders = `CREATE TABLE orders (
    id INTEGER PRIMARY KEY,
    customer_region TEXT NOT NULL,
    customer_id INTEGER NOT NULL,
    total NUMERIC(10,2) DEFAULT 0,
    created_at TEXT NOT NULL DEFAULT (datetime('now')),
    FOREIGN KEY (customer_id, customer_region) REFERENCES customers (id, region) ON DELETE CASCADE
)`
	fixtureCustomersNameKey  = `CREATE UNIQUE INDEX customers_name_key ON customers (name)`
	fixtureOrdersCustomerIdx = `CREATE INDEX orders_customer_idx ON orders (customer_id, customer_region)`
	fixtureOrderTotals       = `CREATE VIEW order_totals AS SELECT customer_region, customer_id, sum(total) AS total FROM orders GROUP BY customer_region, customer_id`
	fixtureOrdersTouch       = `CREATE TRIGGER orders_touch AFTER UPDATE OF total ON orders
BEGIN
    UPDATE orders SET created_at = datetime('now') WHERE id = NEW.id;
END`
)

// fixtureStatements is the fixture in dump order.
var fixtureStatements = []string{
	fixtureCustomers,
	fixtureOrders,
	fixtureCustomersNameKey,
	fixtureOrdersCustomerIdx,
	fixtureOrderTotals,
	fixtureOrdersTouch,
}

// newTestDB creates a fresh database file in a temp directory and
// opens it the way peng does. It returns the database and its path.
func newTestDB(t *testing.T) (*sql.DB, string) {
	t.Helper()
	ctx := context.Background()
	dsn, err := NormalizeDSN(filepath.Join(t.TempDir(), "test.db"), "")
	if err != nil {
		t.Fatalf("NormalizeDSN: %v", err)
	}
	db, err := Open(ctx, dsn, true)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	path, err := Path(dsn)
	if err != nil {
		t.Fatalf("Path: %v", err)
	}
	return db, path
}

func execAll(t *testing.T, db *sql.DB, stmts ...string) {
	t.Helper()
	for _, s := range stmts {
		if _, err := db.ExecContext(context.Background(), s); err != nil {
			t.Fatalf("exec %q: %v", s, err)
		}
	}
}

func schemaModel(t *testing.T, db *sql.DB) *peng.Schema {
	t.Helper()
	s, err := SchemaModelFromDB(context.Background(), db)
	if err != nil {
		t.Fatalf("SchemaModelFromDB: %v", err)
	}
	if s == nil {
		t.Fatal("SchemaModelFromDB returned a nil schema")
	}
	return s
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return string(b)
}

func TestSchemaModel_Fixture(t *testing.T) {
	db, _ := newTestDB(t)
	execAll(t, db, fixtureStatements...)

	got := schemaModel(t, db)

	raw, err := os.ReadFile(filepath.Join("testdata", "schema", "fixture.json"))
	if err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var want peng.Schema
	if err := dec.Decode(&want); err != nil {
		t.Fatalf("decode golden: %v", err)
	}
	// Compare the wire form: it is what consumers see, and it
	// treats an omitted optional list and an empty one alike.
	if g, w := mustJSON(t, got), mustJSON(t, &want); g != w {
		t.Errorf("schema model mismatch\n--- got ---\n%s\n--- want ---\n%s", g, w)
	}

	// The wire-level invariants the JSON comparison can't see.
	if got.Tables == nil || got.ForeignKeys == nil {
		t.Errorf("Tables and ForeignKeys must be non-nil")
	}
	for _, tb := range got.Tables {
		if tb.Columns == nil {
			t.Errorf("table %s: Columns must be non-nil", tb.Name)
		}
	}
	if len(got.Functions) != 0 || len(got.Enums) != 0 {
		t.Errorf("Functions/Enums = %v/%v, want none", got.Functions, got.Enums)
	}
}

// cliRows runs a query in a separate sqlite3 process and decodes its
// -json output (which is empty, not "[]", when there are no rows).
func cliRows(t *testing.T, sqlite3, path, query string) []map[string]any {
	t.Helper()
	cmd := exec.Command(sqlite3, "-readonly", "-json", path, query)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("sqlite3 %q: %v\n%s", query, err, stderr.String())
	}
	if len(bytes.TrimSpace(out)) == 0 {
		return nil
	}
	var rows []map[string]any
	if err := json.Unmarshal(out, &rows); err != nil {
		t.Fatalf("sqlite3 %q: decode %q: %v", query, out, err)
	}
	return rows
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

func num(v any) int {
	f, _ := v.(float64)
	return int(f)
}

func quoteIdent(s string) string {
	return `"` + strings.ReplaceAll(s, `"`, `""`) + `"`
}

func TestSchemaModel_MatchesSQLite3CLI(t *testing.T) {
	sqlite3, err := exec.LookPath("sqlite3")
	if err != nil {
		t.Fatalf("sqlite3 CLI is required for this test: %v", err)
	}
	db, path := newTestDB(t)
	execAll(t, db, fixtureStatements...)
	// A second foreign key and a table that references by implicit
	// primary key widen what the comparison covers.
	execAll(t, db,
		`CREATE TABLE notes (id INTEGER PRIMARY KEY, order_id INTEGER REFERENCES orders, body TEXT, `+
			`author_region TEXT, author_id INTEGER, FOREIGN KEY (author_id, author_region) REFERENCES customers (id, region) ON UPDATE SET NULL)`)
	model := schemaModel(t, db)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	// Table names.
	var cliTables []string
	for _, r := range cliRows(t, sqlite3, path,
		`SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite%' ORDER BY name`) {
		cliTables = append(cliTables, str(r["name"]))
	}
	var modelTables []string
	for _, tb := range model.Tables {
		modelTables = append(modelTables, tb.Name)
		if tb.Schema != "main" {
			t.Errorf("table %s: schema %q, want main", tb.Name, tb.Schema)
		}
	}
	if !reflect.DeepEqual(modelTables, cliTables) {
		t.Fatalf("tables: model %v, sqlite3 %v", modelTables, cliTables)
	}

	// Columns, types and primary keys.
	type col struct{ Name, Type string }
	for _, tb := range model.Tables {
		rows := cliRows(t, sqlite3, path, `PRAGMA table_info(`+quoteIdent(tb.Name)+`)`)
		var cliCols, modelCols []col
		pkBySeq := map[int]string{}
		for _, r := range rows {
			cliCols = append(cliCols, col{str(r["name"]), str(r["type"])})
			if seq := num(r["pk"]); seq > 0 {
				pkBySeq[seq] = str(r["name"])
			}
		}
		var cliPK []string
		for i := 1; i <= len(pkBySeq); i++ {
			cliPK = append(cliPK, pkBySeq[i])
		}
		for _, c := range tb.Columns {
			modelCols = append(modelCols, col{c.Name, c.Type})
		}
		if !reflect.DeepEqual(modelCols, cliCols) {
			t.Errorf("%s columns: model %v, sqlite3 %v", tb.Name, modelCols, cliCols)
		}
		if !reflect.DeepEqual(tb.PrimaryKey, cliPK) {
			t.Errorf("%s primary key: model %v, sqlite3 %v", tb.Name, tb.PrimaryKey, cliPK)
		}
	}

	// Foreign-key endpoints. The CLI reports a NULL "to" for a bare
	// REFERENCES parent; that means the parent's primary key.
	pkOf := map[string][]string{}
	for _, tb := range model.Tables {
		pkOf[tb.Name] = tb.PrimaryKey
	}
	type endpoint struct {
		From, To       string
		FromCols       string
		ToCols         string
		OnDel, OnUpdat string
	}
	var cliFKs []endpoint
	for _, tb := range model.Tables {
		rows := cliRows(t, sqlite3, path, `PRAGMA foreign_key_list(`+quoteIdent(tb.Name)+`)`)
		byID := map[int]*endpoint{}
		var ids []int
		for _, r := range rows {
			id := num(r["id"])
			ep, ok := byID[id]
			if !ok {
				ep = &endpoint{From: "main." + tb.Name, To: "main." + str(r["table"]), OnDel: str(r["on_delete"]), OnUpdat: str(r["on_update"])}
				byID[id] = ep
				ids = append(ids, id)
			}
			// PRAGMA rows come in seq order within an id.
			ep.FromCols += str(r["from"]) + ","
			to := str(r["to"])
			if r["to"] == nil {
				to = pkOf[str(r["table"])][num(r["seq"])]
			}
			ep.ToCols += to + ","
		}
		sort.Ints(ids)
		for _, id := range ids {
			cliFKs = append(cliFKs, *byID[id])
		}
	}
	var modelFKs []endpoint
	for _, fk := range model.ForeignKeys {
		modelFKs = append(modelFKs, endpoint{
			From: fk.FromTable, To: fk.ToTable,
			FromCols: strings.Join(fk.FromColumns, ",") + ",",
			ToCols:   strings.Join(fk.ToColumns, ",") + ",",
			OnDel:    fk.OnDelete, OnUpdat: fk.OnUpdate,
		})
	}
	if len(cliFKs) != 3 {
		t.Fatalf("sqlite3 reports %d foreign keys, want 3: %+v", len(cliFKs), cliFKs)
	}
	if !reflect.DeepEqual(modelFKs, cliFKs) {
		t.Errorf("foreign keys:\nmodel   %+v\nsqlite3 %+v", modelFKs, cliFKs)
	}
}

func TestSchemaModel_ExcludesInternalTables(t *testing.T) {
	db, _ := newTestDB(t)
	execAll(t, db,
		`CREATE TABLE peng_migrations (version TEXT PRIMARY KEY, applied_at TEXT NOT NULL)`,
		`CREATE TABLE peng_seeds (name TEXT PRIMARY KEY, checksum TEXT)`,
		`CREATE INDEX peng_seeds_checksum ON peng_seeds (checksum)`,
		`CREATE TABLE events (id INTEGER PRIMARY KEY AUTOINCREMENT, kind TEXT UNIQUE)`,
		`INSERT INTO events (kind) VALUES ('created')`,
		`ANALYZE`,
	)
	// Make sure the internal tables really exist, or the test proves
	// nothing.
	for _, name := range []string{"peng_migrations", "peng_seeds", "sqlite_sequence", "sqlite_stat1"} {
		var n int
		if err := db.QueryRow(`SELECT count(*) FROM sqlite_schema WHERE type = 'table' AND name = ?`, name).Scan(&n); err != nil || n != 1 {
			t.Fatalf("setup: table %s missing (n=%d, err=%v)", name, n, err)
		}
	}

	s := schemaModel(t, db)
	if len(s.Tables) != 1 || s.Tables[0].Name != "events" {
		t.Fatalf("tables = %s, want only events", mustJSON(t, s.Tables))
	}
	// The automatic index behind UNIQUE is not reported either.
	if len(s.Tables[0].Indexes) != 0 {
		t.Errorf("events indexes = %+v, want none (sqlite_autoindex_* is internal)", s.Tables[0].Indexes)
	}
	if len(s.ForeignKeys) != 0 || len(s.Views) != 0 {
		t.Errorf("unexpected foreign keys %+v or views %+v", s.ForeignKeys, s.Views)
	}
}

func TestSchemaModel_EmptyDatabase(t *testing.T) {
	db, _ := newTestDB(t)
	s := schemaModel(t, db)

	if s.Version != peng.SchemaWireVersion || s.Dialect != peng.DialectSQLite {
		t.Errorf("version/dialect = %d/%q, want %d/%q", s.Version, s.Dialect, peng.SchemaWireVersion, peng.DialectSQLite)
	}
	if s.Tables == nil || len(s.Tables) != 0 {
		t.Errorf("Tables = %#v, want empty non-nil", s.Tables)
	}
	if s.ForeignKeys == nil || len(s.ForeignKeys) != 0 {
		t.Errorf("ForeignKeys = %#v, want empty non-nil", s.ForeignKeys)
	}
	if len(s.Views) != 0 || len(s.Functions) != 0 || len(s.Enums) != 0 {
		t.Errorf("views/functions/enums = %v/%v/%v, want none", s.Views, s.Functions, s.Enums)
	}
	// peng-tui decodes "tables" and "foreign_keys" as arrays; null
	// would fail to decode.
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"version":1,"dialect":"sqlite","tables":[],"foreign_keys":[]}`; string(b) != want {
		t.Errorf("JSON = %s, want %s", b, want)
	}
}

// Primary-key columns that SQLite never lets hold NULL are reported
// NOT NULL even without an explicit NOT NULL; other key columns of
// rowid tables do accept NULL and are reported nullable.
func TestSchemaModel_PrimaryKeyNullability(t *testing.T) {
	db, _ := newTestDB(t)
	execAll(t, db,
		`CREATE TABLE alias (id integer PRIMARY KEY, v)`,
		`CREATE TABLE bigid (id BIGINT PRIMARY KEY, v)`,
		`CREATE TABLE norowid (a TEXT, b INT, PRIMARY KEY (b, a)) WITHOUT ROWID`,
		`CREATE TABLE child (x, y, z REFERENCES alias, FOREIGN KEY (x, y) REFERENCES norowid)`,
	)
	s := schemaModel(t, db)
	nullable := map[string]bool{}
	for _, tb := range s.Tables {
		for _, c := range tb.Columns {
			nullable[tb.Name+"."+c.Name] = c.Nullable
		}
	}
	want := map[string]bool{
		"alias.id": false, "alias.v": true,
		"bigid.id": true, "bigid.v": true,
		"norowid.a": false, "norowid.b": false,
		"child.x": true, "child.y": true, "child.z": true,
	}
	if !reflect.DeepEqual(nullable, want) {
		t.Errorf("nullable = %v, want %v", nullable, want)
	}

	// A bare REFERENCES resolves to the parent's primary key, in key
	// order; foreign keys are named by SQLite's id for the table.
	var got []string
	for _, fk := range s.ForeignKeys {
		got = append(got, fk.Name+":"+strings.Join(fk.FromColumns, ",")+"->"+fk.ToTable+"("+strings.Join(fk.ToColumns, ",")+")")
	}
	// SQLite numbers a table's foreign keys from the last declared:
	// the table constraint gets id 0, the column constraint id 1.
	wantFKs := []string{"child_0_fkey:x,y->main.norowid(b,a)", "child_1_fkey:z->main.alias(id)"}
	if !reflect.DeepEqual(got, wantFKs) {
		t.Errorf("foreign keys = %v, want %v", got, wantFKs)
	}
}
