package pg

import (
	"context"
	"fmt"

	"github.com/2kims/peng"
)

// MarkApplied records migs in peng_migrations as already-applied
// without executing their SQL. It is the backfill step of `peng
// adopt`: the migrations have already run against this database under
// another tool (or are a baseline of the live schema), so peng must
// only learn that they are done.
//
// Each row is stored with the real checksum hashSQL(m.UpSQL) — the
// same hash Up records — so adopted migrations are drift-clean: a
// later `peng drift` compares the file against this checksum and finds
// no change. (This is deliberately unlike SchemaApply's empty-checksum
// sentinel, which marks "applied via snapshot, file not authoritative.")
//
// Unless force is set, MarkApplied refuses a database whose
// peng_migrations table already has rows, mirroring SchemaApply's
// freshness guard — adopting twice would double-insert.
func (p *Provider) MarkApplied(ctx context.Context, migs []peng.Migration, force bool) error {
	if len(migs) == 0 {
		return fmt.Errorf("peng/pg: MarkApplied requires at least one migration")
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
		if len(existing) > 0 && !force {
			return fmt.Errorf("peng/pg: refusing to adopt into a database that already has %d recorded migration(s) — re-run with --force to add anyway", len(existing))
		}

		applied := make(map[string]bool, len(existing))
		for _, r := range existing {
			applied[r.Version] = true
		}

		tx, err := conn.Begin(ctx)
		if err != nil {
			return fmt.Errorf("begin tx: %w", err)
		}
		defer tx.Rollback(ctx)

		for _, m := range migs {
			if applied[m.Version] {
				// With --force against a non-fresh DB, skip versions
				// already recorded rather than violate the PK.
				continue
			}
			if err := p.store.InsertMigration(ctx, tx, m.Version, m.Name, 0, hashSQL(m.UpSQL)); err != nil {
				return fmt.Errorf("record %s_%s as applied: %w", m.Version, m.Name, err)
			}
		}
		return tx.Commit(ctx)
	})
}
