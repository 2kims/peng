//go:build integration

package conformance

import (
	"context"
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
	// retryCase, if set, is re-run up to retries times in total until
	// it fails, for bugs that only show up in a race.
	retryCase string
	retries   int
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
			retryCase: concurrentUpCase,
			retries:   5,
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
// each mutant with a recording reporter, and passes a mutant's subtest
// only if at least one case failed.
func TestMutants_EveryMutantIsCaught(t *testing.T) {
	srv := startPGServer(t)
	cases := allCases()
	byName := map[string]caseDef{}
	for _, c := range cases {
		byName[c.name] = c
	}

	for _, m := range mutants() {
		t.Run(m.name, func(t *testing.T) {
			d := m.build(srv)
			var caughtBy []string
			for _, c := range cases {
				if fails := runRecorded(t, d, c); len(fails) > 0 {
					caughtBy = append(caughtBy, c.name)
					t.Logf("caught by %s: %s", c.name, fails[0])
				}
			}
			if m.retryCase != "" && len(caughtBy) == 0 {
				c, ok := byName[m.retryCase]
				if !ok {
					t.Fatalf("retry case %q does not exist", m.retryCase)
				}
				// The first run above counts as attempt 1.
				for attempt := 2; attempt <= m.retries && len(caughtBy) == 0; attempt++ {
					if fails := runRecorded(t, d, c); len(fails) > 0 {
						caughtBy = append(caughtBy, c.name)
						t.Logf("caught by %s on attempt %d: %s", c.name, attempt, fails[0])
					}
				}
			}
			if len(caughtBy) == 0 {
				t.Errorf("mutant %s survived: all %d cases passed against it", m.name, len(cases))
				return
			}
			t.Logf("mutant %s caught by %d case(s): %s", m.name, len(caughtBy), strings.Join(caughtBy, ", "))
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
