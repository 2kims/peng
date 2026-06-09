package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/2kims/gindog"
	"github.com/2kims/gindog/pg"

	"gopkg.in/yaml.v3"
)

const defaultConfigPath = ".gindog/gindog.yaml"

// fileConfig mirrors gindog.yaml. ${ENV_VAR} placeholders in
// DatabaseURL are expanded by loadFileConfig at parse time.
type fileConfig struct {
	Dialect       string `yaml:"dialect"`
	DatabaseURL   string `yaml:"database_url"`
	MigrationsDir string `yaml:"migrations_dir,omitempty"`
	SeedsDir      string `yaml:"seeds_dir,omitempty"`
	QueriesDir    string `yaml:"queries_dir,omitempty"`
}

func loadFileConfig(path string) (*fileConfig, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	var c fileConfig
	if err := yaml.Unmarshal(data, &c); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	c.DatabaseURL = os.ExpandEnv(c.DatabaseURL)
	if c.Dialect == "" {
		return nil, fmt.Errorf("%s: dialect is required", path)
	}
	if c.DatabaseURL == "" {
		return nil, fmt.Errorf("%s: database_url is required (empty after env expansion)", path)
	}
	return &c, nil
}

// openPool opens a pgxpool against cfg.DatabaseURL and verifies
// connectivity with a 5-second ping. Caller must Close the pool.
func openPool(ctx context.Context, cfg *fileConfig) (*pgxpool.Pool, error) {
	if cfg.Dialect != gindog.DialectPostgres {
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

// openProvider opens a pool and constructs a dialect-specific
// Provider. Caller must Close() the returned Provider — that closes
// the underlying pool too.
//
// A SeedRunner is wired in lazily: if the prebuilt seed-runner binary
// is present under .gindog/bin/, Go seeds dispatch through it. When
// the binary is missing the Provider still works for SQL seeds; Go
// seeds will return pg.ErrNoSeedRunner with a "run gindog build"
// message.
func openProvider(ctx context.Context, cfg *fileConfig) (Provider, error) {
	switch cfg.Dialect {
	case gindog.DialectPostgres:
		pool, err := openPool(ctx, cfg)
		if err != nil {
			return nil, err
		}
		opts := []pg.Option{}
		gindogDir := filepath.Dir(defaultConfigPath)
		if runner, rerr := newExecSeedRunner(gindogDir, cfg.DatabaseURL); rerr == nil {
			opts = append(opts, pg.WithSeedRunner(runner))
		}
		p, err := pg.NewProvider(gindog.Config{
			Dialect:       cfg.Dialect,
			MigrationsDir: cfg.MigrationsDir,
			SeedsDir:      cfg.SeedsDir,
			QueriesDir:    cfg.QueriesDir,
		}, pool, opts...)
		if err != nil {
			pool.Close()
			return nil, err
		}
		return p, nil
	default:
		return nil, fmt.Errorf("no provider registered for dialect %q", cfg.Dialect)
	}
}
