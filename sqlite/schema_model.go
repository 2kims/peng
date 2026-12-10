package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/2kims/peng"
)

// mainSchema is the schema name every SQLite object is reported
// under: peng only looks at the main database of a connection.
const mainSchema = "main"

// expressionColumn stands in for an index key that is an expression
// rather than a column (CREATE INDEX i ON t(lower(x))): SQLite's
// pragma_index_info reports no column name for it.
const expressionColumn = "<expression>"

// SchemaModelFromDB introspects a SQLite database opened with [Open]
// and returns its structural model (design decision D8):
//
//   - Tables: ordinary user tables, sorted by name. SQLite's internal
//     tables (sqlite_%), peng's bookkeeping tables (peng_migrations,
//     peng_seeds), virtual tables and their shadow tables are left out.
//     Columns come in declaration order with the declared type and
//     default exactly as written. PrimaryKey is in key order. Indexes
//     are the explicitly created ones (CREATE INDEX), sorted by name;
//     the sqlite_autoindex_* indexes behind PRIMARY KEY and UNIQUE
//     constraints are not reported.
//   - Views: name and the CREATE VIEW statement, sorted by name.
//   - ForeignKeys: sorted by table, then by name. SQLite constraints
//     are unnamed, so the name is "<table>_<id>_fkey", where id is
//     SQLite's foreign-key id for the table (pragma_foreign_key_list);
//     ids are stable for a given CREATE TABLE statement. Table names
//     are qualified as "main.<name>", like the Postgres model's
//     "schema.name". OnDelete and OnUpdate are SQLite's own words
//     ("NO ACTION", "CASCADE", ...), kept as the Postgres model keeps
//     its "NO ACTION".
//   - Functions and Enums: none; SQLite has neither.
//
// Tables and ForeignKeys are never nil, so the JSON wire format always
// carries arrays (peng-tui rejects null there).
//
// All queries run in one read-only transaction, so the model is a
// consistent snapshot even if another connection changes the schema
// meanwhile.
func SchemaModelFromDB(ctx context.Context, db *sql.DB) (*peng.Schema, error) {
	// A read-only transaction is a plain deferred BEGIN in
	// modernc.org/sqlite (the DSN's _txlock=immediate applies only to
	// read-write transactions), so this takes no write lock.
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("peng/sqlite: schema model: begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	schema := &peng.Schema{
		Version:     peng.SchemaWireVersion,
		Dialect:     peng.DialectSQLite,
		Tables:      []peng.Table{},
		ForeignKeys: []peng.ForeignKey{},
	}

	tables, err := loadTableList(ctx, tx)
	if err != nil {
		return nil, fmt.Errorf("peng/sqlite: schema model: list tables: %w", err)
	}
	for _, tl := range tables {
		t, err := loadTable(ctx, tx, tl)
		if err != nil {
			return nil, fmt.Errorf("peng/sqlite: schema model: table %s: %w", tl.name, err)
		}
		schema.Tables = append(schema.Tables, t)

		fks, err := loadForeignKeys(ctx, tx, tl.name)
		if err != nil {
			return nil, fmt.Errorf("peng/sqlite: schema model: foreign keys of %s: %w", tl.name, err)
		}
		schema.ForeignKeys = append(schema.ForeignKeys, fks...)
	}

	views, err := loadViews(ctx, tx)
	if err != nil {
		return nil, fmt.Errorf("peng/sqlite: schema model: views: %w", err)
	}
	schema.Views = views
	return schema, nil
}

// tableListing is one row of pragma_table_list we care about.
type tableListing struct {
	name         string
	withoutRowid bool
}

// loadTableList returns the ordinary user tables of the main database,
// sorted by name (BINARY collation, i.e. byte order).
func loadTableList(ctx context.Context, tx *sql.Tx) ([]tableListing, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT name, wr
		FROM pragma_table_list
		WHERE schema = 'main'
		  AND type = 'table'
		  AND lower(substr(name, 1, 7)) <> 'sqlite_'
		  AND name NOT IN ('peng_migrations', 'peng_seeds')
		ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []tableListing
	for rows.Next() {
		var tl tableListing
		if err := rows.Scan(&tl.name, &tl.withoutRowid); err != nil {
			return nil, err
		}
		out = append(out, tl)
	}
	return out, rows.Err()
}

