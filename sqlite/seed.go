package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/2kims/peng"
)

// ErrNoSeedRunner is returned by ApplySeed / ApplyAllSeeds when a Go
// seed is encountered but the Provider has no SeedRunner configured.
var ErrNoSeedRunner = errors.New("peng/sqlite: no SeedRunner configured for Go seeds (run `peng build` and pass sqlite.WithSeedRunner)")

// WithSeedRunner injects a SeedRunner for executing Go seeds.
func WithSeedRunner(r peng.SeedRunner) Option {
	return func(p *Provider) error {
		if r == nil {
			return fmt.Errorf("peng/sqlite: SeedRunner must not be nil")
		}
		p.seedRunner = r
		return nil
	}
}

// ApplySeed applies a single seed by name from SeedsDir. An applied
// seed is skipped unless peng.WithForce is given; a forced re-run that
// fails keeps the previous applied record.
func (p *Provider) ApplySeed(ctx context.Context, name string, opts ...peng.ApplySeedOption) (*peng.SeedRunResult, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	o := peng.ResolveApplySeedOpts(opts)
	seeds, err := peng.DiscoverSeeds(p.cfg.SeedsDir)
	if err != nil {
		return nil, err
	}
	seed, err := findSeed(seeds, name)
	if err != nil {
		return nil, err
	}

	var result peng.SeedRunResult
	err = p.withWriteLock(ctx, func(db *sql.DB) error {
		r, err := p.applyOneSeed(ctx, db, *seed, o.Force)
		if err != nil {
			return err
		}
		result = r
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &result, nil
}

// ApplyAllSeeds applies every discovered seed in version order,
// stopping at the first failure (earlier seeds stay applied).
func (p *Provider) ApplyAllSeeds(ctx context.Context, opts ...peng.ApplySeedOption) ([]peng.SeedRunResult, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	o := peng.ResolveApplySeedOpts(opts)
	seeds, err := peng.DiscoverSeeds(p.cfg.SeedsDir)
	if err != nil {
		return nil, err
	}
	results := make([]peng.SeedRunResult, 0, len(seeds))
	err = p.withWriteLock(ctx, func(db *sql.DB) error {
		for _, s := range seeds {
			r, err := p.applyOneSeed(ctx, db, s, o.Force)
			if err != nil {
				return fmt.Errorf("seed %s: %w", s.Name, err)
			}
			results = append(results, r)
		}
		return nil
	})
	return results, err
}

// SeedStatus returns the state of every discovered seed paired with
// its applied record (if any). A missing database is not created.
func (p *Provider) SeedStatus(ctx context.Context) ([]peng.SeedStatus, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	seeds, err := peng.DiscoverSeeds(p.cfg.SeedsDir)
	if err != nil {
		return nil, err
	}
	var appliedRows []peng.SeedRecord
	err = p.withReadTx(ctx, func(tx *sql.Tx) error {
		if tx == nil {
			return nil
		}
		_, has, err := bookkeepingTablesExist(ctx, tx)
		if err != nil {
			return fmt.Errorf("list applied: %w", err)
		}
		if !has {
			return nil
		}
		appliedRows, err = p.store.ListSeeds(ctx, tx)
		if err != nil {
			return fmt.Errorf("list applied: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	appliedMap := make(map[string]peng.SeedRecord, len(appliedRows))
	for _, r := range appliedRows {
		appliedMap[r.Version] = r
	}
	out := make([]peng.SeedStatus, len(seeds))
	for i, s := range seeds {
		st := peng.SeedStatus{Version: s.Version, Name: s.Name}
		if rec, ok := appliedMap[s.Version]; ok {
			st.Applied = true
			st.AppliedAt = rec.AppliedAt
			st.DurationMs = rec.DurationMs
		}
		out[i] = st
	}
	return out, nil
}

func findSeed(seeds []peng.Seed, name string) (*peng.Seed, error) {
	for i := range seeds {
		if seeds[i].Name == name {
			return &seeds[i], nil
		}
	}
	return nil, fmt.Errorf("peng/sqlite: no seed named %q in seeds dir", name)
}

// applyOneSeed runs one seed. Caller holds the file lock.
func (p *Provider) applyOneSeed(ctx context.Context, db *sql.DB, s peng.Seed, force bool) (peng.SeedRunResult, error) {
	existing, err := p.store.GetSeed(ctx, db, s.Version)
	if err != nil {
		return peng.SeedRunResult{}, fmt.Errorf("check applied: %w", err)
	}
	if existing != nil && !force {
		return peng.SeedRunResult{Version: s.Version, Name: s.Name, Applied: false}, nil
	}
	switch s.Kind {
	case peng.SeedSQL:
		return p.applySQLSeed(ctx, db, s, existing != nil)
	case peng.SeedGo:
		if p.seedRunner == nil {
			return peng.SeedRunResult{}, ErrNoSeedRunner
		}
		return p.applyGoSeed(ctx, db, s, existing != nil)
	default:
		return peng.SeedRunResult{}, fmt.Errorf("peng/sqlite: unknown seed kind %v", s.Kind)
	}
}

// applySQLSeed runs a SQL seed and records it in one transaction; on
// failure nothing changes, including a previous record of a forced
// re-run.
func (p *Provider) applySQLSeed(ctx context.Context, db *sql.DB, s peng.Seed, clearExisting bool) (peng.SeedRunResult, error) {
	raw, err := os.ReadFile(s.Path)
	if err != nil {
		return peng.SeedRunResult{}, fmt.Errorf("read seed %s: %w", s.Path, err)
	}
	body := string(raw)
	if err := validateTxSQL(s.Path, body, "seed"); err != nil {
		return peng.SeedRunResult{}, err
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		return peng.SeedRunResult{}, fmt.Errorf("acquire conn: %w", err)
	}
	defer conn.Close()

	var dur int64
	err = inTx(ctx, conn, func(tx *sql.Tx) error {
		if clearExisting {
			if err := p.store.DeleteSeed(ctx, tx, s.Version); err != nil {
				return fmt.Errorf("clear previous applied row: %w", err)
			}
		}
		start := time.Now()
		if _, err := tx.ExecContext(ctx, body); err != nil {
			return fmt.Errorf("seed body: %w", err)
		}
		dur = time.Since(start).Milliseconds()
		if err := p.store.InsertSeed(ctx, tx, s.Version, s.Name, dur); err != nil {
			return fmt.Errorf("record applied: %w", err)
		}
		return nil
	})
	if err != nil {
		return peng.SeedRunResult{}, err
	}
	return peng.SeedRunResult{Version: s.Version, Name: s.Name, Applied: true, DurationMs: dur}, nil
}

// applyGoSeed hands a Go seed to the SeedRunner, which opens its own
// connection (usually in a subprocess). peng holds the file lock but
// no SQLite transaction or lock while it runs, so the runner can
// write. The outcome is recorded afterwards in a separate
// transaction; if the runner fails, a previous record is kept. If the
// runner succeeds but recording fails, the seed re-runs next time —
// seeds must be idempotent.
func (p *Provider) applyGoSeed(ctx context.Context, db *sql.DB, s peng.Seed, clearExisting bool) (peng.SeedRunResult, error) {
	start := time.Now()
	if err := p.seedRunner.Run(ctx, s); err != nil {
		return peng.SeedRunResult{}, fmt.Errorf("seed body: %w", err)
	}
	dur := time.Since(start).Milliseconds()

	conn, err := db.Conn(ctx)
	if err != nil {
		return peng.SeedRunResult{}, fmt.Errorf("acquire conn: %w", err)
	}
	defer conn.Close()
	err = inTx(ctx, conn, func(tx *sql.Tx) error {
		if clearExisting {
			if err := p.store.DeleteSeed(ctx, tx, s.Version); err != nil {
				return fmt.Errorf("clear previous applied row: %w", err)
			}
		}
		if err := p.store.InsertSeed(ctx, tx, s.Version, s.Name, dur); err != nil {
			return fmt.Errorf("record applied: %w", err)
		}
		return nil
	})
	if err != nil {
		return peng.SeedRunResult{}, err
	}
	return peng.SeedRunResult{Version: s.Version, Name: s.Name, Applied: true, DurationMs: dur}, nil
}
