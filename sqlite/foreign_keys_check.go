package sqlite

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
)

// fkViolationKey identifies a foreign key violation by content: the
// child table, the parent table, the foreign key (SQLite's id for it in
// pragma_foreign_key_list of the child) and the values of the child
// row's foreign key columns. Rowids are deliberately not part of it: a
// table rebuild (the 12-step ALTER) may renumber them, but it copies
// the foreign key values, so a pre-existing orphan keeps its key.
type fkViolationKey struct {
	table, parent string
	fkid          int64
	values        string // the FK column values, encoded by encodeFKValues
}

// fkViolations is a multiset of violations: how many child rows have
// each key.
type fkViolations map[fkViolationKey]int

// fkDef is one foreign key of a child table.
type fkDef struct {
	from []string // child columns, in key order
	to   []string // parent columns ("" when the key targets the parent's primary key)
}

// foreignKeyViolations returns every row PRAGMA foreign_key_check
// reports, keyed by content. For each reported row it reads the
// child's foreign key column values by rowid, selected as rowid,
// _rowid_ or oid, whichever the table does not declare as a column (see
// rowidColumnName). WITHOUT ROWID tables
// report no rowid; their violating rows are found by looking up the
// foreign key values in the parent directly.
func foreignKeyViolations(ctx context.Context, tx *sql.Tx) (fkViolations, error) {
	type reported struct {
		table, parent string
		rowid         sql.NullInt64
		fkid          int64
	}
	var all []reported
	rows, err := tx.QueryContext(ctx, "PRAGMA foreign_key_check")
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var r reported
		if err := rows.Scan(&r.table, &r.rowid, &r.parent, &r.fkid); err != nil {
			rows.Close()
			return nil, err
		}
		all = append(all, r)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	out := fkViolations{}
	defs := map[string]map[int64]fkDef{}
	rowidNames := map[string]string{}              // table -> the name its rowid is selected by
	withoutRowid := map[[2]string]map[int64]bool{} // (table, parent) -> fkids
	for _, r := range all {
		tdefs, ok := defs[r.table]
		if !ok {
			if tdefs, err = foreignKeyDefs(ctx, tx, r.table); err != nil {
				return nil, fmt.Errorf("foreign keys of %s: %w", r.table, err)
			}
			defs[r.table] = tdefs
		}
		def, ok := tdefs[r.fkid]
		if !ok {
			return nil, fmt.Errorf("foreign_key_check reported foreign key %d of %s, which pragma_foreign_key_list does not list", r.fkid, r.table)
		}
		if !r.rowid.Valid {
			k := [2]string{r.table, r.parent}
			if withoutRowid[k] == nil {
				withoutRowid[k] = map[int64]bool{}
			}
			withoutRowid[k][r.fkid] = true
			continue
		}
		rowidName, ok := rowidNames[r.table]
		if !ok {
			if rowidName, err = rowidColumnName(ctx, tx, r.table); err != nil {
				return nil, fmt.Errorf("columns of %s: %w", r.table, err)
			}
			rowidNames[r.table] = rowidName
		}
		if rowidName == "" {
			return nil, fmt.Errorf("read %s rowid %d: the table declares columns named rowid, _rowid_ and oid, so its rowid cannot be selected", r.table, r.rowid.Int64)
		}
		q := "SELECT " + fkValueExprs("", def.from) + " FROM main." + fkQuoteIdent(r.table) + " WHERE " + rowidName + " = ?"
		vals := make([]any, len(def.from))
		ptrs := make([]any, len(vals))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := tx.QueryRowContext(ctx, q, r.rowid.Int64).Scan(ptrs...); err != nil {
			return nil, fmt.Errorf("read %s rowid %d: %w", r.table, r.rowid.Int64, err)
		}
		out[fkViolationKey{r.table, r.parent, r.fkid, encodeFKValues(vals)}]++
	}

	for k, fkids := range withoutRowid {
		for fkid := range fkids {
			if err := danglingWithoutRowid(ctx, tx, k[0], k[1], fkid, defs[k[0]][fkid], out); err != nil {
				return nil, fmt.Errorf("foreign key %d of %s: %w", fkid, k[0], err)
			}
		}
	}
	return out, nil
}

