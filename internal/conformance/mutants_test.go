//go:build integration

package conformance

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/2kims/peng"
	pgstore "github.com/2kims/peng/internal/queries/postgres"
	"github.com/2kims/peng/pg"
)

// mutant is the Postgres dialect with one deliberate bug. The suite
// is only worth something if every mutant makes at least one case
// fail.
type mutant struct {
	name  string
	build func(s *pgServer) Dialect
	// mustCatch, if set, is the case that has to catch this mutant;
	// failures elsewhere do not count. It is the case written for this
	// bug, so the test proves that case bites.
	mustCatch string
	// retries is how many times in total mustCatch may run until it
	// fails, for bugs that only show up in a race.
	retries int
}

func mutants() []mutant {
	return []mutant{
		{
			name: "store_drops_insert_migration",
			build: func(s *pgServer) Dialect {
				return s.dialect(pg.WithStore(dropInsertMigration{pgstore.NewStore()}))
			},
		},
		{
			name: "store_list_migrations_returns_nothing",
			build: func(s *pgServer) Dialect {
				return s.dialect(pg.WithStore(emptyListMigrations{pgstore.NewStore()}))
			},
		},
		{
			name: "store_drops_insert_seed",
			build: func(s *pgServer) Dialect {
				return s.dialect(pg.WithStore(dropInsertSeed{pgstore.NewStore()}))
			},
		},
		{
			name:      "without_locker",
			build:     func(s *pgServer) Dialect { return s.dialect(pg.WithoutLocker()) },
			mustCatch: concurrentUpCase,
			retries:   5,
		},
		{
			name: "up_commits_sql_and_bookkeeping_separately",
			build: func(s *pgServer) Dialect {
				return wrapProvider(s.dialect(), func(p Provider) Provider { return twoTxUp{p, p.(*pg.Provider)} })
			},
			mustCatch: migrationAtomicityCase,
		},
		{
			name: "seed_commits_sql_and_bookkeeping_separately",
			build: func(s *pgServer) Dialect {
				return wrapProvider(s.dialect(), func(p Provider) Provider { return twoTxSeed{p, p.(*pg.Provider)} })
			},
			mustCatch: seedAtomicityCase,
		},
		{
			name: "up_swallows_errors",
			build: func(s *pgServer) Dialect {
				return wrapProvider(s.dialect(), func(p Provider) Provider { return upSwallowsErrors{p} })
			},
		},
		{
			name: "run_sql_drops_last_row",
			build: func(s *pgServer) Dialect {
				return wrapProvider(s.dialect(), func(p Provider) Provider { return runSQLDropsLastRow{p} })
			},
		},
	}
}

// TestMutants_EveryMutantIsCaught runs the whole case list against
// each mutant with a recording reporter. A mutant's subtest passes only
// if a case failed against it: its mustCatch case when it has one, any
// case otherwise.
func TestMutants_EveryMutantIsCaught(t *testing.T) {
	srv := startPGServer(t)
	cases := allCases()
	byName := map[string]caseDef{}
	for _, c := range cases {
		byName[c.name] = c
	}

	for _, m := range mutants() {
		t.Run(m.name, func(t *testing.T) {
			if m.mustCatch != "" {
				if _, ok := byName[m.mustCatch]; !ok {
					t.Fatalf("mustCatch case %q does not exist", m.mustCatch)
				}
			}
			d := m.build(srv)
			caught := map[string]bool{}
			var caughtBy []string
			for _, c := range cases {
				if fails := runRecorded(t, d, c); len(fails) > 0 {
					caught[c.name] = true
					caughtBy = append(caughtBy, c.name)
					t.Logf("caught by %s: %s", c.name, fails[0])
				}
			}
			// The run above is attempt 1 of the mustCatch case.
			for attempt := 2; m.mustCatch != "" && !caught[m.mustCatch] && attempt <= m.retries; attempt++ {
				if fails := runRecorded(t, d, byName[m.mustCatch]); len(fails) > 0 {
					caught[m.mustCatch] = true
					caughtBy = append(caughtBy, m.mustCatch)
					t.Logf("caught by %s on attempt %d: %s", m.mustCatch, attempt, fails[0])
				}
			}
			switch {
			case m.mustCatch != "" && !caught[m.mustCatch]:
				t.Errorf("mutant %s survived %s (attempts: %d); other cases that failed: %v",
					m.name, m.mustCatch, max(m.retries, 1), caughtBy)
			case len(caughtBy) == 0:
				t.Errorf("mutant %s survived: all %d cases passed against it", m.name, len(cases))
			default:
				t.Logf("mutant %s caught by %d case(s): %s", m.name, len(caughtBy), strings.Join(caughtBy, ", "))
			}
		})
	}
}

// ── Store mutants ─────────────────────────────────────────────────

// dropInsertMigration never records an applied migration.
type dropInsertMigration struct{ pg.Store }

func (dropInsertMigration) InsertMigration(context.Context, pg.DBTX, string, string, int64, string) error {
	return nil
}

