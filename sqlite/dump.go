package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

// DumpSchema returns the schema of a SQLite database opened with
// [Open] as SQL text (design decision D7): the CREATE statement SQLite
// stored in sqlite_schema for every user object, tables first, then
// indexes, views and triggers, each group sorted by name.
//
// Left out are SQLite's internal objects (names starting with
// "sqlite_", which includes the automatic indexes behind PRIMARY KEY
// and UNIQUE constraints), peng's bookkeeping objects (names starting
// with "peng_", and any index or trigger on such a table), and the
// shadow tables of virtual tables, which CREATE VIRTUAL TABLE makes by
// itself.
//
// Each statement ends with ";" and statements are separated by one
// blank line; the dump ends with a newline. The SQL is not rewritten:
// only line endings (CRLF and CR become LF) and trailing whitespace on
// each line are normalized. An empty schema dumps as "".
//
// Executing the dump on an empty database recreates the schema, and
// dumping that database gives the same text.
func DumpSchema(ctx context.Context, db *sql.DB) (string, error) {
	rows, err := db.QueryContext(ctx, `
		SELECT sql
		FROM main.sqlite_schema
		WHERE sql IS NOT NULL
		  AND type IN ('table', 'index', 'view', 'trigger')
		  AND lower(substr(name, 1, 7)) <> 'sqlite_'
		  AND lower(substr(tbl_name, 1, 7)) <> 'sqlite_'
		  AND lower(substr(name, 1, 5)) <> 'peng_'
		  AND lower(substr(tbl_name, 1, 5)) <> 'peng_'
		  AND tbl_name NOT IN (
			  SELECT name FROM pragma_table_list WHERE schema = 'main' AND type = 'shadow'
		  )
		ORDER BY
			CASE type WHEN 'table' THEN 0 WHEN 'index' THEN 1 WHEN 'view' THEN 2 ELSE 3 END,
			name`)
	if err != nil {
		return "", fmt.Errorf("peng/sqlite: dump schema: %w", err)
	}
	defer rows.Close()

	var b strings.Builder
	for rows.Next() {
		var stmt string
		if err := rows.Scan(&stmt); err != nil {
			return "", fmt.Errorf("peng/sqlite: dump schema: %w", err)
		}
		stmt = normalizeStatement(stmt)
		if stmt == "" {
			continue
		}
		if b.Len() > 0 {
			b.WriteString("\n")
		}
		b.WriteString(stmt)
		b.WriteString(";\n")
	}
	if err := rows.Err(); err != nil {
		return "", fmt.Errorf("peng/sqlite: dump schema: %w", err)
	}
	return b.String(), nil
}

// normalizeStatement converts line endings to LF, strips trailing
// whitespace from every line and drops leading and trailing blank
// lines. Nothing else about the statement changes.
func normalizeStatement(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = strings.TrimRight(l, " \t\f\v")
	}
	s = strings.Join(lines, "\n")
	return strings.Trim(s, "\n")
}