// rowidColumnName returns the first of rowid, _rowid_ and oid that
// table does not declare as a column (SQLite matches column names
// case-insensitively, ASCII only, and a declared column hides the
// rowid alias of the same name), or "" when it declares all three.
// pragma_table_xinfo also lists hidden and generated columns.
func rowidColumnName(ctx context.Context, tx *sql.Tx, table string) (string, error) {
	var name sql.NullString
	err := tx.QueryRowContext(ctx, rowidNameQuery, table).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return name.String, err
}

// rowidNameQuery picks the rowid alias a table leaves free; the Rust
// engine runs the same text (contract 5.7).
const rowidNameQuery = `SELECT n FROM (SELECT 1 AS o, 'rowid' AS n UNION ALL SELECT 2, '_rowid_' UNION ALL SELECT 3, 'oid') ` +
	`WHERE NOT EXISTS (SELECT 1 FROM pragma_table_xinfo(?, 'main') WHERE name = n COLLATE NOCASE) ORDER BY o LIMIT 1`

// foreignKeyDefs returns the foreign keys of table by id.
func foreignKeyDefs(ctx context.Context, tx *sql.Tx, table string) (map[int64]fkDef, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id, "from", "to" FROM pragma_foreign_key_list(?, 'main') ORDER BY id, seq`, table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]fkDef{}
	for rows.Next() {
		var (
			id   int64
			from string
			to   sql.NullString
		)
		if err := rows.Scan(&id, &from, &to); err != nil {
			return nil, err
		}
		d := out[id]
		d.from = append(d.from, from)
		d.to = append(d.to, to.String)
		out[id] = d
	}
	return out, rows.Err()
}

// danglingWithoutRowid adds the violations of one foreign key of a
// WITHOUT ROWID table: child rows whose (non-NULL) key has no match in
// the parent, or every such row when the parent table is missing.
func danglingWithoutRowid(ctx context.Context, tx *sql.Tx, table, parent string, fkid int64, def fkDef, out fkViolations) error {
	var where []string
	for _, c := range def.from {
		where = append(where, "c."+fkQuoteIdent(c)+" IS NOT NULL")
	}
	// SQLite resolves the REFERENCES name case-insensitively (ASCII), so
	// "REFERENCES P" names table p.
	var parentExists int
	if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM main.sqlite_schema WHERE type = 'table' AND name = ? COLLATE NOCASE", parent).Scan(&parentExists); err != nil {
		return err
	}
	if parentExists > 0 {
		to := def.to
		if hasEmpty(to) {
			pk, err := primaryKeyColumns(ctx, tx, parent)
			if err != nil {
				return err
			}
			if len(pk) != len(def.from) {
				return fmt.Errorf("parent %s has %d primary key column(s), the foreign key has %d", parent, len(pk), len(def.from))
			}
			to = pk
		}
		var match []string
		for i, c := range def.from {
			match = append(match, "p."+fkQuoteIdent(to[i])+" = c."+fkQuoteIdent(c))
		}
		where = append(where, "NOT EXISTS (SELECT 1 FROM main."+fkQuoteIdent(parent)+" AS p WHERE "+strings.Join(match, " AND ")+")")
	}
	cols := def.from
	q := "SELECT " + fkValueExprs("c.", def.from) + " FROM main." + fkQuoteIdent(table) + " AS c WHERE " + strings.Join(where, " AND ")
	rows, err := tx.QueryContext(ctx, q)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(vals))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return err
		}
		out[fkViolationKey{table, parent, fkid, encodeFKValues(vals)}]++
	}
	return rows.Err()
}

func primaryKeyColumns(ctx context.Context, tx *sql.Tx, table string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, "SELECT name FROM pragma_table_info(?, 'main') WHERE pk > 0 ORDER BY pk", table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		out = append(out, name)
	}
	return out, rows.Err()
}

// encodeFKValues renders a foreign key's values as "(v1, v2)", the
// form error messages show. Numbers and text that print the same are
// the same key (42 and '42', see numericText), so a rebuild that
// changes a column's affinity does not turn an old orphan into a "new"
// one.
func encodeFKValues(vals []any) string {
	parts := make([]string, len(vals))
	for i, v := range vals {
		switch x := v.(type) {
		case nil:
			parts[i] = "NULL"
		case int64:
			parts[i] = strconv.FormatInt(x, 10)
		case float64:
			parts[i] = strconv.FormatFloat(x, 'g', -1, 64)
		case string:
			if n, ok := numericText(x); ok {
				parts[i] = n
			} else {
				parts[i] = strconv.Quote(x)
			}
		case []byte:
			parts[i] = "x'" + hex.EncodeToString(x) + "'"
		default:
			parts[i] = strconv.Quote(fmt.Sprint(x))
		}
	}
	return "(" + strings.Join(parts, ", ") + ")"
}

// numericText reports whether s is exactly how encodeFKValues prints
// some integer or finite float, so text '42' and integer 42 encode the
// same. Anything else ('042', ' 42', '42.0', '1e3') stays quoted text.
func numericText(s string) (string, bool) {
	if n, err := strconv.ParseInt(s, 10, 64); err == nil && strconv.FormatInt(n, 10) == s {
		return s, true
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsInf(f, 0) || math.IsNaN(f) {
		return "", false
	}
	if strconv.FormatFloat(f, 'g', -1, 64) == s {
		return s, true
	}
	return "", false
}

// newViolations compares two multisets of violations and returns each
// key whose count rose, sorted for a stable message.
func newViolations(before, after fkViolations) []fkViolationKey {
	var out []fkViolationKey
	for k, n := range after {
		if n > before[k] {
			out = append(out, k)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.table != b.table {
			return a.table < b.table
		}
		if a.fkid != b.fkid {
			return a.fkid < b.fkid
		}
		return a.values < b.values
	})
	return out
}

// maxReportedViolations is how many new violations an error lists.
const maxReportedViolations = 5

// describeViolations lists up to maxReportedViolations new violations
// as "table(fk columns) = (values) → parent".
func describeViolations(ctx context.Context, tx *sql.Tx, added []fkViolationKey, before, after fkViolations) string {
	defs := map[string]map[int64]fkDef{}
	var parts []string
	for i, k := range added {
		if i == maxReportedViolations {
			parts = append(parts, fmt.Sprintf("and %d more", len(added)-maxReportedViolations))
			break
		}
		cols := "?"
		if _, ok := defs[k.table]; !ok {
			d, err := foreignKeyDefs(ctx, tx, k.table)
			if err == nil {
				defs[k.table] = d
			}
		}
		if d, ok := defs[k.table][k.fkid]; ok {
			cols = strings.Join(d.from, ", ")
		}
		s := fmt.Sprintf("%s(%s) = %s → %s", k.table, cols, k.values, k.parent)
		if extra := after[k] - before[k]; extra > 1 {
			s += fmt.Sprintf(" (%d new rows)", extra)
		}
		parts = append(parts, s)
	}
	return "new foreign key violation(s): " + strings.Join(parts, "; ")
}

// strictViolations lists every key that has violating rows after an
// off-strict migration, sorted like newViolations.
func strictViolations(after fkViolations) []fkViolationKey {
	return newViolations(nil, after)
}

// describeStrictViolations lists up to maxReportedViolations keys that
// still have violating rows as "table(fk columns) = (values) → parent
// (existing rows: E, new rows: N)": E rows were there before the
// migration, N were added.
func describeStrictViolations(ctx context.Context, tx *sql.Tx, before, after fkViolations) string {
	keys := strictViolations(after)
	defs := map[string]map[int64]fkDef{}
	var parts []string
	for i, k := range keys {
		if i == maxReportedViolations {
			parts = append(parts, fmt.Sprintf("and %d more", len(keys)-maxReportedViolations))
			break
		}
		cols := "?"
		if _, ok := defs[k.table]; !ok {
			d, err := foreignKeyDefs(ctx, tx, k.table)
			if err == nil {
				defs[k.table] = d
			}
		}
		if d, ok := defs[k.table][k.fkid]; ok {
			cols = strings.Join(d.from, ", ")
		}
		existing, added := min(before[k], after[k]), max(after[k]-before[k], 0)
		parts = append(parts, fmt.Sprintf("%s(%s) = %s → %s (existing rows: %d, new rows: %d)", k.table, cols, k.values, k.parent, existing, added))
	}
	return "foreign key violation(s): " + strings.Join(parts, "; ")
}

func fkQuoteIdent(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }

// fkValueExprs selects foreign key columns as `+col`: the unary plus
// returns the stored value unchanged but has no declared type, so the
// driver does not turn TEXT in a DATE/DATETIME/TIMESTAMP column into a
// time.Time. Violation keys and messages then show the stored text.
func fkValueExprs(prefix string, cols []string) string {
	q := make([]string, len(cols))
	for i, c := range cols {
		q[i] = "+" + prefix + fkQuoteIdent(c)
	}
	return strings.Join(q, ", ")
}
