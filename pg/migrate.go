package pg

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"github.com/2kims/peng"
	"github.com/2kims/peng/internal/order"
)

// Up applies every pending migration in version order. When an
// out-of-order pending is detected (version older than the current
// head), behavior depends on the Provider's OutOfOrderPolicy:
// OutOfOrderError (default) returns an error before applying any
// pendings; OutOfOrderWarn logs a warning and applies anyway.
//
// With a migration order file, Up applies the migrations in the file's
// order instead, and refuses migrations that are not in it.
func (p *Provider) Up(ctx context.Context) ([]peng.Migration, error) {
	return p.up(ctx, false)
}

// UpUnordered is Up for development databases: with a migration order
// file, it also applies the migrations that are not in the file yet,
// after the ordered ones, and only warns when the database did not follow
// the file. Without an order file it is Up.
func (p *Provider) UpUnordered(ctx context.Context) ([]peng.Migration, error) {
	return p.up(ctx, true)
}

// planOrdered is order.Set.PlanUp with p's policy; it logs the migrations
// applied late.
func (p *Provider) planOrdered(set *order.Set, applied []peng.MigrationRecord, unordered bool) ([]peng.Migration, error) {
	pending, late, err := set.PlanUp(applied, unordered, p.outOfOrder == peng.OutOfOrderWarn)
	if err != nil {
		return nil, fmt.Errorf("peng/pg: %w", err)
	}
	for _, m := range late {
		p.logger.Warn("peng/pg: applying a migration after ones that follow it in the order file",
			"version", m.Version, "name", m.Name)
	}
	return pending, nil
}

func (p *Provider) up(ctx context.Context, unordered bool) ([]peng.Migration, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.store == nil {
		return nil, fmt.Errorf("peng/pg: no store configured")
	}

	var applied []peng.Migration
	err := p.withConnAndLock(ctx, func(conn pgxConn) error {
		if err := p.store.EnsureTables(ctx, conn); err != nil {
			return fmt.Errorf("ensure tables: %w", err)
		}
		set, err := order.Load(p.cfg)
		if err != nil {
			return err
		}
		appliedRows, err := p.store.ListMigrations(ctx, conn)
		if err != nil {
			return fmt.Errorf("list applied: %w", err)
		}
		var pending []peng.Migration
		if set.HasFile {
			pending, err = p.planOrdered(set, appliedRows, unordered)
		} else {
			pending, err = p.planByVersion(set.Migrations, appliedRows)
		}
		if err != nil {
			return err
		}

		for _, m := range pending {
			err := p.withRetry(ctx, func() error {
				return p.applyMigration(ctx, conn, m)
			})
			if err != nil {
				return fmt.Errorf("apply %s_%s: %w", m.Version, m.Name, err)
			}
			applied = append(applied, m)
		}
		return nil
	})
	return applied, err
}

// CheckUp returns the error Up (or UpUnordered, when unordered is set)
// would return for a database or directory that does not match the
// migration order file. It applies nothing.
func (p *Provider) CheckUp(ctx context.Context, unordered bool) error {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.store == nil {
		return fmt.Errorf("peng/pg: no store configured")
	}
	set, err := order.Load(p.cfg)
	if err != nil || !set.HasFile {
		return err
	}
	return p.withConnAndLock(ctx, func(conn pgxConn) error {
		if err := p.store.EnsureTables(ctx, conn); err != nil {
			return fmt.Errorf("ensure tables: %w", err)
		}
		applied, err := p.store.ListMigrations(ctx, conn)
		if err != nil {
			return fmt.Errorf("list applied: %w", err)
		}
		if _, _, err := set.PlanUp(applied, unordered, p.outOfOrder == peng.OutOfOrderWarn); err != nil {
			return fmt.Errorf("peng/pg: %w", err)
		}
		return nil
	})
}

