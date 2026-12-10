package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/2kims/peng"
	"github.com/2kims/peng/server"
)

// RegisterQuery installs POST /query — arbitrary SQL execution against
// the configured live database via the Provider's SQLRunner. Backs peng-tui's editor pane.
//
// Not exposed as an MCP tool by default: arbitrary SQL from an LLM with
// `confirm: true` gating is still a footgun (read-only constraint is
// not enforced by peng; clients can use a SET TRANSACTION READ ONLY
// preamble if they want one).
func RegisterQuery(m *server.Mux, d *Deps) {
	m.Handle("POST", "/query", func(req *server.Request) server.Response {
		return handleQuery(req, d)
	},
		server.WithSummary("Run SQL against the configured live DSN"),
		server.WithOpID("runQuery"))
}

type queryReq struct {
	SQL       string `json:"sql"`
	RowLimit  int    `json:"row_limit"`
	TimeoutMs int    `json:"timeout_ms"`
}

// queryRes is the /query response. Columns marshal as {name, db_type}
// (peng.SQLColumn's JSON shape, unchanged from the pgx-era response).
type queryRes struct {
	Columns      []peng.SQLColumn `json:"columns"`
	Rows         [][]any          `json:"rows"`
	RowsAffected int64            `json:"rows_affected"`
	DurationMs   int64            `json:"duration_ms"`
	Truncated    bool             `json:"truncated"`
}

const (
	defaultQueryRowLimit  = 1000
	maxQueryRowLimit      = 100000
	defaultQueryTimeoutMs = 30000
)

func handleQuery(req *server.Request, d *Deps) server.Response {
	if d.Provider == nil {
		return server.Problem(503, "provider unavailable", "no database connection")
	}
	var body queryReq
	if err := json.Unmarshal(req.Body, &body); err != nil {
		return server.Problem(400, "invalid body", err.Error())
	}
	if body.SQL == "" {
		return server.Problem(400, "sql is required", "")
	}
	if body.RowLimit <= 0 || body.RowLimit > maxQueryRowLimit {
		body.RowLimit = defaultQueryRowLimit
	}
	if body.TimeoutMs <= 0 {
		body.TimeoutMs = defaultQueryTimeoutMs
	}

	ctx, cancel := context.WithTimeout(req.Ctx,
		time.Duration(body.TimeoutMs)*time.Millisecond)
	defer cancel()

	start := time.Now()
	res, err := d.Provider.RunSQL(ctx, body.SQL, body.RowLimit)
	if err != nil {
		return queryFailure(err)
	}
	if res == nil {
		// SQLRunner promises a non-nil result when err is nil; don't
		// panic on a Provider that breaks the contract.
		return server.Problem(500, "query failed", "provider returned no result")
	}

	out := queryRes{
		Columns:      res.Columns,
		Rows:         res.Rows,
		RowsAffected: res.RowsAffected,
		Truncated:    res.Truncated,
	}
	// Always emit arrays, never null: clients index into these.
	if out.Columns == nil {
		out.Columns = []peng.SQLColumn{}
	}
	if out.Rows == nil {
		out.Rows = [][]any{}
	}
	out.DurationMs = time.Since(start).Milliseconds()
	return server.JSON(200, out)
}

// queryFailure maps a RunSQL error to a response. A *peng.SQLError
// carries the database's own error code (SQLSTATE for Postgres), which
// is useful to the client: it lets viz distinguish "syntax error" from
// "permission denied" without parsing the prose. Anything else
// (including a timeout that the database didn't report as its own
// error) is a 500.
func queryFailure(err error) server.Response {
	var sqlErr *peng.SQLError
	if errors.As(err, &sqlErr) {
		return server.Response{
			Status: 400,
			Body: map[string]any{
				"type":     "about:blank",
				"title":    "sql error",
				"status":   400,
				"detail":   sqlErr.Message,
				"sqlstate": sqlErr.Code,
				"where":    sqlErr.Where,
				"line":     sqlErr.Line,
				"position": sqlErr.Position,
			},
		}
	}
	return server.Problem(500, "query failed", err.Error())
}
