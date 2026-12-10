package pg

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/2kims/peng"
)

// Compile-time checks: *Provider implements the dialect-neutral
// capabilities in the root package.
var (
	_ peng.Describer       = (*Provider)(nil)
	_ peng.SQLRunner       = (*Provider)(nil)
	_ peng.Scratcher       = (*Provider)(nil)
	_ peng.BaselineWrapper = (*Provider)(nil)
)

// Dialect implements peng.Describer.
func (p *Provider) Dialect() string { return peng.DialectPostgres }

// LockKind implements peng.Describer: Postgres session advisory locks.
func (p *Provider) LockKind() string { return "advisory" }

// WithScratch implements peng.Scratcher using a temporary database on
// the same server (see WithAutoScratch).
func (p *Provider) WithScratch(ctx context.Context, liveDSN string, fn func(scratchDSN string) error) error {
	return WithAutoScratch(ctx, liveDSN, fn)
}

// WrapBaseline implements peng.BaselineWrapper. pg_dump resets
// search_path to an empty string (a hardening default), which would
// break the unqualified `INSERT INTO peng_migrations` that runs in the
// same transaction when the baseline is later replayed on a fresh
// database via `peng up`. Appending an explicit reset restores it.
func (p *Provider) WrapBaseline(dump string) string {
	dump = strings.TrimRight(dump, "\n")
	return dump + "\n\n-- peng: restore search_path so replay bookkeeping resolves.\nSET search_path TO public;\n"
}

// RunSQL implements peng.SQLRunner against the Provider's pool.
// Postgres errors come back as *peng.SQLError carrying the SQLSTATE.
func (p *Provider) RunSQL(ctx context.Context, sql string, rowLimit int) (*peng.SQLResult, error) {
	rows, err := p.pool.Query(ctx, sql)
	if err != nil {
		return nil, toSQLError(err)
	}
	defer rows.Close()

	desc := rows.FieldDescriptions()
	out := &peng.SQLResult{Columns: make([]peng.SQLColumn, len(desc)), Rows: make([][]any, 0)}
	for i, fd := range desc {
		out.Columns[i] = peng.SQLColumn{Name: fd.Name, DBType: pgTypeName(fd.DataTypeOID)}
	}
	for rows.Next() {
		if rowLimit > 0 && len(out.Rows) >= rowLimit {
			out.Truncated = true
			break
		}
		vals, err := rows.Values()
		if err != nil {
			return nil, toSQLError(err)
		}
		out.Rows = append(out.Rows, normalizeRow(vals))
	}
	if err := rows.Err(); err != nil && !out.Truncated {
		return nil, toSQLError(err)
	}
	// CommandTag is only meaningful for DML (INSERT/UPDATE/DELETE);
	// for SELECT it's "SELECT N" and RowsAffected returns 0.
	if tag := rows.CommandTag(); tag.String() != "" {
		out.RowsAffected = tag.RowsAffected()
	}
	return out, nil
}

// toSQLError converts a *pgconn.PgError to *peng.SQLError; other
// errors pass through unchanged.
func toSQLError(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return &peng.SQLError{
			Message:  pgErr.Message,
			Code:     pgErr.Code,
			Where:    pgErr.Where,
			Line:     pgErr.Line,
			Position: pgErr.Position,
			Err:      err,
		}
	}
	return err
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
	16:   "bool",
	17:   "bytea",
	18:   "char",
	19:   "name",
	20:   "int8",
	21:   "int2",
	23:   "int4",
	25:   "text",
	26:   "oid",
	114:  "json",
	142:  "xml",
	700:  "float4",
	701:  "float8",
	1042: "bpchar",
	1043: "varchar",
	1082: "date",
	1083: "time",
	1114: "timestamp",
	1184: "timestamptz",
	1186: "interval",
	1266: "timetz",
	1700: "numeric",
	2950: "uuid",
	3802: "jsonb",
	3614: "tsvector",
	3615: "tsquery",
	869:  "inet",
	650:  "cidr",
	774:  "macaddr",
	829:  "macaddr8",
	790:  "money",
	1000: "_bool",
	1001: "_bytea",
	1005: "_int2",
	1007: "_int4",
	1009: "_text",
	1014: "_bpchar",
	1015: "_varchar",
	1016: "_int8",
	1021: "_float4",
	1022: "_float8",
	1115: "_timestamp",
	1182: "_date",
	1183: "_time",
	1185: "_timestamptz",
	1231: "_numeric",
	2951: "_uuid",
	3807: "_jsonb",
	199:  "_json",
}
