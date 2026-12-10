package conformance

import (
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"sync"

	"github.com/2kims/peng"
)

func concurrencyCases() []caseDef {
	return []caseDef{
		{concurrentUpCase, caseConcurrentUp},
	}
}

func schemaCases() []caseDef {
	return []caseDef{
		{"schema_model_tables_columns_primary_keys", caseSchemaTables},
		{"schema_model_foreign_keys", caseSchemaForeignKeys},
		{"schema_model_excludes_bookkeeping", caseSchemaExcludesBookkeeping},
	}
}

func runSQLCases() []caseDef {
	return []caseDef{
		{"run_sql_select_returns_columns_and_rows", caseRunSQLSelect},
		{"run_sql_insert_reports_rows_affected", caseRunSQLRowsAffected},
		{"run_sql_row_limit_truncates", caseRunSQLRowLimit},
		{"run_sql_non_positive_limit_is_unlimited", caseRunSQLUnlimited},
		{"run_sql_syntax_error_is_sql_error", caseRunSQLSyntaxError},
		{"run_sql_missing_table_is_sql_error", caseRunSQLMissingTable},
	}
}

func describerCases() []caseDef {
	return []caseDef{
		{"describer_reports_dialect", caseDescriber},
	}
}

// concurrentUpCase is the case that only a missing cross-process lock
// breaks; the mutant test repeats it because the race is
// nondeterministic.
const concurrentUpCase = "concurrent_up_applies_each_migration_once"

// concurrentProviders is how many Providers race in caseConcurrentUp.
const concurrentProviders = 8

// Separate Provider instances on the same database run Up at the same
// moment: every call succeeds and each migration is applied exactly
// once, by exactly one of them.
func caseConcurrentUp(e *env) {
	e.writeMigration(v1, "create_hits",
		"CREATE TABLE hits (n INTEGER NOT NULL);\nINSERT INTO hits (n) VALUES (1);\n",
		"DROP TABLE hits;\n")
	e.writeMigration(v2, "second_hit", "INSERT INTO hits (n) VALUES (2);\n", "DELETE FROM hits WHERE n = 2;\n")
	e.writeMigration(v3, "third_hit",
		"CREATE TABLE extra (id INTEGER PRIMARY KEY);\nINSERT INTO hits (n) VALUES (3);\n",
		"DROP TABLE extra;\nDELETE FROM hits WHERE n = 3;\n")

	providers := make([]Provider, concurrentProviders)
	for i := range providers {
		providers[i] = e.open(nil)
		// Warm the connection so the Up calls below start together
		// instead of being staggered by connection setup.
		_, err := providers[i].RunSQL(e.ctx, "SELECT 1", 0)
		e.must(err, fmt.Sprintf("warm-up query on provider %d", i))
	}

	type outcome struct {
		applied []peng.Migration
		err     error
	}
	results := make([]outcome, len(providers))
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i, p := range providers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			returned := false
			defer func() {
				if v := recover(); v != nil {
					results[i].err = fmt.Errorf("panic in Up: %v", v)
					return
				}
				if !returned {
					// runtime.Goexit (e.g. t.FailNow inside Up) is not a
					// successful no-op.
					results[i].err = errors.New("goroutine exited (runtime.Goexit) before Up returned")
				}
			}()
			<-start
			results[i].applied, results[i].err = p.Up(e.ctx)
			returned = true
		}()
	}
	close(start)
	wg.Wait()

	appliedBy := map[string]int{}
	for i, res := range results {
		e.check(res.err == nil, "provider %d: Up failed: %v", i, res.err)
		for _, m := range res.applied {
			appliedBy[m.Version]++
		}
	}
	for _, v := range []string{v1, v2, v3} {
		e.check(appliedBy[v] == 1, "migration %s reported applied by %d providers, want 1", v, appliedBy[v])
	}
	e.eqInt(e.count("hits", ""), 3, "hits rows (one per migration)")
	for n := 1; n <= 3; n++ {
		e.eqInt(e.count("hits", fmt.Sprintf("n = %d", n)), 1, fmt.Sprintf("hits rows with n = %d", n))
	}
	e.eqInt(e.migrationRows(), 3, "peng_migrations rows")
}

