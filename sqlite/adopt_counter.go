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
	"github.com/2kims/peng/internal/order"
)

// AdoptOptions selects the migration Adopt records migrations through,
// exactly one of: the migration whose counter is PRAGMA user_version
// (FromUserVersion), or the migration whose version is Through (any
// version naming, timestamps included).
type AdoptOptions struct {
	FromUserVersion bool
	Through         string
}

// AdoptError is Adopt refusing its options or the migrations' versions
// (category usage, docs/rust-compat-contract.md section 5.11).
type AdoptError struct{ Msg string }

func (e *AdoptError) Error() string { return e.Msg }

func adoptErrorf(format string, args ...any) error {
	return &AdoptError{Msg: "peng/sqlite: adopt: " + fmt.Sprintf(format, args...)}
}

// Adopt takes over a database that another runner built (contract
// 5.11): under the lock, in one transaction, it records every migration
// whose version sorts at or below a target version in byte order (the
// order Up applies them in) as applied, with the checksum Up records,
// without running its SQL.
//
// With opts.Through the target is that version, which must be exactly
// the version of one of the migrations; any naming works. With
// FromUserVersion it is the migration whose counter is N = PRAGMA
// user_version: then every version must fit in a 32-bit signed integer,
// sort in numeric order, and the migrations up to N must be exactly 1..N.
//
// It is a no-op returning nothing when the database file is missing or
// empty (the file is not created), when peng_migrations already has
// rows, or when user_version is 0; so `adopt` then `up` can run on every
// start.
func (p *Provider) Adopt(ctx context.Context, opts AdoptOptions) ([]peng.Migration, error) {
	switch {
	case opts.FromUserVersion && opts.Through != "":
		return nil, adoptErrorf("give FromUserVersion or Through, not both")
	case !opts.FromUserVersion && opts.Through == "":
		return nil, adoptErrorf("give FromUserVersion or Through")
	case !opts.FromUserVersion && !isVersion(opts.Through):
		// Quoted as is, not with %q, so the Rust engine gives the same bytes.
		return nil, &AdoptError{Msg: `peng/sqlite: adopt: through "` + opts.Through + `" is not a migration version (one or more ASCII digits)`}
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	if p.isClosed() {
		return nil, errClosed
	}
	if !nonEmptyFile(p.path) {
		return nil, nil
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
		through := opts.Through
		var n int64
		if opts.FromUserVersion {
			if err := tx.QueryRowContext(ctx, "PRAGMA main.user_version").Scan(&n); err != nil {
				return fmt.Errorf("read user_version: %w", toSQLError(err))
			}
			if n < 0 {
				return adoptErrorf("PRAGMA user_version is %d; adopt needs a version of 0 or more", n)
			}
			if n == 0 {
				return nil
			}
		}
		if has, err := order.Exists(p.cfg.MigrationsDir); err != nil {
			return err
		} else if has {
			return adoptErrorf("adopt does not support a migration order file yet; adopt the database before running `peng order init`")
		}
		all, err := peng.CollectMigrations(p.cfg.MigrationsDir)
		if err != nil {
			return err
		}
		if opts.FromUserVersion {
			if through, err = counterVersion(all, n); err != nil {
				return err
			}
		}
		sel, err := adoptThrough(all, through)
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

// isVersion reports whether v is a migration version: one or more ASCII
// digits, as in migration file names (contract 5.2).
func isVersion(v string) bool {
	if v == "" {
		return false
	}
	for i := 0; i < len(v); i++ {
		if v[i] < '0' || v[i] > '9' {
			return false
		}
	}
	return true
}

// adoptThrough returns the migrations (in version order) whose version
// sorts at or below v in byte order, the order Up applies them in. v must
// be the version of one of them.
func adoptThrough(all []peng.Migration, v string) ([]peng.Migration, error) {
	for i := range all {
		if all[i].Version == v {
			var sel []peng.Migration
			for _, m := range all {
				if m.Version <= v {
					sel = append(sel, m)
				}
			}
			return sel, nil
		}
	}
	return nil, adoptErrorf("no migration has version %s", v)
}

// counterVersion returns the version of the migration whose counter is
// n, after checking that the versions are counters, that their byte
// order (the order Up applies them in) is their numeric order, and that
// the ones up to n are exactly 1..n. Versions after counter n that are
// not 32-bit counters (a project that moved on to timestamps) end the
// list: they are above n and never adopted.
func counterVersion(all []peng.Migration, n int64) (string, error) {
	counters := make([]int64, 0, len(all))
	highest := -1
	for i := range all {
		m := &all[i]
		// Versions are ASCII digits (collection checked them).
		digits := strings.TrimLeft(m.Version, "0")
		c, err := int64(0), error(nil)
		if digits != "" {
			c, err = strconv.ParseInt(digits, 10, 32)
		}
		if err != nil && highest >= 0 && counters[highest] >= n {
			break
		}
		if err != nil {
			return "", adoptErrorf("migration %s_%s has version %s, which does not fit in a 32-bit signed integer; adopt needs counter versions 1, 2, 3, …", m.Version, m.Name, m.Version)
		}
		counters = append(counters, c)
		// Up applies migrations in byte order (contract 5.2): it must be
		// the numeric order, or up would run them out of counter order.
		if i > 0 && c < counters[i-1] {
			p := &all[i-1]
			return "", adoptErrorf("migrations %s_%s and %s_%s are out of numeric order: up applies them in byte order (%s sorts before %s), so counter versions must be zero-padded to one width", p.Version, p.Name, m.Version, m.Name, p.Version, m.Version)
		}
		if highest < 0 || c > counters[highest] {
			highest = i
		}
	}
	if highest < 0 {
		return "", adoptErrorf("version %d is beyond the highest migration: there are no migrations", n)
	}
	if n > counters[highest] {
		return "", adoptErrorf("version %d is beyond the highest migration, %s_%s", n, all[highest].Version, all[highest].Name)
	}
	seen := make(map[int64]*peng.Migration, len(counters))
	for i, c := range counters {
		m := &all[i]
		if c > n {
			continue
		}
		if c == 0 {
			return "", adoptErrorf("migration %s_%s has version 0; adopt needs counter versions starting at 1", m.Version, m.Name)
		}
		if o, dup := seen[c]; dup {
			return "", adoptErrorf("migrations %s_%s and %s_%s are both version %d; adopt needs one migration per counter value", o.Version, o.Name, m.Version, m.Name, c)
		}
		seen[c] = m
	}
	for k := int64(1); k <= n; k++ {
		if seen[k] == nil {
			return "", adoptErrorf("no migration has version %d; adopt needs migrations 1 to %d without gaps", k, n)
		}
	}
	return seen[n].Version, nil
}
