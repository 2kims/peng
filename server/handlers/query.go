package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/2kims/gindog/server"
)

// RegisterQuery installs POST /query — arbitrary SQL execution against
// the configured live pool. Backs gindog-viz's editor pane.
//
// Not exposed as an MCP tool by default: arbitrary SQL from an LLM with
// `confirm: true` gating is still a footgun (read-only constraint is
// not enforced by gindog; clients can use a SET TRANSACTION READ ONLY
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

type queryColumn struct {
	Name   string `json:"name"`
	DBType string `json:"db_type"`
}

type queryRes struct {
	Columns      []queryColumn `json:"columns"`
	Rows         [][]any       `json:"rows"`
	RowsAffected int64         `json:"rows_affected"`
	DurationMs   int64         `json:"duration_ms"`
	Truncated    bool          `json:"truncated"`
}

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
	if body.RowLimit <= 0 || body.RowLimit > 100000 {
		body.RowLimit = 1000
	}
	if body.TimeoutMs <= 0 {
		body.TimeoutMs = 30000
	}

	ctx, cancel := context.WithTimeout(req.Ctx,
		time.Duration(body.TimeoutMs)*time.Millisecond)
	defer cancel()

	start := time.Now()
	pool := d.Provider.Pool()
	rows, err := pool.Query(ctx, body.SQL)
	if err != nil {
		return queryFailure(err)
	}
	defer rows.Close()

	desc := rows.FieldDescriptions()
	cols := make([]queryColumn, len(desc))
	for i, fd := range desc {
		cols[i] = queryColumn{
			Name:   string(fd.Name),
			DBType: pgTypeName(fd.DataTypeOID),
		}
	}

	out := queryRes{Columns: cols, Rows: make([][]any, 0)}
	for rows.Next() {
		if len(out.Rows) >= body.RowLimit {
			out.Truncated = true
			break
		}
		vals, err := rows.Values()
		if err != nil {
			return queryFailure(err)
		}
		out.Rows = append(out.Rows, normalizeRow(vals))
	}
	if err := rows.Err(); err != nil && !out.Truncated {
		return queryFailure(err)
	}

	// CommandTag is only meaningful for DML (INSERT/UPDATE/DELETE);
	// for SELECT it's "SELECT N" and RowsAffected returns 0, which is
	// the correct distinction to surface.
	if tag := rows.CommandTag(); tag.String() != "" {
		out.RowsAffected = tag.RowsAffected()
	}
	out.DurationMs = time.Since(start).Milliseconds()
	return server.JSON(200, out)
}

func queryFailure(err error) server.Response {
	// pgconn.PgError carries SQLSTATE which is useful to the client
	// (it lets viz distinguish "syntax error" from "permission denied"
	// without parsing the prose).
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return server.Response{
			Status: 400,
			Body: map[string]any{
				"type":     "about:blank",
				"title":    "sql error",
				"status":   400,
				"detail":   pgErr.Message,
				"sqlstate": pgErr.Code,
				"where":    pgErr.Where,
				"line":     pgErr.Line,
				"position": pgErr.Position,
			},
		}
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return server.JSON(200, queryRes{Rows: [][]any{}})
	}
	return server.Problem(500, "query failed", err.Error())
}

// normalizeRow keeps types JSON-friendly. pgx returns []byte for bytea
// and some text types in a way that JSON encodes as base64 — fine, but
// when a column comes back as []byte that's really UTF-8 (text), the
// client wants the string form. Most types pass through unchanged.
func normalizeRow(vals []any) []any {
	out := make([]any, len(vals))
	for i, v := range vals {
		switch x := v.(type) {
		case []byte:
			// Heuristic: if every byte is valid printable UTF-8, treat
			// as a string. Otherwise leave as []byte for base64 encoding.
			if isPrintable(x) {
				out[i] = string(x)
			} else {
				out[i] = x
			}
		default:
			out[i] = v
		}
	}
	return out
}

func isPrintable(b []byte) bool {
	if len(b) == 0 {
		return true
	}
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

// pgTypeName turns a Postgres type OID into a human-readable name for
// the column metadata. Falls back to the OID string for types we
// haven't catalogued; clients can still display "oid:1184" sensibly.
func pgTypeName(oid uint32) string {
	if name, ok := pgTypeNames[oid]; ok {
		return name
	}
	return fmt.Sprintf("oid:%d", oid)
}

// pgTypeNames maps the common Postgres builtin OIDs to their canonical
// names. Generated from the type catalog; covers what viz's editor pane
// will hit ~99% of the time. Long-tail types (range, composite, etc.)
// surface as "oid:NNN" which the client can still render.
var pgTypeNames = map[uint32]string{
	16:    "bool",
	17:    "bytea",
	18:    "char",
	19:    "name",
	20:    "int8",
	21:    "int2",
	23:    "int4",
	25:    "text",
	26:    "oid",
	114:   "json",
	142:   "xml",
	700:   "float4",
	701:   "float8",
	1042:  "bpchar",
	1043:  "varchar",
	1082:  "date",
	1083:  "time",
	1114:  "timestamp",
	1184:  "timestamptz",
	1186:  "interval",
	1266:  "timetz",
	1700:  "numeric",
	2950:  "uuid",
	3802:  "jsonb",
	3614:  "tsvector",
	3615:  "tsquery",
	869:   "inet",
	650:   "cidr",
	774:   "macaddr",
	829:   "macaddr8",
	790:   "money",
	1000:  "_bool",
	1001:  "_bytea",
	1005:  "_int2",
	1007:  "_int4",
	1009:  "_text",
	1014:  "_bpchar",
	1015:  "_varchar",
	1016:  "_int8",
	1021:  "_float4",
	1022:  "_float8",
	1115:  "_timestamp",
	1182:  "_date",
	1183:  "_time",
	1185:  "_timestamptz",
	1231:  "_numeric",
	2951:  "_uuid",
	3807:  "_jsonb",
	199:   "_json",
}