// emptyListMigrations reports that nothing has ever been applied.
type emptyListMigrations struct{ pg.Store }

func (emptyListMigrations) ListMigrations(context.Context, pg.DBTX) ([]peng.MigrationRecord, error) {
	return nil, nil
}

// dropInsertSeed never records an applied seed.
type dropInsertSeed struct{ pg.Store }

func (dropInsertSeed) InsertSeed(context.Context, pg.DBTX, string, string, int64) error {
	return nil
}

// ── Provider mutants ─────────────────────────────────────────────

// wrapProvider returns d with every opened Provider passed through wrap.
func wrapProvider(d Dialect, wrap func(Provider) Provider) Dialect {
	open := d.Open
	d.Open = func(tb testing.TB, dsn string, cfg peng.Config, runner peng.SeedRunner) Provider {
		return wrap(open(tb, dsn, cfg, runner))
	}
	return d
}

// upSwallowsErrors reports success whatever Up did.
type upSwallowsErrors struct{ Provider }

func (p upSwallowsErrors) Up(ctx context.Context) ([]peng.Migration, error) {
	applied, _ := p.Provider.Up(ctx)
	return applied, nil
}

// runSQLDropsLastRow silently loses the last result row.
type runSQLDropsLastRow struct{ Provider }

func (p runSQLDropsLastRow) RunSQL(ctx context.Context, sql string, rowLimit int) (*peng.SQLResult, error) {
	res, err := p.Provider.RunSQL(ctx, sql, rowLimit)
	if err == nil && res != nil && len(res.Rows) > 0 {
		res.Rows = res.Rows[:len(res.Rows)-1]
	}
	return res, err
}

// twoTxUp applies each pending migration's SQL in one transaction and
// records it in another, so a failure to record leaves the SQL
// committed: the non-atomic Provider the atomicity case is for.
type twoTxUp struct {
	Provider
	pg *pg.Provider
}

func (m twoTxUp) Up(ctx context.Context) ([]peng.Migration, error) {
	st, err := m.Status(ctx) // also creates the bookkeeping tables
	if err != nil {
		return nil, err
	}
	for _, s := range st {
		if !s.Applied && s.OutOfOrder {
			return nil, fmt.Errorf("out-of-order migration %s", s.Migration.Version)
		}
	}
	var applied []peng.Migration
	for _, s := range st {
		if s.Applied {
			continue
		}
		mig := s.Migration
		// A multi-statement simple query is its own implicit
		// transaction: the SQL commits here, before the bookkeeping.
		if _, err := m.pg.Pool().Exec(ctx, mig.UpSQL); err != nil {
			return applied, fmt.Errorf("apply %s: %w", mig.Version, err)
		}
		if err := m.pg.Store().InsertMigration(ctx, m.pg.Pool(), mig.Version, mig.Name, 0, sha256Hex(mig.UpSQL)); err != nil {
			return applied, fmt.Errorf("record %s: %w", mig.Version, err)
		}
		applied = append(applied, mig)
	}
	return applied, nil
}

// twoTxSeed runs a SQL seed's body in one transaction and records it
// in another (Go seeds go to the real Provider).
type twoTxSeed struct {
	Provider
	pg *pg.Provider
}

func (m twoTxSeed) ApplySeed(ctx context.Context, name string, opts ...peng.ApplySeedOption) (*peng.SeedRunResult, error) {
	seeds, err := peng.DiscoverSeeds(m.pg.Config().SeedsDir)
	if err != nil {
		return nil, err
	}
	var seed *peng.Seed
	for i := range seeds {
		if seeds[i].Name == name {
			seed = &seeds[i]
		}
	}
	if seed == nil || seed.Kind != peng.SeedSQL {
		return m.Provider.ApplySeed(ctx, name, opts...)
	}
	if _, err := m.SeedStatus(ctx); err != nil { // creates the bookkeeping tables
		return nil, err
	}
	pool, store := m.pg.Pool(), m.pg.Store()
	existing, err := store.GetSeed(ctx, pool, seed.Version)
	if err != nil {
		return nil, err
	}
	if existing != nil && !peng.ResolveApplySeedOpts(opts).Force {
		return &peng.SeedRunResult{Version: seed.Version, Name: seed.Name}, nil
	}
	body, err := os.ReadFile(seed.Path)
	if err != nil {
		return nil, err
	}
	if _, err := pool.Exec(ctx, string(body)); err != nil {
		return nil, fmt.Errorf("seed body: %w", err)
	}
	if existing != nil {
		if err := store.DeleteSeed(ctx, pool, seed.Version); err != nil {
			return nil, err
		}
	}
	if err := store.InsertSeed(ctx, pool, seed.Version, seed.Name, 0); err != nil {
		return nil, fmt.Errorf("record seed: %w", err)
	}
	return &peng.SeedRunResult{Version: seed.Version, Name: seed.Name, Applied: true}, nil
}

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}
