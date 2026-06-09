package pg

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/2kims/gindog"
)

// SeedKind distinguishes how a discovered seed is executed.
//
// SQL seeds are single .sql files at the top of SeedsDir; the Provider
// runs them inline in a single transaction.
//
// Go seeds are subdirectories of SeedsDir whose contents are compiled
// into a seed-runner binary by `gindog build`. Provider.ApplySeed
// delegates execution to a SeedRunner configured via WithSeedRunner —
// without one, applying a Go seed fails with a clear error.
type SeedKind int

const (
	SeedSQL SeedKind = iota
	SeedGo
)

func (k SeedKind) String() string {
	switch k {
	case SeedSQL:
		return "sql"
	case SeedGo:
		return "go"
	default:
		return "unknown"
	}
}

// Seed is one discovered seed under the Provider's SeedsDir.
type Seed struct {
	Version string
	Name    string
	Kind    SeedKind
	// Path is the absolute filesystem path. For SeedSQL it points at
	// the .sql file; for SeedGo it points at the package directory.
	Path string
}

// seedNamePattern matches both the SQL form (<version>_<name>.sql) and
// the directory form (<version>_<name>/). The version is digits — by
// convention a 14-digit timestamp — and the name must be a valid Go
// identifier so Go seeds can derive a package name from it.
var seedNamePattern = regexp.MustCompile(`^(\d+)_([a-zA-Z][a-zA-Z0-9_]*)$`)

// DiscoverSeeds returns the seeds under dir, sorted by version
// ascending. SQL seeds are top-level <version>_<name>.sql files; Go
// seeds are <version>_<name>/ subdirectories. Entries that don't match
// either shape are skipped silently. A non-existent dir returns an
// empty slice with no error so a freshly-init'd project doesn't trip.
func DiscoverSeeds(dir string) ([]Seed, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("read seeds dir %s: %w", dir, err)
	}
	var out []Seed
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() {
			m := seedNamePattern.FindStringSubmatch(name)
			if m == nil {
				continue
			}
			out = append(out, Seed{
				Version: m[1],
				Name:    m[2],
				Kind:    SeedGo,
				Path:    filepath.Join(dir, name),
			})
			continue
		}
		stem := strings.TrimSuffix(name, ".sql")
		if stem == name {
			continue
		}
		m := seedNamePattern.FindStringSubmatch(stem)
		if m == nil {
			continue
		}
		out = append(out, Seed{
			Version: m[1],
			Name:    m[2],
			Kind:    SeedSQL,
			Path:    filepath.Join(dir, name),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Version < out[j].Version })
	return out, nil
}

// SeedRunner executes a Go seed out-of-process. M3 of the v1.0.0
// refactor wires the default implementation that exec()s
// .gindog/bin/seed-runner against the Provider's DSN; until then, Go
// seeds require an injected runner via WithSeedRunner or applying them
// returns ErrNoSeedRunner.
type SeedRunner interface {
	Run(ctx context.Context, seed Seed) error
}

// ErrNoSeedRunner is returned by ApplySeed / ApplyAllSeeds when a Go
// seed is encountered but the Provider has no SeedRunner configured.
var ErrNoSeedRunner = errors.New("gindog/pg: no SeedRunner configured for Go seeds (run `gindog build` and pass pg.WithSeedRunner)")

// WithSeedRunner injects a SeedRunner for executing Go seeds.
func WithSeedRunner(r SeedRunner) Option {
	return func(p *Provider) error {
		if r == nil {
			return fmt.Errorf("gindog/pg: SeedRunner must not be nil")
		}
		p.seedRunner = r
		return nil
	}
}

