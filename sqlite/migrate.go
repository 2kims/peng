package sqlite

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"github.com/2kims/peng"
)

// Up applies every pending migration in version order, each in its own
// transaction together with its bookkeeping row. It returns the
// migrations applied before any failure. An out-of-order pending
// migration (older than the current head) is rejected before anything
// runs, unless the Provider was built with
// WithOutOfOrder(peng.OutOfOrderWarn).
func (p *Provider) Up(ctx context.Context) ([]peng.Migration, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if err := p.checkRequired(); err != nil {
		return nil, err
	}
	var applied []peng.Migration
	err := p.withWriteLock(ctx, func(db *sql.DB) error {
		all, err := peng.CollectMigrations(p.cfg.MigrationsDir)
		if err != nil {
			return err
		}
		appliedRows, err := p.store.ListMigrations(ctx, db)
		if err != nil {
			return fmt.Errorf("list applied: %w", err)
		}
		if err := p.checkGuards(all, appliedRows); err != nil {
			return err
		}
		appliedSet := make(map[string]bool, len(appliedRows))
		maxApplied := ""
		for _, r := range appliedRows {
			appliedSet[r.Version] = true
			if r.Version > maxApplied {
				maxApplied = r.Version
			}
		}

		var ooo []peng.Migration
		for _, m := range all {
			if !appliedSet[m.Version] && maxApplied != "" && m.Version < maxApplied {
				ooo = append(ooo, m)
			}
		}
		if len(ooo) > 0 {
			if p.outOfOrder == peng.OutOfOrderError {
				names := make([]string, len(ooo))
				for i, m := range ooo {
					names[i] = m.Version + "_" + m.Name
				}
				return fmt.Errorf("peng/sqlite: out-of-order migration(s) rejected (current head: %s): %s — rebase them to a version > %s, or construct the Provider with sqlite.WithOutOfOrder(peng.OutOfOrderWarn) to apply anyway",
					maxApplied, strings.Join(names, ", "), maxApplied)
			}
			for _, m := range ooo {
				p.logger.Warn("peng/sqlite: applying out-of-order migration",
					"version", m.Version, "name", m.Name, "head", maxApplied)
			}
		}

		if p.upGuards().atomic {
			var pending []peng.Migration
			for _, m := range all {
				if !appliedSet[m.Version] {
					pending = append(pending, m)
				}
			}
			if err := p.upAtomic(ctx, db, pending); err != nil {
				return err
			}
			applied = pending
			return nil
		}
		for _, m := range all {
			if appliedSet[m.Version] {
				continue
			}
			if err := p.runMigration(ctx, db, m, true); err != nil {
				return fmt.Errorf("apply %s_%s: %w", m.Version, m.Name, err)
			}
			applied = append(applied, m)
		}
		return nil
	})
	return applied, err
}

// Down reverts the most recently applied migration (by version). It
// returns nil, nil when nothing is applied.
func (p *Provider) Down(ctx context.Context) (*peng.Migration, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	var reverted *peng.Migration
	err := p.withWriteLock(ctx, func(db *sql.DB) error {
		applied, err := p.store.ListMigrations(ctx, db)
		if err != nil {
			return fmt.Errorf("list applied: %w", err)
		}
		if len(applied) == 0 {
			return nil
		}
		last := applied[len(applied)-1]

		all, err := peng.CollectMigrations(p.cfg.MigrationsDir)
		if err != nil {
			return err
		}
		var target *peng.Migration
		for i := range all {
			if all[i].Version == last.Version {
				target = &all[i]
				break
			}
		}
		if target == nil {
			return fmt.Errorf("migration %s (%s) is recorded as applied but its files are missing from %s", last.Version, last.Name, p.cfg.MigrationsDir)
		}
		if err := p.runMigration(ctx, db, *target, false); err != nil {
			return fmt.Errorf("revert %s_%s: %w", target.Version, target.Name, err)
		}
		reverted = target
		return nil
	})
	return reverted, err
}

// Status returns the state of every migration in the migrations
// directory paired with its applied record, plus drift flags. On a
// database that does not exist yet every migration is pending; the
// file is not created.
func (p *Provider) Status(ctx context.Context) ([]peng.MigrationStatus, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if err := p.checkRequired(); err != nil {
		return nil, err
	}
	out, _, err := p.statusInternal(ctx)
	return out, err
}

