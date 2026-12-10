//go:build integration

package conformance

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/2kims/peng"
	"github.com/2kims/peng/internal/integtest"
	"github.com/2kims/peng/pg"
)

// TestConformance runs the conformance suite against Postgres, the
// reference dialect: every case must pass here.
func TestConformance(t *testing.T) {
	pgDialect := startPGServer(t).dialect()
	Run(t, pgDialect)
}

// pgServer is one Postgres container shared by many cases; each case
// gets its own database on it.
type pgServer struct {
	admin *pgxpool.Pool
	base  url.URL
	seq   atomic.Int64

	mu    sync.Mutex
	pools map[string]*pgxpool.Pool // helper pools for Exec/QueryInt/TableExists, by DSN
}

func startPGServer(t *testing.T) *pgServer {
	t.Helper()
	admin := integtest.StartPostgres(t)
	tctx, cancel := helperCtx()
	defer cancel()

	// The container is disposable: trade durability for speed, since
	// the suite creates and drops a database per case.
	for _, stmt := range []string{
		"ALTER SYSTEM SET fsync = off",
		"ALTER SYSTEM SET synchronous_commit = off",
		"ALTER SYSTEM SET full_page_writes = off",
		"SELECT pg_reload_conf()",
	} {
		if _, err := admin.Exec(tctx, stmt); err != nil {
			t.Fatalf("tune postgres (%s): %v", stmt, err)
		}
	}

	cc := admin.Config().ConnConfig
	return &pgServer{
		admin: admin,
		base: url.URL{
			Scheme:   "postgres",
			User:     url.UserPassword(cc.User, cc.Password),
			Host:     net.JoinHostPort(cc.Host, strconv.Itoa(int(cc.Port))),
			RawQuery: "sslmode=disable",
		},
		pools: map[string]*pgxpool.Pool{},
	}
}

// dialect returns the Postgres Dialect. opts are added to every
// pg.Provider it opens (the mutant test uses them to inject bugs).
func (s *pgServer) dialect(opts ...pg.Option) Dialect {
	return Dialect{
		Name:        peng.DialectPostgres,
		NewDatabase: s.newDatabase,
		Open: func(tb testing.TB, dsn string, cfg peng.Config, runner peng.SeedRunner) Provider {
			tb.Helper()
			pool, err := pgxpool.New(context.Background(), dsn)
			if err != nil {
				tb.Fatalf("open pool: %v", err)
			}
			all := append([]pg.Option(nil), opts...)
			if runner != nil {
				all = append(all, pg.WithSeedRunner(runner))
			}
			p, err := pg.NewProvider(cfg, pool, all...)
			if err != nil {
				pool.Close()
				tb.Fatalf("pg.NewProvider: %v", err)
			}
			tb.Cleanup(func() { closeWithin(tb, "provider pool", p.Close) })
			return p
		},
		Exec: func(tb testing.TB, dsn, sql string) {
			tb.Helper()
			ctx, cancel := helperCtx()
			defer cancel()
			if _, err := s.pool(tb, dsn).Exec(ctx, sql); err != nil {
				tb.Fatalf("exec %q: %v", sql, err)
			}
		},
		QueryInt: func(tb testing.TB, dsn, sql string) int64 {
			tb.Helper()
			ctx, cancel := helperCtx()
			defer cancel()
			var n int64
			if err := s.pool(tb, dsn).QueryRow(ctx, sql).Scan(&n); err != nil {
				tb.Fatalf("query %q: %v", sql, err)
			}
			return n
		},
		TableExists: func(tb testing.TB, dsn, table string) bool {
			tb.Helper()
			ctx, cancel := helperCtx()
			defer cancel()
			var ok bool
			err := s.pool(tb, dsn).QueryRow(ctx,
				"SELECT EXISTS (SELECT 1 FROM pg_tables WHERE schemaname = 'public' AND tablename = $1)", table).Scan(&ok)
			if err != nil {
				tb.Fatalf("table exists %q: %v", table, err)
			}
			return ok
		},
	}
}

// newDatabase creates an empty database and drops it when tb ends.
func (s *pgServer) newDatabase(tb testing.TB) string {
	tb.Helper()
	ctx, cancel := helperCtx()
	defer cancel()
	name := fmt.Sprintf("conformance_%d", s.seq.Add(1))
	if _, err := s.admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		tb.Fatalf("create database %s: %v", name, err)
	}
	u := s.base
	u.Path = "/" + name
	dsn := u.String()
	tb.Cleanup(func() {
		s.mu.Lock()
		p, ok := s.pools[dsn]
		delete(s.pools, dsn)
		s.mu.Unlock()
		if ok {
			closeWithin(tb, "helper pool", p.Close)
		}
		ctx, cancel := helperCtx()
		defer cancel()
		// FORCE drops connections a broken Provider may have leaked.
		if _, err := s.admin.Exec(ctx, "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)"); err != nil {
			tb.Errorf("drop database %s: %v", name, err)
		}
	})
	return dsn
}

// pool returns the helper pool for dsn, opening it on first use.
func (s *pgServer) pool(tb testing.TB, dsn string) *pgxpool.Pool {
	tb.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if p, ok := s.pools[dsn]; ok {
		return p
	}
	p, err := pgxpool.New(context.Background(), dsn) // connects lazily
	if err != nil {
		tb.Fatalf("open helper pool: %v", err)
	}
	s.pools[dsn] = p
	return p
}

// helperTimeout bounds each helper statement and each cleanup step, so
// a leaked connection or open transaction fails a case instead of
// hanging the run.
const helperTimeout = 30 * time.Second

func helperCtx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), helperTimeout)
}

// closeWithin runs closeFn (a pool Close, which waits for every
// acquired connection to be released) and reports an error instead of
// hanging if it does not finish within helperTimeout.
func closeWithin(tb testing.TB, what string, closeFn func()) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		closeFn()
	}()
	select {
	case <-done:
	case <-time.After(helperTimeout):
		tb.Errorf("closing %s did not finish within %s: a connection was never released", what, helperTimeout)
	}
}
