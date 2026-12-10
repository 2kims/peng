package sqlite

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/2kims/peng"
)

// MarkApplied records migs in peng_migrations as applied without
// executing their SQL (the backfill step of `peng adopt`). Rows carry
// the same checksum Up records, so adopted migrations are drift-clean.
// Unless force is set, it refuses a database that already has
// recorded migrations; with force, versions already recorded are
// skipped. Same semantics as pg.Provider.MarkApplied.
func (p *Provider) MarkApplied(ctx context.Context, migs []peng.Migration, force bool) error {
	if len(migs) == 0 {
		return fmt.Errorf("peng/sqlite: MarkApplied requires at least one migration")
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	return p.withWriteLock(ctx, func(db *sql.DB) error {
		conn, err := db.Conn(ctx)
		if err != nil {
			return fmt.Errorf("acquire conn: %w", err)
		}
		defer conn.Close()
		return inTx(ctx, conn, func(tx *sql.Tx) error {
			existing, err := p.store.ListMigrations(ctx, tx)
			if err != nil {
				return fmt.Errorf("list applied: %w", err)
			}
			if len(existing) > 0 && !force {
				return fmt.Errorf("peng/sqlite: refusing to adopt into a database that already has %d recorded migration(s) — re-run with --force to add anyway", len(existing))
			}
			applied := make(map[string]bool, len(existing))
			for _, r := range existing {
				applied[r.Version] = true
			}
			for _, m := range migs {
				if applied[m.Version] {
					continue
				}
				if err := p.store.InsertMigration(ctx, tx, m.Version, m.Name, 0, hashSQL(m.UpSQL)); err != nil {
					return fmt.Errorf("record %s_%s as applied: %w", m.Version, m.Name, err)
				}
			}
			return nil
		})
	})
}

// ReplaceAppliedMigrations replaces every peng_migrations row with
// migs, without executing their SQL (squash). Same semantics as
// pg.Provider.ReplaceAppliedMigrations.
func (p *Provider) ReplaceAppliedMigrations(ctx context.Context, migs []peng.Migration) error {
	if len(migs) == 0 {
		return fmt.Errorf("peng/sqlite: ReplaceAppliedMigrations requires at least one migration")
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	return p.withWriteLock(ctx, func(db *sql.DB) error {
		conn, err := db.Conn(ctx)
		if err != nil {
			return fmt.Errorf("acquire conn: %w", err)
		}
		defer conn.Close()
		return inTx(ctx, conn, func(tx *sql.Tx) error {
			existing, err := p.store.ListMigrations(ctx, tx)
			if err != nil {
				return fmt.Errorf("list applied: %w", err)
			}
			for _, r := range existing {
				if err := p.store.DeleteMigration(ctx, tx, r.Version); err != nil {
					return fmt.Errorf("delete old migration row %s: %w", r.Version, err)
				}
			}
			for _, m := range migs {
				if err := p.store.InsertMigration(ctx, tx, m.Version, m.Name, 0, hashSQL(m.UpSQL)); err != nil {
					return fmt.Errorf("record %s_%s as applied: %w", m.Version, m.Name, err)
				}
			}
			return nil
		})
	})
}
