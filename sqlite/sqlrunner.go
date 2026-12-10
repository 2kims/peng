package sqlite

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/2kims/peng"
)

// emptyDB opens a private, empty in-memory database that rejects
// writes. SchemaModel and SchemaDump use it when the database file does
// not exist yet, so they report an empty schema exactly as they would
// for an empty database, without creating the file. The caller closes
// it.
func emptyDB(ctx context.Context) (*sql.DB, error) {
	db, err := sql.Open(DriverName, "file:peng-empty?mode=memory&_pragma=query_only(1)")
	if err != nil {
		return nil, err
	}
	// Every connection to an unnamed in-memory database is a different
	// database; one connection keeps the view consistent.
	db.SetMaxOpenConns(1)
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	return db, nil
}

// readOrEmptyDB returns the read pool for a schema read, or an empty
// in-memory stand-in (missing == true) when the file does not exist.
// done releases the stand-in.
func (p *Provider) readOrEmptyDB(ctx context.Context) (db *sql.DB, missing bool, done func(), err error) {
	db, err = p.readDB(ctx)
	if err != nil {
		return nil, false, nil, err
	}
	if db != nil {
		return db, false, func() {}, nil
	}
	db, err = emptyDB(ctx)
	if err != nil {
		return nil, false, nil, fmt.Errorf("peng/sqlite: open empty stand-in database: %w", err)
	}
	return db, true, func() { _ = db.Close() }, nil
}

// RunSQL implements peng.SQLRunner. It runs one statement and returns
// at most rowLimit rows (rowLimit <= 0: all rows). Values are int64,
// float64, string, nil, time.Time (for DATE/DATETIME/TIMESTAMP
// columns), or, for BLOBs, the text when it is printable and "\x" +
// hex otherwise. DBType is the column's declared type ("" for
// expressions). SQLite errors come back as *peng.SQLError.
//
// The statement runs on a dedicated connection that is closed
// afterwards (see adhocConn), so whatever session state it changes
// (PRAGMA foreign_keys, an open transaction, a TEMP table) never
// reaches the connections migrations and seeds use. A database file
// that does not exist yet is an error wrapping ErrDatabaseNotFound;
// RunSQL never creates it.
func (p *Provider) RunSQL(ctx context.Context, query string, rowLimit int) (*peng.SQLResult, error) {
	conn, done, err := p.adhocConn(ctx)
	if err != nil {
		return nil, err
	}
	defer done()
	return runSQL(ctx, conn, query, rowLimit)
}

// missingDatabaseError is RunSQL's and RunQuery's error for a database
// file that does not exist yet. It wraps ErrDatabaseNotFound.
type missingDatabaseError struct{ path string }

func (e missingDatabaseError) Error() string {
	return "database " + e.path + " does not exist yet; run `peng up` first"
}

func (e missingDatabaseError) Unwrap() error { return ErrDatabaseNotFound }

// adhocTimeout bounds the cleanup of an ad-hoc connection.
const adhocTimeout = 5 * time.Second

// adhocConn opens a dedicated, single-connection pool on the database
// (mode=rw: never creating the file) for one ad-hoc statement. done
// rolls back any transaction the statement left open and closes the
// connection and its pool.
func (p *Provider) adhocConn(ctx context.Context) (*sql.Conn, func(), error) {
	if p.isClosed() {
		return nil, nil, errClosed
	}
	db, err := Open(ctx, p.dsn, false)
	if errors.Is(err, ErrDatabaseNotFound) {
		return nil, nil, missingDatabaseError{path: p.path}
	}
	if err != nil {
		return nil, nil, err
	}
	db.SetMaxOpenConns(1)
	conn, err := db.Conn(ctx)
	if err != nil {
		_ = db.Close()
		return nil, nil, err
	}
	done := func() {
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), adhocTimeout)
		defer cancel()
		// Fails harmlessly ("no transaction is active") when the
		// statement left none open.
		_, _ = conn.ExecContext(cctx, "ROLLBACK")
		_ = conn.Close()
		if err := db.Close(); err != nil {
			p.logger.Warn("peng/sqlite: close ad-hoc connection", "err", err)
		}
	}
	return conn, done, nil
}