// ApplySeed applies a single seed by name from SeedsDir.
func (p *Provider) ApplySeed(ctx context.Context, name string, opts ...gindog.ApplySeedOption) (*gindog.SeedRunResult, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.store == nil {
		return nil, fmt.Errorf("gindog/pg: no store configured")
	}

	o := gindog.ResolveApplySeedOpts(opts)

	seeds, err := DiscoverSeeds(p.cfg.SeedsDir)
	if err != nil {
		return nil, err
	}
	seed, err := findSeed(seeds, name)
	if err != nil {
		return nil, err
	}

	var result gindog.SeedRunResult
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
func (p *Provider) ApplyAllSeeds(ctx context.Context, opts ...gindog.ApplySeedOption) ([]gindog.SeedRunResult, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.store == nil {
		return nil, fmt.Errorf("gindog/pg: no store configured")
	}

	o := gindog.ResolveApplySeedOpts(opts)
	seeds, err := DiscoverSeeds(p.cfg.SeedsDir)
	if err != nil {
		return nil, err
	}
	results := make([]gindog.SeedRunResult, 0, len(seeds))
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
func (p *Provider) SeedStatus(ctx context.Context) ([]gindog.SeedStatus, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.store == nil {
		return nil, fmt.Errorf("gindog/pg: no store configured")
	}

	seeds, err := DiscoverSeeds(p.cfg.SeedsDir)
	if err != nil {
		return nil, err
	}
	var out []gindog.SeedStatus
	err = p.withConnAndLock(ctx, func(conn pgxConn) error {
		if err := p.store.EnsureTables(ctx, conn); err != nil {
			return fmt.Errorf("ensure tables: %w", err)
		}
		appliedRows, err := p.store.ListSeeds(ctx, conn)
		if err != nil {
			return fmt.Errorf("list applied: %w", err)
		}
		appliedMap := make(map[string]gindog.SeedRecord, len(appliedRows))
		for _, r := range appliedRows {
			appliedMap[r.Version] = r
		}
		out = make([]gindog.SeedStatus, len(seeds))
		for i, s := range seeds {
			st := gindog.SeedStatus{Version: s.Version, Name: s.Name}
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
	return nil, fmt.Errorf("gindog/pg: no seed named %q in seeds dir", name)
}

// applyOneSeed runs seed inside conn. SQL seeds execute inline in a
// single tx; Go seeds are dispatched to the configured SeedRunner
// (which manages its own connection and tx — gindog records the
// outcome in a separate tx on this connection after the runner
// returns successfully).
func (p *Provider) applyOneSeed(ctx context.Context, conn pgxConn, s Seed, force bool) (gindog.SeedRunResult, error) {
	existing, err := p.store.GetSeed(ctx, conn, s.Version)
	if err != nil {
		return gindog.SeedRunResult{}, fmt.Errorf("check applied: %w", err)
	}
	if existing != nil && !force {
		return gindog.SeedRunResult{Version: s.Version, Name: s.Name, Applied: false}, nil
	}

	switch s.Kind {
	case SeedSQL:
		return p.applySQLSeed(ctx, conn, s, existing != nil)
	case SeedGo:
		if p.seedRunner == nil {
			return gindog.SeedRunResult{}, ErrNoSeedRunner
		}
		return p.applyGoSeed(ctx, conn, s, existing != nil)
	default:
		return gindog.SeedRunResult{}, fmt.Errorf("gindog/pg: unknown seed kind %v", s.Kind)
	}
}

func (p *Provider) applySQLSeed(ctx context.Context, conn pgxConn, s Seed, clearExisting bool) (gindog.SeedRunResult, error) {
	body, err := os.ReadFile(s.Path)
	if err != nil {
		return gindog.SeedRunResult{}, fmt.Errorf("read seed %s: %w", s.Path, err)
	}
	tx, err := p.beginTx(ctx, conn)
	if err != nil {
		return gindog.SeedRunResult{}, fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback(ctx)

	if clearExisting {
		if err := p.store.DeleteSeed(ctx, tx, s.Version); err != nil {
			return gindog.SeedRunResult{}, fmt.Errorf("clear previous applied row: %w", err)
		}
	}

	start := time.Now()
	if _, err := tx.Exec(ctx, string(body)); err != nil {
		return gindog.SeedRunResult{}, fmt.Errorf("seed body: %w", err)
	}
	dur := time.Since(start).Milliseconds()

	if err := p.store.InsertSeed(ctx, tx, s.Version, s.Name, dur); err != nil {
		return gindog.SeedRunResult{}, fmt.Errorf("record applied: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return gindog.SeedRunResult{}, fmt.Errorf("commit: %w", err)
	}
	return gindog.SeedRunResult{Version: s.Version, Name: s.Name, Applied: true, DurationMs: dur}, nil
}

func (p *Provider) applyGoSeed(ctx context.Context, conn pgxConn, s Seed, clearExisting bool) (gindog.SeedRunResult, error) {
	// The runner owns its own DB connection and tx; gindog cannot
	// share an open tx across an OS process boundary. We record the
	// outcome in a separate tx on conn after the runner returns
	// successfully. If the runner succeeds but recording fails, the
	// seed re-runs next time — seeds must be idempotent.
	start := time.Now()
	if err := p.seedRunner.Run(ctx, s); err != nil {
		return gindog.SeedRunResult{}, fmt.Errorf("seed body: %w", err)
	}
	dur := time.Since(start).Milliseconds()

	tx, err := p.beginTx(ctx, conn)
	if err != nil {
		return gindog.SeedRunResult{}, fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback(ctx)

	if clearExisting {
		if err := p.store.DeleteSeed(ctx, tx, s.Version); err != nil {
			return gindog.SeedRunResult{}, fmt.Errorf("clear previous applied row: %w", err)
		}
	}
	if err := p.store.InsertSeed(ctx, tx, s.Version, s.Name, dur); err != nil {
		return gindog.SeedRunResult{}, fmt.Errorf("record applied: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return gindog.SeedRunResult{}, fmt.Errorf("commit: %w", err)
	}
	return gindog.SeedRunResult{Version: s.Version, Name: s.Name, Applied: true, DurationMs: dur}, nil
}
