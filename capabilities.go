package peng

import (
	"context"
	"fmt"
)

// This file defines the dialect-neutral capabilities a dialect
// Provider (pg.Provider, sqlite.Provider) exposes beyond migrations
// and seeds. The CLI, the server handlers and the conformance suite
// program against these interfaces so no caller outside a dialect
// package needs that dialect's driver types.

// Describer reports what a Provider is, for `GET /info` and logs.
type Describer interface {
	// Dialect returns DialectPostgres, DialectSQLite, ...
	Dialect() string
	// LockKind names the cross-process lock the Provider takes
	// ("advisory" for Postgres, "file" for SQLite).
	LockKind() string
}

// SQLRunner executes one ad-hoc SQL statement, as the TUI's SQL
// editor and `POST /query` do.
type SQLRunner interface {
	// RunSQL runs sql and returns at most rowLimit rows (rowLimit <= 0
	// means the caller's default has already been applied; treat it
	// as unlimited). Database errors are returned as *SQLError. On
	// success the result is never nil, even for statements that return
	// no rows (then Columns and Rows are empty).
	RunSQL(ctx context.Context, sql string, rowLimit int) (*SQLResult, error)
}

// SQLColumn describes one result column.
type SQLColumn struct {
	Name string `json:"name"`
	// DBType is the database's own type name (e.g. "int4", "text",
	// "INTEGER"); empty when the database doesn't report one.
	DBType string `json:"db_type"`
}

// SQLResult is the output of SQLRunner.RunSQL. Row values are
// JSON-friendly Go values: nil, bool, numbers, string, []byte (for
// binary data), time.Time, or values that marshal themselves.
type SQLResult struct {
	Columns      []SQLColumn `json:"columns"`
	Rows         [][]any     `json:"rows"`
	RowsAffected int64       `json:"rows_affected"`
	Truncated    bool        `json:"truncated"`
}

// SQLError is a database error with the database's own error code.
// For Postgres, Code is the SQLSTATE; for SQLite it is the extended
// result code name (e.g. "SQLITE_ERROR").
type SQLError struct {
	Message  string
	Code     string
	Where    string
	Line     int32
	Position int32
	Err      error
}

func (e *SQLError) Error() string {
	if e.Code != "" {
		return fmt.Sprintf("%s (%s)", e.Message, e.Code)
	}
	return e.Message
}

func (e *SQLError) Unwrap() error { return e.Err }

// Scratcher provides a temporary, empty database of the same dialect
// for schema preview/diff/squash checks.
type Scratcher interface {
	// WithScratch creates a scratch database next to liveDSN, calls fn
	// with its DSN, and removes it afterwards, even if fn fails.
	WithScratch(ctx context.Context, liveDSN string, fn func(scratchDSN string) error) error
}

// BaselineWrapper adapts a schema dump into the body of a baseline
// migration (`peng squash create`, `peng adopt --mode=baseline`).
type BaselineWrapper interface {
	WrapBaseline(dump string) string
}