// Drift collects every drift condition: checksum mismatches, orphaned
// applied rows and out-of-order pendings.
func (p *Provider) Drift(ctx context.Context) (peng.DriftReport, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	statuses, applied, err := p.statusInternal(ctx)
	if err != nil {
		return peng.DriftReport{}, err
	}
	return buildDriftReport(statuses, applied), nil
}

// appliedMigrations lists peng_migrations without writing: a missing
// database or table has no rows.
func (p *Provider) appliedMigrations(ctx context.Context) ([]peng.MigrationRecord, error) {
	var applied []peng.MigrationRecord
	err := p.withReadTx(ctx, func(tx *sql.Tx) error {
		if tx == nil {
			return nil
		}
		has, _, err := bookkeepingTablesExist(ctx, tx)
		if err != nil {
			return fmt.Errorf("list applied: %w", err)
		}
		if !has {
			return nil
		}
		applied, err = p.store.ListMigrations(ctx, tx)
		if err != nil {
			return fmt.Errorf("list applied: %w", err)
		}
		return nil
	})
	return applied, err
}

// statusInternal is the shared core of Status and Drift. Caller holds
// p.mu.
func (p *Provider) statusInternal(ctx context.Context) ([]peng.MigrationStatus, []peng.MigrationRecord, error) {
	all, err := peng.CollectMigrations(p.cfg.MigrationsDir)
	if err != nil {
		return nil, nil, err
	}
	applied, err := p.appliedMigrations(ctx)
	if err != nil {
		return nil, nil, err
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
			// Rows without a checksum (recorded via a snapshot) are not
			// drift.
			s.ChecksumChanged = rec.Checksum != "" && rec.Checksum != s.CurrentChecksum
		} else if maxApplied != "" && m.Version < maxApplied {
			s.OutOfOrder = true
		}
		out[i] = s
	}
	return out, applied, nil
}

func buildDriftReport(statuses []peng.MigrationStatus, applied []peng.MigrationRecord) peng.DriftReport {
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
			issues = append(issues, peng.DriftIssue{
				Kind:    peng.DriftOutOfOrder,
				Version: s.Migration.Version,
				Name:    s.Migration.Name,
				Detail:  "version older than current head",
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
	return peng.DriftReport{Issues: issues}
}

func shortHash(s string) string {
	if len(s) < 8 {
		return s
	}
	return s[:8]
}

// runMigration applies (up) or reverts (down) m in one transaction
// with its bookkeeping change, on a connection pinned for the whole
// step. A file starting with the `-- peng:foreign_keys off` directive
// runs with foreign keys off (design decision D3): see
// withForeignKeysOff.
func (p *Provider) runMigration(ctx context.Context, db *sql.DB, m peng.Migration, up bool) error {
	body, path, verb := m.UpSQL, m.UpPath, "up"
	if !up {
		body, path, verb = m.DownSQL, m.DownPath, "down"
	}
	if isEffectivelyEmpty(body) {
		return fmt.Errorf("%s is empty — add SQL or `SELECT 1;` for a deliberate no-op", path)
	}
	if err := ValidateMigrationSQL(path, body); err != nil {
		return err
	}
	fkMode, err := foreignKeysDirectiveMode(path, body)
	if err != nil {
		return err
	}

	conn, err := db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("acquire conn: %w", err)
	}
	defer conn.Close()

	step := func(tx *sql.Tx) error {
		start := time.Now()
		if _, err := tx.ExecContext(ctx, body); err != nil {
			return fmt.Errorf("exec %s: %w", verb, err)
		}
		if up {
			dur := time.Since(start).Milliseconds()
			if err := p.store.InsertMigration(ctx, tx, m.Version, m.Name, dur, hashSQL(m.UpSQL)); err != nil {
				return fmt.Errorf("record applied: %w", err)
			}
			return nil
		}
		if err := p.store.DeleteMigration(ctx, tx, m.Version); err != nil {
			return fmt.Errorf("remove applied row: %w", err)
		}
		return nil
	}
	if fkMode != fkOn {
		return p.withForeignKeysOff(ctx, conn, path, fkMode == fkOffStrict, step)
	}
	return inTx(ctx, conn, step)
}

// inTx runs fn in a write transaction on conn and commits it if fn
// succeeds; otherwise the transaction is rolled back.
func inTx(ctx context.Context, conn *sql.Conn, fn func(tx *sql.Tx) error) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := fn(tx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	return nil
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

// hashSQL returns the SHA-256 of s as a hex string, stored in
// peng_migrations.checksum to detect post-apply edits. Same as pg.
func hashSQL(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}