// planByVersion returns the pending migrations of a project without an
// order file, in version order.
func (p *Provider) planByVersion(all []peng.Migration, appliedRows []peng.MigrationRecord) ([]peng.Migration, error) {
	appliedSet := make(map[string]bool, len(appliedRows))
	maxApplied := ""
	for _, r := range appliedRows {
		appliedSet[r.Version] = true
		if r.Version > maxApplied {
			maxApplied = r.Version
		}
	}

	// Pre-pass: detect out-of-order pendings.
	var ooo []peng.Migration
	for _, m := range all {
		if appliedSet[m.Version] {
			continue
		}
		if maxApplied != "" && m.Version < maxApplied {
			ooo = append(ooo, m)
		}
	}
	if len(ooo) > 0 {
		if p.outOfOrder == peng.OutOfOrderError {
			names := make([]string, len(ooo))
			for i, m := range ooo {
				names[i] = m.Version + "_" + m.Name
			}
			return nil, fmt.Errorf("peng/pg: out-of-order migration(s) rejected (current head: %s): %s — rebase them to a version > %s, or construct the Provider with pg.WithOutOfOrder(peng.OutOfOrderWarn) to apply anyway",
				maxApplied, strings.Join(names, ", "), maxApplied)
		}
		for _, m := range ooo {
			p.logger.Warn("peng/pg: applying out-of-order migration",
				"version", m.Version, "name", m.Name, "head", maxApplied)
		}
	}

	var pending []peng.Migration
	for _, m := range all {
		if !appliedSet[m.Version] {
			pending = append(pending, m)
		}
	}
	return pending, nil
}

// Down reverts the most recently applied migration: the highest version
// or, with a migration order file, the last applied one in the file.
// Migrations not in the file yet are reverted first, newest first.
func (p *Provider) Down(ctx context.Context) (*peng.Migration, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.store == nil {
		return nil, fmt.Errorf("peng/pg: no store configured")
	}

	var reverted *peng.Migration
	err := p.withConnAndLock(ctx, func(conn pgxConn) error {
		if err := p.store.EnsureTables(ctx, conn); err != nil {
			return fmt.Errorf("ensure tables: %w", err)
		}
		applied, err := p.store.ListMigrations(ctx, conn)
		if err != nil {
			return fmt.Errorf("list applied: %w", err)
		}
		if len(applied) == 0 {
			return nil
		}
		set, err := order.Load(p.cfg)
		if err != nil {
			return err
		}
		var target *peng.Migration
		if set.HasFile {
			if target, err = set.DownTarget(applied); err != nil {
				return fmt.Errorf("peng/pg: %w", err)
			}
		} else {
			last := applied[len(applied)-1]
			for i := range set.Migrations {
				if set.Migrations[i].Version == last.Version {
					target = &set.Migrations[i]
					break
				}
			}
			if target == nil {
				return fmt.Errorf("migration %s (%s) is recorded as applied but its files are missing from %s", last.Version, last.Name, p.cfg.MigrationsDir)
			}
		}

		err = p.withRetry(ctx, func() error {
			return p.revertMigration(ctx, conn, *target)
		})
		if err != nil {
			return fmt.Errorf("revert %s_%s: %w", target.Version, target.Name, err)
		}
		reverted = target
		return nil
	})
	return reverted, err
}

// Status returns the state of every migration in the migrations
// directory paired with its applied record (if any), plus drift
// flags (ChecksumChanged, OutOfOrder). Orphaned applied rows do not
// appear here — use Drift to surface them.
func (p *Provider) Status(ctx context.Context) ([]peng.MigrationStatus, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.store == nil {
		return nil, fmt.Errorf("peng/pg: no store configured")
	}

	var out []peng.MigrationStatus
	err := p.withConnAndLock(ctx, func(conn pgxConn) error {
		var err error
		out, _, _, err = p.statusInternal(ctx, conn)
		return err
	})
	return out, err
}

// Drift collects every drift condition: checksum mismatches,
// orphaned applied rows, and out-of-order pendings.
func (p *Provider) Drift(ctx context.Context) (peng.DriftReport, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.store == nil {
		return peng.DriftReport{}, fmt.Errorf("peng/pg: no store configured")
	}

	var report peng.DriftReport
	err := p.withConnAndLock(ctx, func(conn pgxConn) error {
		statuses, applied, set, err := p.statusInternal(ctx, conn)
		if err != nil {
			return err
		}
		report = buildDriftReport(statuses, applied, set)
		return nil
	})
	return report, err
}

