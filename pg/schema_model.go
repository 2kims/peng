package pg

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/2kims/gindog"
)

// SchemaModel introspects the live database and returns a structured
// gindog.Schema suitable for visualization. Distinct from
// SchemaDump (which produces a pg_dump SQL string) and SchemaDiff
// (which compares two databases) — this method builds a typed model
// from pg_catalog and information_schema queries.
//
// Per-Index details still aren't populated (the basic INDEX list is
// available via pg_index but adding it inflates the model with
// noise for small schemas; deferred until gindog-viz has somewhere
// useful to render them).
func (p *Provider) SchemaModel(ctx context.Context) (*gindog.Schema, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	var schema *gindog.Schema
	err := p.withConnAndLock(ctx, func(conn pgxConn) error {
		s, err := schemaModelFromConn(ctx, conn)
		if err != nil {
			return err
		}
		schema = s
		return nil
	})
	if err != nil {
		return nil, err
	}
	return schema, nil
}

// SchemaModelFromPool fetches the typed schema model from any
// pgxpool — used by callers that need a model from a database the
// Provider doesn't own (e.g. an auto-scratch DB during /schema/preview).
//
// No advisory lock is taken; the caller is presumed to be the only
// user of the pool. This is fine for scratch databases (transient,
// single-purpose) but would be wrong for the live DB — that's why
// the Provider's [SchemaModel] takes the lock and this exported
// helper doesn't.
func SchemaModelFromPool(ctx context.Context, pool *pgxpool.Pool) (*gindog.Schema, error) {
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return nil, fmt.Errorf("acquire conn: %w", err)
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, "SET search_path TO public"); err != nil {
		return nil, fmt.Errorf("set search_path: %w", err)
	}
	return schemaModelFromConn(ctx, conn)
}

// schemaModelFromConn runs the four bulk catalog queries against
// `conn` and stitches them into a [gindog.Schema]. Factored out so
// the Provider variant (which takes its own pool conn under lock) and
// the [SchemaModelFromPool] variant share the same query logic.
func schemaModelFromConn(ctx context.Context, conn pgxConn) (*gindog.Schema, error) {
	schema := &gindog.Schema{
		Version: gindog.SchemaWireVersion,
		Dialect: gindog.DialectPostgres,
	}
	tables, err := loadTables(ctx, conn)
	if err != nil {
		return nil, fmt.Errorf("load tables: %w", err)
	}
	schema.Tables = tables

	fks, err := loadForeignKeys(ctx, conn)
	if err != nil {
		return nil, fmt.Errorf("load foreign keys: %w", err)
	}
	schema.ForeignKeys = fks

	views, err := loadViews(ctx, conn)
	if err != nil {
		return nil, fmt.Errorf("load views: %w", err)
	}
	schema.Views = views

	fns, err := loadFunctions(ctx, conn)
	if err != nil {
		return nil, fmt.Errorf("load functions: %w", err)
	}
	schema.Functions = fns

	enums, err := loadEnums(ctx, conn)
	if err != nil {
		return nil, fmt.Errorf("load enums: %w", err)
	}
	schema.Enums = enums
	return schema, nil
}

