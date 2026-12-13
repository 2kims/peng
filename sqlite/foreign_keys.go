package sqlite

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"regexp"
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

// fkMode is what a migration's `-- peng:foreign_keys` directive asks for.
type fkMode int

const (
	fkOn        fkMode = iota // no directive, or `on`
	fkOff                     // `off`: fail on new violations only
	fkOffStrict               // `off-strict`: fail on any violation
)

// foreignKeysDirective reports whether the migration body opts out of
// foreign keys (`off` or `off-strict`).
func foreignKeysDirective(file, body string) (bool, error) {
	mode, err := foreignKeysDirectiveMode(file, body)
	return mode != fkOn, err
}

// foreignKeysDirectiveMode reads the migration body's directive. The
// directive must be the file's first non-blank line; "on" is accepted as
// an explicit no-op. A `-- peng:foreign_keys` line with another value,
// or one further down the file, is an error rather than silently
// ignored.
func foreignKeysDirectiveMode(file, body string) (fkMode, error) {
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
			return fkOn, fmt.Errorf("%s:%d: the %q directive must be the first line of the file", file, i+1, ForeignKeysOffDirective)
		}
		first = false
		switch strings.ToLower(m[1]) {
		case "off":
			return fkOff, nil
		case "off-strict":
			return fkOffStrict, nil
		case "on":
			// Explicit default; keep scanning for a misplaced directive.
		default:
			return fkOn, fmt.Errorf("%s:%d: unknown value %q in peng:foreign_keys directive (want off or off-strict)", file, i+1, m[1])
		}
	}
	return fkOn, nil
}

// fkRestoreTimeout bounds restoring foreign_keys=ON, which runs even
// after ctx is cancelled.
const fkRestoreTimeout = 5 * time.Second

// withForeignKeysOff runs fn in a write transaction on conn with
// foreign keys off (design decision D3):
//
//  1. PRAGMA foreign_keys=OFF outside the transaction (inside one it is
//     a no-op);
//  2. in the transaction, record the foreign key violations (see
//     foreignKeyViolations), run fn, record them again and fail,
//     rolling back, if any violation was not there before (strict: if
//     there is any violation at all);
//  3. restore foreign_keys=ON in a defer, so it happens on every path
//     (error, panic, cancelled ctx). If the restore fails, the
//     connection is discarded instead of going back to the pool with
//     foreign keys off.
func (p *Provider) withForeignKeysOff(ctx context.Context, conn *sql.Conn, file string, strict bool, fn func(tx *sql.Tx) error) (err error) {
	// The restore is registered before foreign keys are turned off, so
	// it also runs when the PRAGMA itself is interrupted (for example a
	// cancellation racing it) and the connection's state is unknown.
	defer func() {
		if rerr := restoreForeignKeys(ctx, conn); rerr != nil {
			p.logger.Warn("peng/sqlite: could not restore foreign_keys=ON; discarding connection", "err", rerr)
			_ = conn.Raw(func(any) error { return driver.ErrBadConn })
			if err == nil {
				err = fmt.Errorf("restore foreign keys: %w", rerr)
			}
		}
	}()
	if err := disableForeignKeys(ctx, conn); err != nil {
		return fmt.Errorf("disable foreign keys: %w", err)
	}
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
		if strict {
			if len(after) > 0 {
				return fmt.Errorf("%s ran with foreign keys off-strict and left %s; the migration was rolled back", file, describeStrictViolations(ctx, tx, before, after))
			}
			return nil
		}
		if added := newViolations(before, after); len(added) > 0 {
			return fmt.Errorf("%s ran with foreign keys off and left %s; the migration was rolled back", file, describeViolations(ctx, tx, added, before, after))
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

// disableForeignKeys turns foreign keys off on conn. It is a variable so
// a test can make it fail after the PRAGMA took effect, as a
// cancellation racing the Exec can.
var disableForeignKeys = func(ctx context.Context, conn *sql.Conn) error {
	_, err := conn.ExecContext(ctx, "PRAGMA foreign_keys = OFF")
	return err
}
