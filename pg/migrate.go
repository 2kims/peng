package pg

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"github.com/2kims/gindog"
)

// Up applies every pending migration in version order. When an
// out-of-order pending is detected (version older than the current
// head), behavior depends on the Provider's OutOfOrderPolicy:
// OutOfOrderError (default) returns an error before applying any
// pendings; OutOfOrderWarn logs a warning and applies anyway.
func (p *Provider) Up(ctx context.Context) ([]gindog.Migration, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.store == nil {
		return nil, fmt.Errorf("gindog/pg: no store configured")
	}

	var applied []gindog.Migration
	err := p.withConnAndLock(ctx, func(conn pgxConn) error {
		if err := p.store.EnsureTables(ctx, conn); err != nil {
			return fmt.Errorf("ensure tables: %w", err)
		}
		all, err := gindog.CollectMigrations(p.cfg.MigrationsDir)
		if err != nil {
			return err
		}
		appliedRows, err := p.store.ListMigrations(ctx, conn)
		if err != nil {
			return fmt.Errorf("list applied: %w", err)
		}
		appliedSet := make(map[string]bool, len(appliedRows))
		maxApplied := ""
		for _, r := range appliedRows {
			appliedSet[r.Version] = true
			if r.Version > maxApplied {
				maxApplied = r.Version
			}
		}

		// Pre-pass: detect out-of-order pendings.
		var ooo []gindog.Migration
		for _, m := range all {
			if appliedSet[m.Version] {
				continue
			}
			if maxApplied != "" && m.Version < maxApplied {
				ooo = append(ooo, m)
			}
		}
		if len(ooo) > 0 {
			if p.outOfOrder == gindog.OutOfOrderError {
				names := make([]string, len(ooo))
				for i, m := range ooo {
					names[i] = m.Version + "_" + m.Name
				}
				return fmt.Errorf("gindog/pg: out-of-order migration(s) rejected (current head: %s): %s — rebase them to a version > %s, or construct the Provider with pg.WithOutOfOrder(gindog.OutOfOrderWarn) to apply anyway",
					maxApplied, strings.Join(names, ", "), maxApplied)
			}
			for _, m := range ooo {
				p.logger.Warn("gindog/pg: applying out-of-order migration",
					"version", m.Version, "name", m.Name, "head", maxApplied)
			}
		}

		for _, m := range all {
			if appliedSet[m.Version] {
				continue
			}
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

// Down reverts the most recently applied migration (by version).
func (p *Provider) Down(ctx context.Context) (*gindog.Migration, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.store == nil {
		return nil, fmt.Errorf("gindog/pg: no store configured")
	}

	var reverted *gindog.Migration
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
		last := applied[len(applied)-1]

		all, err := gindog.CollectMigrations(p.cfg.MigrationsDir)
		if err != nil {
			return err
		}
		var target *gindog.Migration
		for i := range all {
			if all[i].Version == last.Version {
				target = &all[i]
				break
			}
		}
		if target == nil {
			return fmt.Errorf("migration %s (%s) is recorded as applied but its files are missing from %s", last.Version, last.Name, p.cfg.MigrationsDir)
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
func (p *Provider) Status(ctx context.Context) ([]gindog.MigrationStatus, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.store == nil {
		return nil, fmt.Errorf("gindog/pg: no store configured")
	}

	var out []gindog.MigrationStatus
	err := p.withConnAndLock(ctx, func(conn pgxConn) error {
		var err error
		out, _, err = p.statusInternal(ctx, conn)
		return err
	})
	return out, err
}

// Drift collects every drift condition: checksum mismatches,
// orphaned applied rows, and out-of-order pendings.
func (p *Provider) Drift(ctx context.Context) (gindog.DriftReport, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.store == nil {
		return gindog.DriftReport{}, fmt.Errorf("gindog/pg: no store configured")
	}

	var report gindog.DriftReport
	err := p.withConnAndLock(ctx, func(conn pgxConn) error {
		statuses, applied, err := p.statusInternal(ctx, conn)
		if err != nil {
			return err
		}
		report = buildDriftReport(statuses, applied)
		return nil
	})
	return report, err
}

// statusInternal is the shared core of Status and Drift. Caller must
// hold p.mu and pass a connection that already has EnsureTables run
// against it.
func (p *Provider) statusInternal(ctx context.Context, conn pgxConn) ([]gindog.MigrationStatus, []gindog.MigrationRecord, error) {
	if err := p.store.EnsureTables(ctx, conn); err != nil {
		return nil, nil, fmt.Errorf("ensure tables: %w", err)
	}
	all, err := gindog.CollectMigrations(p.cfg.MigrationsDir)
	if err != nil {
		return nil, nil, err
	}
	applied, err := p.store.ListMigrations(ctx, conn)
	if err != nil {
		return nil, nil, fmt.Errorf("list applied: %w", err)
	}

	maxApplied := ""
	appliedMap := make(map[string]gindog.MigrationRecord, len(applied))
	for _, r := range applied {
		appliedMap[r.Version] = r
		if r.Version > maxApplied {
			maxApplied = r.Version
		}
	}

	out := make([]gindog.MigrationStatus, len(all))
	for i, m := range all {
		s := gindog.MigrationStatus{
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
		} else if maxApplied != "" && m.Version < maxApplied {
			s.OutOfOrder = true
		}
		out[i] = s
	}
	return out, applied, nil
}

func buildDriftReport(statuses []gindog.MigrationStatus, applied []gindog.MigrationRecord) gindog.DriftReport {
	var issues []gindog.DriftIssue
	diskVersions := make(map[string]bool, len(statuses))
	for _, s := range statuses {
		diskVersions[s.Migration.Version] = true
		if s.ChecksumChanged {
			issues = append(issues, gindog.DriftIssue{
				Kind:    gindog.DriftChecksumChanged,
				Version: s.Migration.Version,
				Name:    s.Migration.Name,
				Detail: fmt.Sprintf("applied checksum %s, current file %s",
					shortHash(s.AppliedChecksum), shortHash(s.CurrentChecksum)),
			})
		}
		if s.OutOfOrder {
			issues = append(issues, gindog.DriftIssue{
				Kind:    gindog.DriftOutOfOrder,
				Version: s.Migration.Version,
				Name:    s.Migration.Name,
				Detail:  "version older than current head",
			})
		}
	}
	for _, r := range applied {
		if !diskVersions[r.Version] {
			issues = append(issues, gindog.DriftIssue{
				Kind:    gindog.DriftOrphaned,
				Version: r.Version,
				Name:    r.Name,
				Detail:  "applied row has no matching .up.sql file on disk",
			})
		}
	}
	return gindog.DriftReport{Issues: issues}
}

func shortHash(s string) string {
	if len(s) < 8 {
		return s
	}
	return s[:8]
}

func (p *Provider) applyMigration(ctx context.Context, conn pgxConn, m gindog.Migration) error {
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

func (p *Provider) revertMigration(ctx context.Context, conn pgxConn, m gindog.Migration) error {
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
// gindog_migrations.checksum to detect post-apply edits.
func hashSQL(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}