// statusInternal is the shared core of Status and Drift. Caller must
// hold p.mu and pass a connection that already has EnsureTables run
// against it.
func (p *Provider) statusInternal(ctx context.Context, conn pgxConn) ([]peng.MigrationStatus, []peng.MigrationRecord, *order.Set, error) {
	if err := p.store.EnsureTables(ctx, conn); err != nil {
		return nil, nil, nil, fmt.Errorf("ensure tables: %w", err)
	}
	set, err := order.Load(p.cfg)
	if err != nil {
		return nil, nil, nil, err
	}
	applied, err := p.store.ListMigrations(ctx, conn)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("list applied: %w", err)
	}

	all := set.Migrations
	var late map[string]bool
	if set.HasFile {
		late = set.Late(applied)
	}
	maxApplied := ""
	appliedMap := make(map[string]peng.MigrationRecord, len(applied))
	for _, r := range applied {
		appliedMap[r.Version] = r
		if r.Version > maxApplied {
			maxApplied = r.Version
		}
	}

	out := make([]peng.MigrationStatus, len(all))
	for i, m := range all {
		s := peng.MigrationStatus{
			Migration:       m,
			CurrentChecksum: hashSQL(m.UpSQL),
		}
		if rec, ok := appliedMap[m.Version]; ok {
			s.Applied = true
			s.AppliedAt = rec.AppliedAt
			s.DurationMs = rec.DurationMs
			s.AppliedChecksum = rec.Checksum
			// Only flag drift when the applied row HAS a checksum. Rows
			// applied before checksums were tracked have empty Checksum —
			// don't flag those as drifted.
			s.ChecksumChanged = rec.Checksum != "" && rec.Checksum != s.CurrentChecksum
		} else if set.HasFile {
			s.OutOfOrder = late[m.Version]
		} else if maxApplied != "" && m.Version < maxApplied {
			s.OutOfOrder = true
		}
		s.Unordered = set.Unordered(m.Version)
		out[i] = s
	}
	return out, applied, set, nil
}

func buildDriftReport(statuses []peng.MigrationStatus, applied []peng.MigrationRecord, set *order.Set) peng.DriftReport {
	var issues []peng.DriftIssue
	diskVersions := make(map[string]bool, len(statuses))
	for _, s := range statuses {
		diskVersions[s.Migration.Version] = true
		if s.ChecksumChanged {
			issues = append(issues, peng.DriftIssue{
				Kind:    peng.DriftChecksumChanged,
				Version: s.Migration.Version,
				Name:    s.Migration.Name,
				Detail: fmt.Sprintf("applied checksum %s, current file %s",
					shortHash(s.AppliedChecksum), shortHash(s.CurrentChecksum)),
			})
		}
		if s.OutOfOrder {
			detail := "version older than current head"
			if set.HasFile {
				detail = "not applied, although a later migration in the order file is"
			}
			issues = append(issues, peng.DriftIssue{
				Kind:    peng.DriftOutOfOrder,
				Version: s.Migration.Version,
				Name:    s.Migration.Name,
				Detail:  detail,
			})
		}
	}
	for _, r := range applied {
		if !diskVersions[r.Version] {
			issues = append(issues, peng.DriftIssue{
				Kind:    peng.DriftOrphaned,
				Version: r.Version,
				Name:    r.Name,
				Detail:  "applied row has no matching .up.sql file on disk",
			})
		}
	}
	issues = append(issues, set.Mismatches()...)
	return peng.DriftReport{Issues: issues}
}

func shortHash(s string) string {
	if len(s) < 8 {
		return s
	}
	return s[:8]
}

func (p *Provider) applyMigration(ctx context.Context, conn pgxConn, m peng.Migration) error {
	if isEffectivelyEmpty(m.UpSQL) {
		return fmt.Errorf("%s is empty — add SQL or `SELECT 1;` for a deliberate no-op", m.UpPath)
	}

	tx, err := p.beginTx(ctx, conn)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback(ctx)

	start := time.Now()
	if _, err := tx.Exec(ctx, m.UpSQL); err != nil {
		return fmt.Errorf("exec up: %w", err)
	}
	dur := time.Since(start).Milliseconds()
	checksum := hashSQL(m.UpSQL)

	if err := p.store.InsertMigration(ctx, tx, m.Version, m.Name, dur, checksum); err != nil {
		return fmt.Errorf("record applied: %w", err)
	}
	return tx.Commit(ctx)
}

func (p *Provider) revertMigration(ctx context.Context, conn pgxConn, m peng.Migration) error {
	if isEffectivelyEmpty(m.DownSQL) {
		return fmt.Errorf("%s is empty — add SQL or `SELECT 1;` for a deliberate no-op", m.DownPath)
	}

	tx, err := p.beginTx(ctx, conn)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback(ctx)

	if _, err := tx.Exec(ctx, m.DownSQL); err != nil {
		return fmt.Errorf("exec down: %w", err)
	}
	if err := p.store.DeleteMigration(ctx, tx, m.Version); err != nil {
		return fmt.Errorf("remove applied row: %w", err)
	}
	return tx.Commit(ctx)
}

func isEffectivelyEmpty(sql string) bool {
	for line := range strings.SplitSeq(sql, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "--") {
			continue
		}
		return false
	}
	return true
}

// hashSQL returns the SHA-256 of s as a hex string. Stored in
// peng_migrations.checksum to detect post-apply edits.
func hashSQL(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}
