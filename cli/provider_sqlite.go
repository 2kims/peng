package cli

import (
	"context"
	"errors"
)

// openSQLiteProvider builds the SQLite Provider. cfg.DatabaseURL is
// already normalized (see sqlite.NormalizeDSN). The SQLite core task
// replaces this file with the real implementation.
func openSQLiteProvider(_ context.Context, _ *fileConfig) (Provider, error) {
	return nil, errors.New("sqlite provider is not available yet")
}
