package cli

import (
	"context"
	"path/filepath"

	"github.com/2kims/peng"
	"github.com/2kims/peng/sqlite"
)

// openSQLiteProvider builds the SQLite Provider. cfg.DatabaseURL is
// already normalized (see sqlite.NormalizeDSN). Nothing is opened
// here: the Provider opens the database lazily, and read-only commands
// (status, drift, seed status, serve's read endpoints) never create
// the file.
//
// As for Postgres, Go seeds dispatch through the prebuilt seed-runner
// under .peng/bin/ when it exists; it receives the normalized DSN in
// PENG_DSN. Without it, Go seeds fail with sqlite.ErrNoSeedRunner.
func openSQLiteProvider(_ context.Context, cfg *fileConfig) (Provider, error) {
	opts := []sqlite.Option{}
	pengDir := filepath.Dir(defaultConfigPath)
	if runner, rerr := newExecSeedRunner(pengDir, cfg.DatabaseURL); rerr == nil {
		opts = append(opts, sqlite.WithSeedRunner(runner))
	}
	p, err := sqlite.NewProvider(peng.Config{
		Dialect:       cfg.Dialect,
		MigrationsDir: cfg.MigrationsDir,
		SeedsDir:      cfg.SeedsDir,
		QueriesDir:    cfg.QueriesDir,
		RequireOrder:  cfg.RequireOrder,
	}, cfg.DatabaseURL, opts...)
	if err != nil {
		// Not `return sqlite.NewProvider(...)`: a nil *sqlite.Provider
		// would become a non-nil Provider interface.
		return nil, err
	}
	return p, nil
}
