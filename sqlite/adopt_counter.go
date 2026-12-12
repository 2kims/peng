package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strconv"
	"strings"

	"github.com/2kims/peng"
)

// AdoptOptions selects the version Adopt records migrations through:
// PRAGMA user_version (FromUserVersion) or Through. Through 0 adopts
// nothing.
type AdoptOptions struct {
	FromUserVersion bool
	Through         int64
}

// AdoptError is Adopt refusing its options or the migrations' versions
// (category usage, docs/rust-compat-contract.md section 5.11).
type AdoptError struct{ Msg string }

func (e *AdoptError) Error() string { return e.Msg }

func adoptErrorf(format string, args ...any) error {
	return &AdoptError{Msg: "peng/sqlite: adopt: " + fmt.Sprintf(format, args...)}
}

// Adopt takes over a database that another runner built and versioned
// with counters (contract 5.11): under the lock, in one transaction, it
// records every migration whose version, as an integer, is at most N as
// applied, with the checksum Up records, without running its SQL. N is
// PRAGMA user_version or opts.Through. The migrations up to N must be
// exactly 1..N, and every version must fit in a 32-bit signed integer.
//
// It is a no-op returning nothing when the database file is missing or
// empty (the file is not created), when peng_migrations already has
// rows, or when N is 0; so `adopt` then `up` can run on every start.
func (p *Provider) Adopt(ctx context.Context, opts AdoptOptions) ([]peng.Migration, error) {
	if opts.FromUserVersion && opts.Through != 0 {
		return nil, adoptErrorf("give FromUserVersion or Through, not both")
	}
	if opts.Through < 0 {
		return nil, adoptErrorf("version %d is negative", opts.Through)
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	if !nonEmptyFile(p.path) {
		return nil, nil
	}
	if p.isClosed() {
		return nil, errClosed
	}
	lock, err := AcquireLock(ctx, p.path)
	if err != nil {
		return nil, fmt.Errorf("acquire lock: %w", err)
	}
	defer func() {
		if uerr := lock.Release(); uerr != nil {
			p.logger.Warn("peng/sqlite: failed to release lock", "err", uerr)
		}
	}()
	if !nonEmptyFile(p.path) {
		return nil, nil
	}
	// The read pool opens without creating: the file exists.
	db, err := p.readDB(ctx)
	if err != nil || db == nil {
		return nil, err
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, fmt.Errorf("acquire conn: %w", err)
	}
	defer conn.Close()

	var adopted []peng.Migration
	err = inTx(ctx, conn, func(tx *sql.Tx) error {
		has, _, err := bookkeepingTablesExist(ctx, tx)
		if err != nil {
			return fmt.Errorf("list applied: %w", err)
		}
		if has {
			rows, err := p.store.ListMigrations(ctx, tx)
			if err != nil {
				return fmt.Errorf("list applied: %w", err)
			}
			if len(rows) > 0 {
				return nil
			}
		}
		n := opts.Through
		if opts.FromUserVersion {
			if err := tx.QueryRowContext(ctx, "PRAGMA main.user_version").Scan(&n); err != nil {
				return fmt.Errorf("read user_version: %w", toSQLError(err))
			}
			if n < 0 {
				return adoptErrorf("PRAGMA user_version is %d; adopt needs a version of 0 or more", n)
			}
		}
		if n == 0 {
			return nil
		}
		all, err := peng.CollectMigrations(p.cfg.MigrationsDir)
		if err != nil {
			return err
		}
		sel, err := adoptSelect(all, n)
		if err != nil {
			return err
		}
		if err := p.store.EnsureTables(ctx, tx); err != nil {
			return fmt.Errorf("ensure tables: %w", err)
		}
		for _, m := range sel {
			if err := p.store.InsertMigration(ctx, tx, m.Version, m.Name, 0, hashSQL(m.UpSQL)); err != nil {
				return fmt.Errorf("record %s_%s as applied: %w", m.Version, m.Name, toSQLError(err))
			}
		}
		adopted = sel
		return nil
	})
	if err != nil {
		return nil, err
	}
	return adopted, nil
}

// nonEmptyFile reports whether path is a file with at least one byte. A
// path that cannot be examined counts as present, so opening it reports
// the error.
func nonEmptyFile(path string) bool {
	fi, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false
	}
	return err != nil || fi.IsDir() || fi.Size() > 0
}

// adoptSelect returns the migrations (in version order) whose counter
// is at most n, after checking that every version is a counter and the
// ones up to n are exactly 1..n, and that their byte order (the order
// Up applies them in) is their numeric order.
func adoptSelect(all []peng.Migration, n int64) ([]peng.Migration, error) {
	counters := make([]int64, len(all))
	highest := -1
	for i := range all {
		m := &all[i]
		// Versions are ASCII digits (collection checked them).
		digits := strings.TrimLeft(m.Version, "0")
		c, err := int64(0), error(nil)
		if digits != "" {
			c, err = strconv.ParseInt(digits, 10, 32)
		}
		if err != nil {
			return nil, adoptErrorf("migration %s_%s has version %s, which does not fit in a 32-bit signed integer; adopt needs counter versions 1, 2, 3, …", m.Version, m.Name, m.Version)
		}
		counters[i] = c
		// Up applies migrations in byte order (contract 5.2): it must be
		// the numeric order, or up would run them out of counter order.
		if i > 0 && c < counters[i-1] {
			p := &all[i-1]
			return nil, adoptErrorf("migrations %s_%s and %s_%s are out of numeric order: up applies them in byte order (%s sorts before %s), so counter versions must be zero-padded to one width", p.Version, p.Name, m.Version, m.Name, p.Version, m.Version)
		}
		if highest < 0 || c > counters[highest] {
			highest = i
		}
	}
	if highest < 0 {
		return nil, adoptErrorf("version %d is beyond the highest migration: there are no migrations", n)
	}
	if n > counters[highest] {
		return nil, adoptErrorf("version %d is beyond the highest migration, %s_%s", n, all[highest].Version, all[highest].Name)
	}
	seen := make(map[int64]*peng.Migration, len(all))
	var sel []peng.Migration
	for i := range all {
		m, c := &all[i], counters[i]
		if c > n {
			continue
		}
		if c == 0 {
			return nil, adoptErrorf("migration %s_%s has version 0; adopt needs counter versions starting at 1", m.Version, m.Name)
		}
		if o, dup := seen[c]; dup {
			return nil, adoptErrorf("migrations %s_%s and %s_%s are both version %d; adopt needs one migration per counter value", o.Version, o.Name, m.Version, m.Name, c)
		}
		seen[c] = m
		sel = append(sel, *m)
	}
	for k := int64(1); k <= n; k++ {
		if seen[k] == nil {
			return nil, adoptErrorf("no migration has version %d; adopt needs migrations 1 to %d without gaps", k, n)
		}
	}
	return sel, nil
}