// schemaFixture is a small schema with single and composite primary
// keys, nullable and NOT NULL columns, and two foreign keys.
func schemaFixture(e *env) {
	e.exec("CREATE TABLE authors (id INTEGER NOT NULL PRIMARY KEY, name TEXT NOT NULL, bio TEXT);")
	e.exec("CREATE TABLE books (id INTEGER NOT NULL PRIMARY KEY, author_id INTEGER NOT NULL REFERENCES authors (id) ON DELETE CASCADE, title TEXT NOT NULL);")
	e.exec("CREATE TABLE book_tags (book_id INTEGER NOT NULL REFERENCES books (id), tag TEXT NOT NULL, PRIMARY KEY (book_id, tag));")
}

func tablesByName(s *peng.Schema) map[string]peng.Table {
	out := map[string]peng.Table{}
	for _, t := range s.Tables {
		out[t.Name] = t
	}
	return out
}

// typeLike reports whether a database type name belongs to the given
// family ("int", "text"); exact names differ between dialects.
func typeLike(dbType, family string) bool {
	return strings.Contains(strings.ToLower(dbType), family)
}

// schemaNames is the schema each dialect puts user tables in.
var schemaNames = map[string]string{
	peng.DialectPostgres: "public",
	peng.DialectSQLite:   "main",
}

// schemaName returns the dialect's schema name; an unknown dialect
// must be added to schemaNames.
func (e *env) schemaName() string {
	e.r.Helper()
	name, ok := schemaNames[e.d.Name]
	if !ok {
		e.r.Fatalf("no expected schema name for dialect %q: add it to schemaNames", e.d.Name)
	}
	return name
}

func (e *env) schemaModel() *peng.Schema {
	e.r.Helper()
	s, err := e.open(nil).SchemaModel(e.ctx)
	e.must(err, "SchemaModel")
	if s == nil {
		e.r.Fatalf("SchemaModel returned nil")
		return nil
	}
	return s
}

// SchemaModel reports tables, columns (name, type family, nullability,
// order) and primary keys.
func caseSchemaTables(e *env) {
	schemaFixture(e)
	s := e.schemaModel()
	e.check(s.Dialect == e.d.Name, "Schema.Dialect = %q, want %q", s.Dialect, e.d.Name)
	e.check(s.Version == peng.SchemaWireVersion, "Schema.Version = %d, want %d", s.Version, peng.SchemaWireVersion)

	tables := tablesByName(s)
	e.eqStrings(sortedKeys(tables), []string{"authors", "book_tags", "books"}, "tables")
	wantSchema := e.schemaName()
	for _, t := range s.Tables {
		e.check(t.Schema == wantSchema, "table %s has schema %q, want %q", t.Name, t.Schema, wantSchema)
	}

	type col struct {
		name, family string
		nullable     bool
		pk           bool
	}
	want := map[string][]col{
		"authors": {
			{"id", "int", false, true},
			{"name", "text", false, false},
			{"bio", "text", true, false},
		},
		"books": {
			{"id", "int", false, true},
			{"author_id", "int", false, false},
			{"title", "text", false, false},
		},
		"book_tags": {
			{"book_id", "int", false, true},
			{"tag", "text", false, true},
		},
	}
	wantPK := map[string][]string{
		"authors":   {"id"},
		"books":     {"id"},
		"book_tags": {"book_id", "tag"},
	}
	for name, cols := range want {
		t, ok := tables[name]
		if !ok {
			continue
		}
		if len(t.Columns) != len(cols) {
			e.r.Errorf("table %s has %d columns, want %d: %+v", name, len(t.Columns), len(cols), t.Columns)
			continue
		}
		for i, w := range cols {
			c := t.Columns[i]
			e.check(c.Name == w.name, "%s column %d = %q, want %q", name, i, c.Name, w.name)
			e.check(typeLike(c.Type, w.family), "%s.%s type %q is not a %s type", name, c.Name, c.Type, w.family)
			e.check(c.Nullable == w.nullable, "%s.%s nullable = %v, want %v", name, c.Name, c.Nullable, w.nullable)
			e.check(c.IsPK == w.pk, "%s.%s is_pk = %v, want %v", name, c.Name, c.IsPK, w.pk)
		}
		e.eqStrings(t.PrimaryKey, wantPK[name], name+" primary key")
	}
}