// loadTables returns tables + their columns + primary key. One query
// per table for columns/PK could be N+1 — we instead load everything
// in three bulk queries and stitch in memory.
func loadTables(ctx context.Context, conn pgxConn) ([]gindog.Table, error) {
	// 1. Bulk table list. Exclude pg_catalog, information_schema, and
	//    gindog's own bookkeeping tables (noise for visualization).
	rows, err := conn.Query(ctx, `
		SELECT n.nspname, c.relname, COALESCE(obj_description(c.oid, 'pg_class'), '')
		FROM pg_class c
		JOIN pg_namespace n ON c.relnamespace = n.oid
		WHERE c.relkind = 'r'
		  AND n.nspname NOT IN ('pg_catalog', 'information_schema')
		  AND n.nspname NOT LIKE 'pg_toast%'
		  AND c.relname NOT IN ('gindog_migrations', 'gindog_seeds')
		ORDER BY n.nspname, c.relname
	`)
	if err != nil {
		return nil, err
	}
	type tkey struct{ schema, name string }
	keys := []tkey{}
	tableByKey := map[tkey]*gindog.Table{}
	for rows.Next() {
		var t gindog.Table
		if err := rows.Scan(&t.Schema, &t.Name, &t.Comment); err != nil {
			rows.Close()
			return nil, err
		}
		k := tkey{t.Schema, t.Name}
		keys = append(keys, k)
		tableByKey[k] = &t
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// 2. Bulk columns for ALL non-system tables.
	rows, err = conn.Query(ctx, `
		SELECT
			n.nspname,
			c.relname,
			a.attname,
			format_type(a.atttypid, a.atttypmod),
			NOT a.attnotnull,
			COALESCE(pg_get_expr(d.adbin, d.adrelid), ''),
			COALESCE(col_description(c.oid, a.attnum), '')
		FROM pg_attribute a
		JOIN pg_class c ON c.oid = a.attrelid
		JOIN pg_namespace n ON n.oid = c.relnamespace
		LEFT JOIN pg_attrdef d ON d.adrelid = a.attrelid AND d.adnum = a.attnum
		WHERE c.relkind = 'r'
		  AND a.attnum > 0
		  AND NOT a.attisdropped
		  AND n.nspname NOT IN ('pg_catalog', 'information_schema')
		  AND n.nspname NOT LIKE 'pg_toast%'
		  AND c.relname NOT IN ('gindog_migrations', 'gindog_seeds')
		ORDER BY n.nspname, c.relname, a.attnum
	`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var schemaName, tableName string
		var col gindog.Column
		if err := rows.Scan(&schemaName, &tableName, &col.Name, &col.Type, &col.Nullable, &col.Default, &col.Comment); err != nil {
			rows.Close()
			return nil, err
		}
		if t, ok := tableByKey[tkey{schemaName, tableName}]; ok {
			t.Columns = append(t.Columns, col)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// 3. Bulk primary keys. unnest(indkey::int[]) WITH ORDINALITY
	//    gives us each PK column AND its position in one shot —
	//    same pattern as the FK query below.
	rows, err = conn.Query(ctx, `
		SELECT n.nspname, c.relname, a.attname, u.ord
		FROM pg_index i
		JOIN pg_class c     ON c.oid = i.indrelid
		JOIN pg_namespace n ON n.oid = c.relnamespace
		JOIN LATERAL unnest(i.indkey::int[]) WITH ORDINALITY AS u(attnum, ord) ON TRUE
		JOIN pg_attribute a ON a.attrelid = i.indrelid AND a.attnum = u.attnum
		WHERE i.indisprimary
		  AND n.nspname NOT IN ('pg_catalog', 'information_schema')
		  AND c.relname NOT IN ('gindog_migrations', 'gindog_seeds')
		ORDER BY n.nspname, c.relname, u.ord
	`)
	if err != nil {
		return nil, err
	}
	pkByKey := map[tkey][]string{}
	for rows.Next() {
		var schemaName, tableName, colName string
		var ord int
		if err := rows.Scan(&schemaName, &tableName, &colName, &ord); err != nil {
			rows.Close()
			return nil, err
		}
		k := tkey{schemaName, tableName}
		pkByKey[k] = append(pkByKey[k], colName)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for k, ordered := range pkByKey {
		if t, ok := tableByKey[k]; ok {
			t.PrimaryKey = ordered
			pkSet := make(map[string]bool, len(ordered))
			for _, c := range ordered {
				pkSet[c] = true
			}
			for i := range t.Columns {
				if pkSet[t.Columns[i].Name] {
					t.Columns[i].IsPK = true
				}
			}
		}
	}

	// 4. Bulk indexes. Skip primary-key indexes — PKs are reported via
	//    Table.PrimaryKey, so duplicating them here would just clutter
	//    the index list in the TUI detail pane.
	rows, err = conn.Query(ctx, `
		SELECT
			n.nspname, c.relname, i.relname AS index_name,
			ix.indisunique, am.amname,
			array_agg(a.attname ORDER BY u.ord) AS cols
		FROM pg_index ix
		JOIN pg_class c     ON c.oid = ix.indrelid
		JOIN pg_class i     ON i.oid = ix.indexrelid
		JOIN pg_namespace n ON n.oid = c.relnamespace
		JOIN pg_am am       ON am.oid = i.relam
		JOIN LATERAL unnest(ix.indkey::int[]) WITH ORDINALITY AS u(attnum, ord) ON TRUE
		JOIN pg_attribute a ON a.attrelid = ix.indrelid AND a.attnum = u.attnum
		WHERE NOT ix.indisprimary
		  AND n.nspname NOT IN ('pg_catalog', 'information_schema')
		  AND n.nspname NOT LIKE 'pg_toast%'
		  AND c.relname NOT IN ('gindog_migrations', 'gindog_seeds')
		GROUP BY n.nspname, c.relname, i.relname, ix.indisunique, am.amname
		ORDER BY n.nspname, c.relname, i.relname
	`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var schemaName, tableName string
		var idx gindog.Index
		if err := rows.Scan(&schemaName, &tableName, &idx.Name, &idx.Unique, &idx.Method, &idx.Columns); err != nil {
			rows.Close()
			return nil, err
		}
		if t, ok := tableByKey[tkey{schemaName, tableName}]; ok {
			t.Indexes = append(t.Indexes, idx)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	out := make([]gindog.Table, 0, len(keys))
	for _, k := range keys {
		out = append(out, *tableByKey[k])
	}
	return out, nil
}

// loadViews returns views + materialized views. The `Definition` is
// pg_get_viewdef's pretty-printed form — readable but not directly
// re-executable as DDL (no CREATE VIEW prefix).
func loadViews(ctx context.Context, conn pgxConn) ([]gindog.View, error) {
	rows, err := conn.Query(ctx, `
		SELECT n.nspname, c.relname, COALESCE(pg_get_viewdef(c.oid, true), '')
		FROM pg_class c
		JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE c.relkind IN ('v', 'm')
		  AND n.nspname NOT IN ('pg_catalog', 'information_schema')
		  AND n.nspname NOT LIKE 'pg_toast%'
		ORDER BY n.nspname, c.relname
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var views []gindog.View
	for rows.Next() {
		var v gindog.View
		if err := rows.Scan(&v.Schema, &v.Name, &v.Definition); err != nil {
			return nil, err
		}
		views = append(views, v)
	}
	return views, rows.Err()
}

// loadFunctions returns user-defined functions and procedures.
//
// Excludes:
//   - aggregate ('a') and window ('w') functions — they're plumbing,
//     not the schema-visible API
//   - extension-owned functions (the pg_depend filter) — uuid-ossp et
//     al would otherwise drown out a small user schema
//
// Args parsing is deferred (Postgres' argument grammar has enough
// edge cases — composite types with commas, DEFAULT exprs — that a
// naive split is wrong); for now the raw signature string from
// pg_get_function_arguments goes into Function.Signature and gindog-viz
// renders it verbatim.
func loadFunctions(ctx context.Context, conn pgxConn) ([]gindog.Function, error) {
	rows, err := conn.Query(ctx, `
		SELECT
			n.nspname,
			p.proname,
			pg_get_function_arguments(p.oid),
			pg_get_function_result(p.oid)
		FROM pg_proc p
		JOIN pg_namespace n ON n.oid = p.pronamespace
		WHERE n.nspname NOT IN ('pg_catalog', 'information_schema')
		  AND p.prokind IN ('f', 'p')
		  AND NOT EXISTS (
			  SELECT 1 FROM pg_depend d
			  WHERE d.objid = p.oid AND d.deptype = 'e'
		  )
		ORDER BY n.nspname, p.proname
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var fns []gindog.Function
	for rows.Next() {
		var fn gindog.Function
		if err := rows.Scan(&fn.Schema, &fn.Name, &fn.Signature, &fn.Returns); err != nil {
			return nil, err
		}
		fns = append(fns, fn)
	}
	return fns, rows.Err()
}

// loadEnums returns user-defined enum types with their values in
// declaration order.
func loadEnums(ctx context.Context, conn pgxConn) ([]gindog.Enum, error) {
	rows, err := conn.Query(ctx, `
		SELECT n.nspname, t.typname,
		       array_agg(e.enumlabel ORDER BY e.enumsortorder)
		FROM pg_type t
		JOIN pg_namespace n ON n.oid = t.typnamespace
		JOIN pg_enum e      ON e.enumtypid = t.oid
		WHERE n.nspname NOT IN ('pg_catalog', 'information_schema')
		GROUP BY n.nspname, t.typname
		ORDER BY n.nspname, t.typname
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var enums []gindog.Enum
	for rows.Next() {
		var e gindog.Enum
		if err := rows.Scan(&e.Schema, &e.Name, &e.Values); err != nil {
			return nil, err
		}
		enums = append(enums, e)
	}
	return enums, rows.Err()
}

// loadForeignKeys returns all foreign-key constraints across all
// non-system schemas. Each FK is reported once with qualified table
// names ("schema.name") on both sides.
func loadForeignKeys(ctx context.Context, conn pgxConn) ([]gindog.ForeignKey, error) {
	rows, err := conn.Query(ctx, `
		SELECT
			con.conname,
			fn.nspname || '.' || fc.relname AS from_qualified,
			tn.nspname || '.' || tc.relname AS to_qualified,
			(SELECT array_agg(a.attname ORDER BY u.ord)
			 FROM unnest(con.conkey) WITH ORDINALITY AS u(attnum, ord)
			 JOIN pg_attribute a ON a.attrelid = con.conrelid AND a.attnum = u.attnum) AS from_cols,
			(SELECT array_agg(a.attname ORDER BY u.ord)
			 FROM unnest(con.confkey) WITH ORDINALITY AS u(attnum, ord)
			 JOIN pg_attribute a ON a.attrelid = con.confrelid AND a.attnum = u.attnum) AS to_cols,
			CASE con.confdeltype
				WHEN 'a' THEN 'NO ACTION' WHEN 'r' THEN 'RESTRICT'
				WHEN 'c' THEN 'CASCADE'   WHEN 'n' THEN 'SET NULL'
				WHEN 'd' THEN 'SET DEFAULT' ELSE ''
			END AS on_delete,
			CASE con.confupdtype
				WHEN 'a' THEN 'NO ACTION' WHEN 'r' THEN 'RESTRICT'
				WHEN 'c' THEN 'CASCADE'   WHEN 'n' THEN 'SET NULL'
				WHEN 'd' THEN 'SET DEFAULT' ELSE ''
			END AS on_update
		FROM pg_constraint con
		JOIN pg_class fc       ON fc.oid = con.conrelid
		JOIN pg_namespace fn   ON fn.oid = fc.relnamespace
		JOIN pg_class tc       ON tc.oid = con.confrelid
		JOIN pg_namespace tn   ON tn.oid = tc.relnamespace
		WHERE con.contype = 'f'
		  AND fn.nspname NOT IN ('pg_catalog', 'information_schema')
		ORDER BY from_qualified, con.conname
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var fks []gindog.ForeignKey
	for rows.Next() {
		var fk gindog.ForeignKey
		if err := rows.Scan(&fk.Name, &fk.FromTable, &fk.ToTable, &fk.FromColumns, &fk.ToColumns, &fk.OnDelete, &fk.OnUpdate); err != nil {
			return nil, err
		}
		fks = append(fks, fk)
	}
	return fks, rows.Err()
}