// loadTable returns one table with its columns, primary key and
// explicitly created indexes.
func loadTable(ctx context.Context, tx *sql.Tx, tl tableListing) (peng.Table, error) {
	t := peng.Table{Schema: mainSchema, Name: tl.name, Columns: []peng.Column{}}

	rows, err := tx.QueryContext(ctx,
		`SELECT name, type, "notnull", dflt_value, pk FROM pragma_table_info(?, 'main') ORDER BY cid`, tl.name)
	if err != nil {
		return t, err
	}
	type pkCol struct {
		seq int
		col int // index into t.Columns
	}
	var pk []pkCol
	for rows.Next() {
		var (
			c       peng.Column
			notNull bool
			dflt    sql.NullString
			pkSeq   int
		)
		if err := rows.Scan(&c.Name, &c.Type, &notNull, &dflt, &pkSeq); err != nil {
			rows.Close()
			return t, err
		}
		c.Nullable = !notNull
		c.Default = dflt.String
		if pkSeq > 0 {
			c.IsPK = true
			pk = append(pk, pkCol{seq: pkSeq, col: len(t.Columns)})
		}
		t.Columns = append(t.Columns, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return t, err
	}

	sort.Slice(pk, func(i, j int) bool { return pk[i].seq < pk[j].seq })
	for _, p := range pk {
		t.PrimaryKey = append(t.PrimaryKey, t.Columns[p.col].Name)
	}
	// pragma_table_info reports "notnull" only for an explicit NOT NULL.
	// Two kinds of primary-key column can never hold NULL even without
	// it: every key column of a WITHOUT ROWID table, and an INTEGER
	// PRIMARY KEY column, which is an alias of the rowid. (Other key
	// columns of rowid tables do accept NULL in SQLite.)
	rowidAlias := !tl.withoutRowid && len(pk) == 1 && strings.EqualFold(t.Columns[pk[0].col].Type, "INTEGER")
	for _, p := range pk {
		if tl.withoutRowid || rowidAlias {
			t.Columns[p.col].Nullable = false
		}
	}

	idx, err := loadIndexes(ctx, tx, tl.name)
	if err != nil {
		return t, err
	}
	t.Indexes = idx
	return t, nil
}

// loadIndexes returns the explicitly created indexes of a table,
// sorted by name, with their key columns in index order.
func loadIndexes(ctx context.Context, tx *sql.Tx, table string) ([]peng.Index, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT name, "unique"
		FROM pragma_index_list(?, 'main')
		WHERE name NOT LIKE 'sqlite\_autoindex\_%' ESCAPE '\'
		ORDER BY name`, table)
	if err != nil {
		return nil, err
	}
	var out []peng.Index
	for rows.Next() {
		var ix peng.Index
		if err := rows.Scan(&ix.Name, &ix.Unique); err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, ix)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	for i := range out {
		cols, err := loadIndexColumns(ctx, tx, out[i].Name)
		if err != nil {
			return nil, fmt.Errorf("index %s: %w", out[i].Name, err)
		}
		out[i].Columns = cols
	}
	return out, nil
}

func loadIndexColumns(ctx context.Context, tx *sql.Tx, index string) ([]string, error) {
	rows, err := tx.QueryContext(ctx,
		`SELECT name FROM pragma_index_info(?, 'main') ORDER BY seqno`, index)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols := []string{}
	for rows.Next() {
		var name sql.NullString
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		if name.Valid {
			cols = append(cols, name.String)
		} else {
			cols = append(cols, expressionColumn)
		}
	}
	return cols, rows.Err()
}

// loadForeignKeys returns the foreign keys of one table, ordered by
// SQLite's foreign-key id, each with its columns in key order.
func loadForeignKeys(ctx context.Context, tx *sql.Tx, table string) ([]peng.ForeignKey, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT id, "table", "from", "to", on_update, on_delete
		FROM pragma_foreign_key_list(?, 'main')
		ORDER BY id, seq`, table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var (
		out    []peng.ForeignKey
		lastID = -1
	)
	for rows.Next() {
		var (
			id                 int
			toTable, from      string
			to                 sql.NullString
			onUpdate, onDelete string
		)
		if err := rows.Scan(&id, &toTable, &from, &to, &onUpdate, &onDelete); err != nil {
			return nil, err
		}
		if id != lastID {
			out = append(out, peng.ForeignKey{
				Name:        table + "_" + strconv.Itoa(id) + "_fkey",
				FromTable:   mainSchema + "." + table,
				FromColumns: []string{},
				ToTable:     mainSchema + "." + toTable,
				ToColumns:   []string{},
				OnDelete:    onDelete,
				OnUpdate:    onUpdate,
			})
			lastID = id
		}
		fk := &out[len(out)-1]
		fk.FromColumns = append(fk.FromColumns, from)
		// "to" is NULL when the constraint names only the parent table
		// (REFERENCES parent): the key is then the parent's primary key.
		fk.ToColumns = append(fk.ToColumns, to.String)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	for i := range out {
		if !hasEmpty(out[i].ToColumns) {
			continue
		}
		pk, err := primaryKeyOf(ctx, tx, strings.TrimPrefix(out[i].ToTable, mainSchema+"."))
		if err != nil {
			return nil, err
		}
		if len(pk) == len(out[i].ToColumns) {
			out[i].ToColumns = pk
		}
	}
	return out, nil
}

func hasEmpty(ss []string) bool {
	for _, s := range ss {
		if s == "" {
			return true
		}
	}
	return false
}

// primaryKeyOf returns a table's primary-key columns in key order;
// empty if the table is missing or has no declared primary key.
func primaryKeyOf(ctx context.Context, tx *sql.Tx, table string) ([]string, error) {
	rows, err := tx.QueryContext(ctx,
		`SELECT name FROM pragma_table_info(?, 'main') WHERE pk > 0 ORDER BY pk`, table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var cols []string
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			return nil, err
		}
		cols = append(cols, c)
	}
	return cols, rows.Err()
}

// loadViews returns the user views of the main database, sorted by
// name, with their CREATE VIEW statement as the definition.
func loadViews(ctx context.Context, tx *sql.Tx) ([]peng.View, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT name, sql
		FROM main.sqlite_schema
		WHERE type = 'view'
		  AND lower(substr(name, 1, 7)) <> 'sqlite_'
		ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []peng.View
	for rows.Next() {
		v := peng.View{Schema: mainSchema}
		if err := rows.Scan(&v.Name, &v.Definition); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}
