package cli

import (
	"context"
	"fmt"
	"path/filepath"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/2kims/peng"
	"github.com/2kims/peng/pg"
)

// openPostgresProvider opens a pgxpool against cfg.DatabaseURL and
// wraps it in a *pg.Provider. Caller must Close() the returned
// Provider; that closes the pool too.
//
// A SeedRunner is wired in lazily: if the prebuilt seed-runner binary
// is present under .peng/bin/, Go seeds dispatch through it. When
// the binary is missing the Provider still works for SQL seeds; Go
// seeds will return pg.ErrNoSeedRunner with a "run peng build"
// message.
func openPostgresProvider(ctx context.Context, cfg *fileConfig) (Provider, error) {
	pool, err := openPool(ctx, cfg)
	if err != nil {
		return nil, err
	}
	opts := []pg.Option{}
	pengDir := filepath.Dir(defaultConfigPath)
	if runner, rerr := newExecSeedRunner(pengDir, cfg.DatabaseURL); rerr == nil {
		opts = append(opts, pg.WithSeedRunner(runner))
	}
	p, err := pg.NewProvider(peng.Config{
		Dialect:       cfg.Dialect,
		MigrationsDir: cfg.MigrationsDir,
		SeedsDir:      cfg.SeedsDir,
		QueriesDir:    cfg.QueriesDir,
		RequireOrder:  cfg.RequireOrder,
	}, pool, opts...)
	if err != nil {
		pool.Close()
		return nil, err
	}
	return p, nil
}

// openPool opens a pgxpool against cfg.DatabaseURL and verifies
// connectivity with a 5-second ping. Caller must Close the pool.
func openPool(ctx context.Context, cfg *fileConfig) (*pgxpool.Pool, error) {
	if cfg.Dialect != peng.DialectPostgres {
		return nil, fmt.Errorf("no driver registered for dialect %q", cfg.Dialect)
	}
	pool, err := pgxpool.New(ctx, cfg.DatabaseURL)
	if err != nil {
		return nil, fmt.Errorf("open pool: %w", err)
	}
	pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := pool.Ping(pingCtx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping pool: %w", err)
	}
	return pool, nil
}