// SchemaModel reports foreign keys with qualified table names that
// match the tables' own Qualified() names.
func caseSchemaForeignKeys(e *env) {
	schemaFixture(e)
	s := e.schemaModel()
	tables := tablesByName(s)
	authors, books, tags := tables["authors"], tables["books"], tables["book_tags"]

	if len(s.ForeignKeys) != 2 {
		e.r.Fatalf("got %d foreign keys, want 2: %+v", len(s.ForeignKeys), s.ForeignKeys)
	}
	var fromBooks, fromTags *peng.ForeignKey
	for i := range s.ForeignKeys {
		fk := &s.ForeignKeys[i]
		switch fk.FromTable {
		case books.Qualified():
			fromBooks = fk
		case tags.Qualified():
			fromTags = fk
		}
	}
	if fromBooks == nil || fromTags == nil {
		e.r.Fatalf("foreign keys %+v do not come from %q and %q", s.ForeignKeys, books.Qualified(), tags.Qualified())
		return
	}
	schema := e.schemaName()
	e.check(books.Qualified() == schema+".books" && authors.Qualified() == schema+".authors" && tags.Qualified() == schema+".book_tags",
		"qualified names %q, %q, %q are not in schema %q", books.Qualified(), authors.Qualified(), tags.Qualified(), schema)
	e.eqStrings(fromBooks.FromColumns, []string{"author_id"}, "books FK from columns")
	e.check(fromBooks.ToTable == authors.Qualified(), "books FK to %q, want %q", fromBooks.ToTable, authors.Qualified())
	e.eqStrings(fromBooks.ToColumns, []string{"id"}, "books FK to columns")
	e.check(fromBooks.OnDelete == "CASCADE", "books FK on_delete = %q, want CASCADE", fromBooks.OnDelete)
	// An action that is not declared is reported as the effective
	// default.
	e.check(fromBooks.OnUpdate == "NO ACTION", "books FK on_update = %q, want NO ACTION", fromBooks.OnUpdate)

	e.eqStrings(fromTags.FromColumns, []string{"book_id"}, "book_tags FK from columns")
	e.check(fromTags.ToTable == books.Qualified(), "book_tags FK to %q, want %q", fromTags.ToTable, books.Qualified())
	e.eqStrings(fromTags.ToColumns, []string{"id"}, "book_tags FK to columns")
	e.check(fromTags.OnDelete == "NO ACTION", "book_tags FK on_delete = %q, want NO ACTION", fromTags.OnDelete)
	e.check(fromTags.OnUpdate == "NO ACTION", "book_tags FK on_update = %q, want NO ACTION", fromTags.OnUpdate)
}

// peng's own bookkeeping tables never appear in the schema model.
func caseSchemaExcludesBookkeeping(e *env) {
	e.writeMigration(v1, "create_widgets", "CREATE TABLE widgets (id INTEGER NOT NULL PRIMARY KEY, label TEXT);\n", "DROP TABLE widgets;\n")
	e.writeSQLSeed(v1, "fill", "INSERT INTO widgets (id, label) VALUES (1, 'a');\n")
	p := e.open(nil)
	_, err := p.Up(e.ctx)
	e.must(err, "Up")
	_, err = p.ApplySeed(e.ctx, "fill")
	e.must(err, "ApplySeed")
	e.tablePresent("peng_migrations", true)
	e.tablePresent("peng_seeds", true)

	s, err := p.SchemaModel(e.ctx)
	e.must(err, "SchemaModel")
	if s == nil {
		e.r.Fatalf("SchemaModel returned nil")
		return
	}
	var names []string
	for _, t := range s.Tables {
		names = append(names, t.Name)
	}
	e.eqStrings(names, []string{"widgets"}, "tables")
	for _, fk := range s.ForeignKeys {
		e.check(!strings.Contains(fk.FromTable, "peng_") && !strings.Contains(fk.ToTable, "peng_"),
			"foreign key involves a bookkeeping table: %+v", fk)
	}
}