// runSQL runs query on conn; changes() and total_changes() below
// describe this statement because it is the only one on conn.
func runSQL(ctx context.Context, conn *sql.Conn, query string, rowLimit int) (*peng.SQLResult, error) {
	var before int64
	if err := conn.QueryRowContext(ctx, "SELECT total_changes()").Scan(&before); err != nil {
		return nil, toSQLError(err)
	}

	rows, err := conn.QueryContext(ctx, query)
	if err != nil {
		return nil, toSQLError(err)
	}
	defer rows.Close()

	types, err := rows.ColumnTypes()
	if err != nil {
		return nil, toSQLError(err)
	}
	out := &peng.SQLResult{Columns: make([]peng.SQLColumn, len(types)), Rows: make([][]any, 0)}
	for i, ct := range types {
		out.Columns[i] = peng.SQLColumn{Name: ct.Name(), DBType: ct.DatabaseTypeName()}
	}
	for rows.Next() {
		if rowLimit > 0 && len(out.Rows) >= rowLimit {
			out.Truncated = true
			break
		}
		vals := make([]any, len(types))
		ptrs := make([]any, len(types))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, toSQLError(err)
		}
		out.Rows = append(out.Rows, normalizeRow(vals))
	}
	if err := rows.Err(); err != nil {
		return nil, toSQLError(err)
	}
	if err := rows.Close(); err != nil {
		return nil, toSQLError(err)
	}

	if len(types) == 0 {
		// changes() keeps the count of the last INSERT/UPDATE/DELETE,
		// so a DDL statement would report a stale value: only trust it
		// when total_changes() moved.
		var after int64
		if err := conn.QueryRowContext(ctx, "SELECT total_changes()").Scan(&after); err != nil {
			return nil, toSQLError(err)
		}
		if after != before {
			if err := conn.QueryRowContext(ctx, "SELECT changes()").Scan(&out.RowsAffected); err != nil {
				return nil, toSQLError(err)
			}
		}
	}
	return out, nil
}

// normalizeRow keeps values JSON-friendly: BLOBs become their text
// when printable, otherwise "\x" + hex (Postgres's bytea text form).
func normalizeRow(vals []any) []any {
	for i, v := range vals {
		if b, ok := v.([]byte); ok {
			vals[i] = blobString(b)
		}
	}
	return vals
}

func blobString(b []byte) string {
	if isPrintable(b) {
		return string(b)
	}
	return `\x` + hex.EncodeToString(b)
}

func isPrintable(b []byte) bool {
	for _, c := range b {
		if c < 0x20 && c != '\t' && c != '\n' && c != '\r' {
			return false
		}
		if c == 0x7f {
			return false
		}
	}
	return true
}

// RunQuery executes a named query's SQL with positional args and
// returns every row as strings (NULL as "NULL"), like pg.RunQuery. It
// runs on a dedicated connection, as RunSQL does, and a missing
// database file is an error wrapping ErrDatabaseNotFound.
func (p *Provider) RunQuery(ctx context.Context, query string, args []any) (*peng.QueryResult, error) {
	conn, done, err := p.adhocConn(ctx)
	if err != nil {
		return nil, err
	}
	defer done()

	rows, err := conn.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("query: %w", err)
	}
	defer rows.Close()

	cols, err := rows.Columns()
	if err != nil {
		return nil, fmt.Errorf("query: %w", err)
	}
	result := &peng.QueryResult{Columns: cols}
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, fmt.Errorf("scan row: %w", err)
		}
		row := make([]string, len(vals))
		for i, v := range vals {
			switch x := v.(type) {
			case nil:
				row[i] = "NULL"
			case []byte:
				row[i] = blobString(x)
			default:
				row[i] = fmt.Sprintf("%v", v)
			}
		}
		result.Rows = append(result.Rows, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read rows: %w", err)
	}
	return result, nil
}
