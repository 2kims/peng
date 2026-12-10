package pg

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/2kims/peng"
)

// The seed types are dialect-independent and live in the root peng
// package; these aliases keep existing pg callers compiling.
type (
	// Seed is one discovered seed. See [peng.Seed].
	Seed = peng.Seed
	// SeedKind distinguishes SQL seeds from Go seeds. See [peng.SeedKind].
	SeedKind = peng.SeedKind
	// SeedRunner executes a Go seed out of process. See [peng.SeedRunner].
	SeedRunner = peng.SeedRunner
)

// Seed kinds. See [peng.SeedSQL] and [peng.SeedGo].
const (
	SeedSQL = peng.SeedSQL
	SeedGo  = peng.SeedGo
)

// DiscoverSeeds returns the seeds under dir. See [peng.DiscoverSeeds].
func DiscoverSeeds(dir string) ([]Seed, error) { return peng.DiscoverSeeds(dir) }

// ErrNoSeedRunner is returned by ApplySeed / ApplyAllSeeds when a Go
// seed is encountered but the Provider has no SeedRunner configured.
var ErrNoSeedRunner = errors.New("peng/pg: no SeedRunner configured for Go seeds (run `peng build` and pass pg.WithSeedRunner)")

// WithSeedRunner injects a SeedRunner for executing Go seeds.
func WithSeedRunner(r SeedRunner) Option {
	return func(p *Provider) error {
		if r == nil {
			return fmt.Errorf("peng/pg: SeedRunner must not be nil")
		}
		p.seedRunner = r
		return nil
	}
}