func peopleFixture(e *env) {
	e.exec("CREATE TABLE people (id INTEGER NOT NULL PRIMARY KEY, name TEXT);")
	e.exec("INSERT INTO people (id, name) VALUES (1, 'alice'), (2, 'bob'), (3, NULL);")
}

// typedValue renders a result value with its Go kind, so integers
// must come back as integers (any width), text as string and NULL as
// nil: "int:1", "string:alice", "nil".
func typedValue(v any) string {
	if v == nil {
		return "nil"
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return "int:" + strconv.FormatInt(rv.Int(), 10)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return "int:" + strconv.FormatUint(rv.Uint(), 10)
	case reflect.String:
		return "string:" + rv.String()
	default:
		return fmt.Sprintf("%T:%v", v, v)
	}
}

func typedRows(rows [][]any) []string {
	out := make([]string, len(rows))
	for i, r := range rows {
		parts := make([]string, len(r))
		for j, v := range r {
			parts[j] = typedValue(v)
		}
		out[i] = strings.Join(parts, "|")
	}
	return out
}

// RunSQL returns column metadata and every row, NULL as nil.
func caseRunSQLSelect(e *env) {
	peopleFixture(e)
	p := e.open(nil)
	res, err := p.RunSQL(e.ctx, "SELECT id, name FROM people ORDER BY id", 0)
	e.must(err, "RunSQL SELECT")
	if res == nil {
		e.r.Fatalf("RunSQL returned a nil result")
		return
	}
	if len(res.Columns) != 2 {
		e.r.Fatalf("got %d columns, want 2: %+v", len(res.Columns), res.Columns)
	}
	e.check(res.Columns[0].Name == "id" && res.Columns[1].Name == "name", "column names = %+v", res.Columns)
	e.check(typeLike(res.Columns[0].DBType, "int"), "id db_type %q is not an int type", res.Columns[0].DBType)
	e.check(typeLike(res.Columns[1].DBType, "text"), "name db_type %q is not a text type", res.Columns[1].DBType)
	e.eqStrings(typedRows(res.Rows), []string{"int:1|string:alice", "int:2|string:bob", "int:3|nil"}, "typed rows")
	e.check(!res.Truncated, "unlimited SELECT reported truncated")
}

// INSERT/UPDATE/DELETE report rows_affected and return no rows.
func caseRunSQLRowsAffected(e *env) {
	e.exec("CREATE TABLE notes (id INTEGER NOT NULL PRIMARY KEY, body TEXT NOT NULL);")
	p := e.open(nil)

	res, err := p.RunSQL(e.ctx, "INSERT INTO notes (id, body) VALUES (1, 'a'), (2, 'b'), (3, 'c')", 0)
	e.must(err, "RunSQL INSERT")
	if res == nil {
		e.r.Fatalf("RunSQL returned a nil result")
		return
	}
	e.eqInt(res.RowsAffected, 3, "INSERT rows_affected")
	e.eqInt(int64(len(res.Rows)), 0, "INSERT returned rows")
	e.eqInt(e.count("notes", ""), 3, "notes rows after INSERT")

	res, err = p.RunSQL(e.ctx, "UPDATE notes SET body = 'z' WHERE id >= 2", 0)
	e.must(err, "RunSQL UPDATE")
	e.eqInt(res.RowsAffected, 2, "UPDATE rows_affected")
	e.eqInt(e.count("notes", "body = 'z'"), 2, "updated rows")

	res, err = p.RunSQL(e.ctx, "DELETE FROM notes WHERE id = 1", 0)
	e.must(err, "RunSQL DELETE")
	e.eqInt(res.RowsAffected, 1, "DELETE rows_affected")
	e.eqInt(e.count("notes", ""), 2, "notes rows after DELETE")
}

