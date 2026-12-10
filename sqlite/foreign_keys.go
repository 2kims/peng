package sqlite

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
)

// ForeignKeysOffDirective is the first-line directive that makes a
// migration file run with foreign keys off (design decision D3), for
// example a table rebuild (https://sqlite.org/lang_altertable.html,
// "Making Other Kinds Of Table Schema Changes").
const ForeignKeysOffDirective = "-- peng:foreign_keys off"

// directiveLine matches a `-- peng:foreign_keys <value>` line.
var directiveLine = regexp.MustCompile(`(?i)^--\s*peng:foreign_keys\b\s*(\S*)\s*$`)

// foreignKeysDirective reports whether the migration body opts out of
// foreign keys. The directive must be the file's first non-blank line;
// "on" is accepted as an explicit no-op. A `-- peng:foreign_keys` line
// with another value, or one further down the file, is an error rather
// than silently ignored.
func foreignKeysDirective(file, body string) (bool, error) {
	first := true
	for i, line := range strings.Split(strings.TrimPrefix(body, "\ufeff"), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		m := directiveLine.FindStringSubmatch(line)
		if m == nil {
			first = false
			continue
		}
		if !first {
			return false, fmt.Errorf("%s:%d: the %q directive must be the first line of the file", file, i+1, ForeignKeysOffDirective)
		}
		first = false
		switch strings.ToLower(m[1]) {
		case "off":
			return true, nil
		case "on":
			// Explicit default; keep scanning for a misplaced directive.
		default:
			return false, fmt.Errorf("%s:%d: unknown value %q in peng:foreign_keys directive (want off)", file, i+1, m[1])
		}
	}
	return false, nil
}

// fkRestoreTimeout bounds restoring foreign_keys=ON, which runs even
// after ctx is cancelled.
const fkRestoreTimeout = 5 * time.Second

// withForeignKeysOff runs fn in a write transaction on conn with
// foreign keys off (design decision D3):
//
//  1. PRAGMA foreign_keys=OFF outside the transaction (inside one it is
//     a no-op);
//  2. in the transaction, record PRAGMA foreign_key_check, run fn, run
//     the check again and fail, rolling back, if it finds violations
//     the database did not already have;
//  3. restore foreign_keys=ON in a defer, so it happens on every path
//     (error, panic, cancelled ctx). If the restore fails, the
//     connection is discarded instead of going back to the pool with
//     foreign keys off.
func (p *Provider) withForeignKeysOff(ctx context.Context, conn *sql.Conn, file string, fn func(tx *sql.Tx) error) (err error) {
	if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys = OFF"); err != nil {
		return fmt.Errorf("disable foreign keys: %w", err)
	}
	defer func() {
		if rerr := restoreForeignKeys(ctx, conn); rerr != nil {
			p.logger.Warn("peng/sqlite: could not restore foreign_keys=ON; discarding connection", "err", rerr)
			_ = conn.Raw(func(any) error { return driver.ErrBadConn })
			if err == nil {
				err = fmt.Errorf("restore foreign keys: %w", rerr)
			}
		}
	}()
	if on, err := foreignKeysEnabled(ctx, conn); err != nil {
		return fmt.Errorf("disable foreign keys: %w", err)
	} else if on {
		return fmt.Errorf("disable foreign keys: PRAGMA foreign_keys is still on")
	}

	return inTx(ctx, conn, func(tx *sql.Tx) error {
		before, err := foreignKeyViolations(ctx, tx)
		if err != nil {
			return fmt.Errorf("foreign key check before migration: %w", err)
		}
		if err := fn(tx); err != nil {
			return err
		}
		after, err := foreignKeyViolations(ctx, tx)
		if err != nil {
			return fmt.Errorf("foreign key check: %w", err)
		}
		if added := newViolations(before, after); len(added) > 0 {
			return fmt.Errorf("%s ran with foreign keys off and left %s; the migration was rolled back", file, describeViolations(added))
		}
		return nil
	})
}

func restoreForeignKeys(ctx context.Context, conn *sql.Conn) error {
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), fkRestoreTimeout)
	defer cancel()
	if _, err := conn.ExecContext(rctx, "PRAGMA foreign_keys = ON"); err != nil {
		return err
	}
	on, err := foreignKeysEnabled(rctx, conn)
	if err != nil {
		return err
	}
	if !on {
		return fmt.Errorf("PRAGMA foreign_keys is still off")
	}
	return nil
}

func foreignKeysEnabled(ctx context.Context, conn *sql.Conn) (bool, error) {
	var on int
	if err := conn.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&on); err != nil {
		return false, err
	}
	return on == 1, nil
}

// fkEdge identifies a set of violations: rows of table whose foreign
// key into parent points at a missing row. Violations are compared by
// count per edge rather than by rowid, because a table rebuild may
// renumber the rows of a table that already had orphans.
type fkEdge struct{ table, parent string }

type fkViolations struct {
	count  map[fkEdge]int
	sample map[fkEdge]string // one rowid per edge, for the message
}

func foreignKeyViolations(ctx context.Context, tx *sql.Tx) (fkViolations, error) {
	v := fkViolations{count: map[fkEdge]int{}, sample: map[fkEdge]string{}}
	rows, err := tx.QueryContext(ctx, "PRAGMA foreign_key_check")
	if err != nil {
		return v, err
	}
	defer rows.Close()
	for rows.Next() {
		var (
			table, parent string
			rowid         sql.NullInt64
			fkid          int64
		)
		if err := rows.Scan(&table, &rowid, &parent, &fkid); err != nil {
			return v, err
		}
		e := fkEdge{table, parent}
		v.count[e]++
		if _, ok := v.sample[e]; !ok && rowid.Valid {
			v.sample[e] = fmt.Sprintf("rowid %d", rowid.Int64)
		}
	}
	return v, rows.Err()
}

type fkAdded struct {
	edge   fkEdge
	n      int
	sample string
}

func newViolations(before, after fkViolations) []fkAdded {
	var out []fkAdded
	for e, n := range after.count {
		if d := n - before.count[e]; d > 0 {
			out = append(out, fkAdded{edge: e, n: d, sample: after.sample[e]})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].edge.table != out[j].edge.table {
			return out[i].edge.table < out[j].edge.table
		}
		return out[i].edge.parent < out[j].edge.parent
	})
	return out
}

func describeViolations(added []fkAdded) string {
	parts := make([]string, len(added))
	for i, a := range added {
		s := fmt.Sprintf("%d new row(s) in %s referencing missing rows of %s", a.n, a.edge.table, a.edge.parent)
		if a.sample != "" {
			s += " (e.g. " + a.sample + ")"
		}
		parts[i] = s
	}
	return "foreign key violations: " + strings.Join(parts, "; ")
}
