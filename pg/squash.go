package pg

import (
	"context"
	"fmt"

	"github.com/2kims/peng"
)

// ReplaceAppliedMigrations replaces peng_migrations with migs without
// executing their SQL. Squash uses this after old migration files have
// been archived so the database bookkeeping matches the new baseline
// and does not leave orphaned rows behind.
func (p *Provider) ReplaceAppliedMigrations(ctx context.Context, migs []peng.Migration) error {
	if len(migs) == 0 {
		return fmt.Errorf("peng/pg: ReplaceAppliedMigrations requires at least one migration")
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	return p.withConnAndLock(ctx, func(conn pgxConn) error {
		if err := p.store.EnsureTables(ctx, conn); err != nil {
			return fmt.Errorf("ensure tables: %w", err)
		}
		existing, err := p.store.ListMigrations(ctx, conn)
		if err != nil {
			return fmt.Errorf("list applied: %w", err)
		}

		tx, err := conn.Begin(ctx)
		if err != nil {
			return fmt.Errorf("begin tx: %w", err)
		}
		defer tx.Rollback(ctx)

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
		return tx.Commit(ctx)
	})
}