// rowLimit caps the rows returned and sets Truncated only when rows
// were actually left out; rowLimit <= 0 means unlimited.
func caseRunSQLRowLimit(e *env) {
	e.exec("CREATE TABLE nums (n INTEGER NOT NULL);")
	e.exec("INSERT INTO nums (n) VALUES (1), (2), (3), (4), (5);")
	p := e.open(nil)
	q := "SELECT n FROM nums ORDER BY n"

	all := []string{"int:1", "int:2", "int:3", "int:4", "int:5"}
	cases := []struct {
		limit     int
		rows      []string
		truncated bool
	}{
		{1, all[:1], true},
		{2, all[:2], true},
		{4, all[:4], true},
		{5, all, false},
		{10, all, false},
	}
	for _, c := range cases {
		res, err := p.RunSQL(e.ctx, q, c.limit)
		e.must(err, fmt.Sprintf("RunSQL limit %d", c.limit))
		if res == nil {
			e.r.Fatalf("RunSQL limit %d returned a nil result", c.limit)
			return
		}
		e.eqStrings(typedRows(res.Rows), c.rows, fmt.Sprintf("rows with limit %d", c.limit))
		e.check(res.Truncated == c.truncated, "limit %d: Truncated = %v, want %v", c.limit, res.Truncated, c.truncated)
	}
}

// unlimitedRows is more than any default row limit a caller might
// apply, so a Provider that substitutes its own default is caught.
const unlimitedRows = 2500

// rowLimit <= 0 means unlimited (the SQLRunner contract): every row
// comes back and nothing is reported truncated.
func caseRunSQLUnlimited(e *env) {
	e.exec("CREATE TABLE many (n INTEGER NOT NULL);")
	e.exec(fmt.Sprintf("INSERT INTO many (n) WITH RECURSIVE c (x) AS (SELECT 1 UNION ALL SELECT x + 1 FROM c WHERE x < %d) SELECT x FROM c;", unlimitedRows))
	e.eqInt(e.count("many", ""), unlimitedRows, "fixture rows")
	p := e.open(nil)
	for _, limit := range []int{0, -1} {
		res, err := p.RunSQL(e.ctx, "SELECT n FROM many ORDER BY n", limit)
		e.must(err, fmt.Sprintf("RunSQL limit %d", limit))
		if res == nil {
			e.r.Fatalf("RunSQL limit %d returned a nil result", limit)
			return
		}
		e.eqInt(int64(len(res.Rows)), unlimitedRows, fmt.Sprintf("rows with limit %d", limit))
		e.check(!res.Truncated, "limit %d: reported truncated", limit)
		if len(res.Rows) == unlimitedRows {
			e.check(typedValue(res.Rows[0][0]) == "int:1" && typedValue(res.Rows[unlimitedRows-1][0]) == "int:"+strconv.Itoa(unlimitedRows),
				"limit %d: first/last rows %v / %v", limit, res.Rows[0], res.Rows[unlimitedRows-1])
		}
	}
}

func (e *env) wantSQLError(err error, what string) {
	e.r.Helper()
	e.mustFail(err, what)
	var se *peng.SQLError
	if !errors.As(err, &se) {
		e.r.Fatalf("%s: error %T (%v) is not a *peng.SQLError", what, err, err)
	}
	e.check(se.Code != "", "%s: SQLError has an empty Code", what)
	e.check(se.Message != "", "%s: SQLError has an empty Message", what)
}

// A syntax error comes back as *peng.SQLError with the database's
// error code.
func caseRunSQLSyntaxError(e *env) {
	p := e.open(nil)
	_, err := p.RunSQL(e.ctx, "SELEC 1 FROM", 0)
	e.wantSQLError(err, "RunSQL with a syntax error")
}

// Querying a missing table comes back as *peng.SQLError too.
func caseRunSQLMissingTable(e *env) {
	p := e.open(nil)
	_, err := p.RunSQL(e.ctx, "SELECT * FROM no_such_table", 0)
	e.wantSQLError(err, "RunSQL on a missing table")
}

// Describer: Dialect() names the dialect; LockKind() is set.
func caseDescriber(e *env) {
	p := e.open(nil)
	e.check(p.Dialect() == e.d.Name, "Dialect() = %q, want %q", p.Dialect(), e.d.Name)
	e.check(p.LockKind() != "", "LockKind() is empty")
}