// ApplySeed applies a single seed by name from SeedsDir.
func (p *Provider) ApplySeed(ctx context.Context, name string, opts ...peng.ApplySeedOption) (*peng.SeedRunResult, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.store == nil {
		return nil, fmt.Errorf("peng/pg: no store configured")
	}

	o := peng.ResolveApplySeedOpts(opts)

	seeds, err := DiscoverSeeds(p.cfg.SeedsDir)
	if err != nil {
		return nil, err
	}
	seed, err := findSeed(seeds, name)
	if err != nil {
		return nil, err
	}

	var result peng.SeedRunResult
	err = p.withConnAndLock(ctx, func(conn pgxConn) error {
		if err := p.store.EnsureTables(ctx, conn); err != nil {
			return fmt.Errorf("ensure tables: %w", err)
		}
		r, err := p.applyOneSeed(ctx, conn, *seed, o.Force)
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
// stopping at the first failure (the failing seed is left unrecorded;
// earlier successful seeds remain applied, mirroring migration
// semantics).
func (p *Provider) ApplyAllSeeds(ctx context.Context, opts ...peng.ApplySeedOption) ([]peng.SeedRunResult, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.store == nil {
		return nil, fmt.Errorf("peng/pg: no store configured")
	}

	o := peng.ResolveApplySeedOpts(opts)
	seeds, err := DiscoverSeeds(p.cfg.SeedsDir)
	if err != nil {
		return nil, err
	}
	results := make([]peng.SeedRunResult, 0, len(seeds))
	err = p.withConnAndLock(ctx, func(conn pgxConn) error {
		if err := p.store.EnsureTables(ctx, conn); err != nil {
			return fmt.Errorf("ensure tables: %w", err)
		}
		for _, s := range seeds {
			r, err := p.applyOneSeed(ctx, conn, s, o.Force)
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
// its applied record (if any).
func (p *Provider) SeedStatus(ctx context.Context) ([]peng.SeedStatus, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.store == nil {
		return nil, fmt.Errorf("peng/pg: no store configured")
	}

	seeds, err := DiscoverSeeds(p.cfg.SeedsDir)
	if err != nil {
		return nil, err
	}
	var out []peng.SeedStatus
	err = p.withConnAndLock(ctx, func(conn pgxConn) error {
		if err := p.store.EnsureTables(ctx, conn); err != nil {
			return fmt.Errorf("ensure tables: %w", err)
		}
		appliedRows, err := p.store.ListSeeds(ctx, conn)
		if err != nil {
			return fmt.Errorf("list applied: %w", err)
		}
		appliedMap := make(map[string]peng.SeedRecord, len(appliedRows))
		for _, r := range appliedRows {
			appliedMap[r.Version] = r
		}
		out = make([]peng.SeedStatus, len(seeds))
		for i, s := range seeds {
			st := peng.SeedStatus{Version: s.Version, Name: s.Name}
			if rec, ok := appliedMap[s.Version]; ok {
				st.Applied = true
				st.AppliedAt = rec.AppliedAt
				st.DurationMs = rec.DurationMs
			}
			out[i] = st
		}
		return nil
	})
	return out, err
}

// findSeed returns the first seed whose Name matches.
func findSeed(seeds []Seed, name string) (*Seed, error) {
	for i := range seeds {
		if seeds[i].Name == name {
			return &seeds[i], nil
		}
	}
	return nil, fmt.Errorf("peng/pg: no seed named %q in seeds dir", name)
}

// applyOneSeed runs seed inside conn. SQL seeds execute inline in a
// single tx; Go seeds are dispatched to the configured SeedRunner
// (which manages its own connection and tx — peng records the
// outcome in a separate tx on this connection after the runner
// returns successfully).
func (p *Provider) applyOneSeed(ctx context.Context, conn pgxConn, s Seed, force bool) (peng.SeedRunResult, error) {
	existing, err := p.store.GetSeed(ctx, conn, s.Version)
	if err != nil {
		return peng.SeedRunResult{}, fmt.Errorf("check applied: %w", err)
	}
	if existing != nil && !force {
		return peng.SeedRunResult{Version: s.Version, Name: s.Name, Applied: false}, nil
	}

	switch s.Kind {
	case SeedSQL:
		return p.applySQLSeed(ctx, conn, s, existing != nil)
	case SeedGo:
		if p.seedRunner == nil {
			return peng.SeedRunResult{}, ErrNoSeedRunner
		}
		return p.applyGoSeed(ctx, conn, s, existing != nil)
	default:
		return peng.SeedRunResult{}, fmt.Errorf("peng/pg: unknown seed kind %v", s.Kind)
	}
}

func (p *Provider) applySQLSeed(ctx context.Context, conn pgxConn, s Seed, clearExisting bool) (peng.SeedRunResult, error) {
	body, err := os.ReadFile(s.Path)
	if err != nil {
		return peng.SeedRunResult{}, fmt.Errorf("read seed %s: %w", s.Path, err)
	}
	tx, err := p.beginTx(ctx, conn)
	if err != nil {
		return peng.SeedRunResult{}, fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback(ctx)

	if clearExisting {
		if err := p.store.DeleteSeed(ctx, tx, s.Version); err != nil {
			return peng.SeedRunResult{}, fmt.Errorf("clear previous applied row: %w", err)
		}
	}

	start := time.Now()
	if _, err := tx.Exec(ctx, string(body)); err != nil {
		return peng.SeedRunResult{}, fmt.Errorf("seed body: %w", err)
	}
	dur := time.Since(start).Milliseconds()

	if err := p.store.InsertSeed(ctx, tx, s.Version, s.Name, dur); err != nil {
		return peng.SeedRunResult{}, fmt.Errorf("record applied: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return peng.SeedRunResult{}, fmt.Errorf("commit: %w", err)
	}
	return peng.SeedRunResult{Version: s.Version, Name: s.Name, Applied: true, DurationMs: dur}, nil
}

func (p *Provider) applyGoSeed(ctx context.Context, conn pgxConn, s Seed, clearExisting bool) (peng.SeedRunResult, error) {
	// The runner owns its own DB connection and tx; peng cannot
	// share an open tx across an OS process boundary. We record the
	// outcome in a separate tx on conn after the runner returns
	// successfully. If the runner succeeds but recording fails, the
	// seed re-runs next time — seeds must be idempotent.
	start := time.Now()
	if err := p.seedRunner.Run(ctx, s); err != nil {
		return peng.SeedRunResult{}, fmt.Errorf("seed body: %w", err)
	}
	dur := time.Since(start).Milliseconds()

	tx, err := p.beginTx(ctx, conn)
	if err != nil {
		return peng.SeedRunResult{}, fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback(ctx)

	if clearExisting {
		if err := p.store.DeleteSeed(ctx, tx, s.Version); err != nil {
			return peng.SeedRunResult{}, fmt.Errorf("clear previous applied row: %w", err)
		}
	}
	if err := p.store.InsertSeed(ctx, tx, s.Version, s.Name, dur); err != nil {
		return peng.SeedRunResult{}, fmt.Errorf("record applied: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return peng.SeedRunResult{}, fmt.Errorf("commit: %w", err)
	}
	return peng.SeedRunResult{Version: s.Version, Name: s.Name, Applied: true, DurationMs: dur}, nil
}
