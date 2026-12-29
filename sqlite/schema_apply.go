package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/2kims/peng"
	"github.com/2kims/peng/internal/order"
)

// SchemaApply recreates a snapshot's schema (from SchemaDump) in the
// Provider's database, creating the file if needed. Like
// pg.Provider.SchemaApply it refuses a database whose peng_migrations
// already has rows (use `peng up` to advance an existing database);
// it also refuses one that already has a user schema, which the
// snapshot would collide with. A snapshot of another dialect is
// refused before the database is touched.
//
// The snapshot SQL and the bookkeeping run in one transaction: every
// migration on disk with a version <= snap.HeadVersion is recorded as
// applied with an empty checksum, the sentinel for "applied via
// snapshot, not via Up" that drift detection ignores. The snapshot SQL
// must not contain statements that cannot run inside a transaction
// (see ValidateMigrationSQL); a dump never does.
func (p *Provider) SchemaApply(ctx context.Context, snap *peng.Snapshot) error {
	if snap == nil {
		return fmt.Errorf("peng/sqlite: snapshot must not be nil")
	}
	if snap.Dialect != peng.DialectSQLite {
		return fmt.Errorf("peng/sqlite: snapshot dialect %q is not %s; a snapshot can only be applied to a database of the dialect it was dumped from", snap.Dialect, peng.DialectSQLite)
	}
	if err := validateTxSQL("snapshot SQL", snap.SQL, "snapshot"); err != nil {
		return err
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	return p.withWriteLock(ctx, func(db *sql.DB) error {
		existing, err := p.store.ListMigrations(ctx, db)
		if err != nil {
			return fmt.Errorf("list applied: %w", err)
		}
		if len(existing) > 0 {
			return fmt.Errorf("peng/sqlite: refusing to apply snapshot to a non-fresh database (peng_migrations already has %d row(s)). Use `peng up` to advance an existing database", len(existing))
		}
		current, err := DumpSchema(ctx, db)
		if err != nil {
			return err
		}
		if current != "" {
			return fmt.Errorf("peng/sqlite: refusing to apply snapshot to %s: the database already has a schema (tables, indexes, views or triggers); apply it to a new database", p.path)
		}

		inSnapshot, err := snapshotMigrations(p.cfg, snap.HeadVersion)
		if err != nil {
			return err
		}

		conn, err := db.Conn(ctx)
		if err != nil {
			return fmt.Errorf("acquire conn: %w", err)
		}
		defer conn.Close()
		return inTx(ctx, conn, func(tx *sql.Tx) error {
			if strings.TrimSpace(snap.SQL) != "" {
				if _, err := tx.ExecContext(ctx, snap.SQL); err != nil {
					return fmt.Errorf("exec snapshot SQL: %w", err)
				}
			}
			backfilled := 0
			for _, m := range inSnapshot {
				if err := p.store.InsertMigration(ctx, tx, m.Version, m.Name, 0, ""); err != nil {
					return fmt.Errorf("backfill bookkeeping for %s_%s: %w", m.Version, m.Name, err)
				}
				backfilled++
			}
			if backfilled == 0 && snap.HeadVersion != "" {
				p.logger.Warn("peng/sqlite: snapshot has head_version but no migration files match — backfilled 0 rows",
					"head_version", snap.HeadVersion)
			}
			return nil
		})
	})
}

// snapshotMigrations returns the migrations a snapshot with the given
// head contains: those up to it in the migration order file or, without
// one, those with a version up to it.
func snapshotMigrations(cfg peng.Config, head string) ([]peng.Migration, error) {
	set, err := order.Load(cfg)
	if err != nil {
		return nil, err
	}
	if set.HasFile {
		out, err := set.ThroughHead(head)
		if err != nil {
			return nil, fmt.Errorf("peng/sqlite: %w", err)
		}
		return out, nil
	}
	var out []peng.Migration
	for _, m := range set.Migrations {
		if m.Version <= head {
			out = append(out, m)
		}
	}
	return out, nil
}
