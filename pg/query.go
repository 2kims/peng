package pg

import (
	"context"
	"fmt"

	"github.com/2kims/gindog"
)

// RunQuery executes an arbitrary SQL statement against the live pool
// and returns the results as a QueryResult. Parameters must already
// be substituted to $N positional form (use QueryDef.BuildSQL first).
func (p *Provider) RunQuery(ctx context.Context, sql string, args []any) (*gindog.QueryResult, error) {
	rows, err := p.pool.Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("query: %w", err)
	}
	defer rows.Close()

	result := &gindog.QueryResult{}
	for _, fd := range rows.FieldDescriptions() {
		result.Columns = append(result.Columns, fd.Name)
	}

	for rows.Next() {
		vals, err := rows.Values()
		if err != nil {
			return nil, fmt.Errorf("scan row: %w", err)
		}
		row := make([]string, len(vals))
		for i, v := range vals {
			if v == nil {
				row[i] = "NULL"
			} else {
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
