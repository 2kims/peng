package cli

import (
	"context"

	"github.com/2kims/peng"
)

// Provider is the operations the CLI needs from any dialect-specific
// provider. The pg package's *pg.Provider satisfies it; sqlite (or
// future dialects) will satisfy it the same way.
//
// This interface lives in the cli package — not peng root —
// because the CLI is the only place that benefits from polymorphism
// over dialects. Direct library users import the dialect package and
// use the concrete *Provider directly.
type Provider interface {
	Up(ctx context.Context) ([]peng.Migration, error)
	Down(ctx context.Context) (*peng.Migration, error)
	Status(ctx context.Context) ([]peng.MigrationStatus, error)
	ApplySeed(ctx context.Context, name string, opts ...peng.ApplySeedOption) (*peng.SeedRunResult, error)
	ApplyAllSeeds(ctx context.Context, opts ...peng.ApplySeedOption) ([]peng.SeedRunResult, error)
	SeedStatus(ctx context.Context) ([]peng.SeedStatus, error)
	Close()
}

// queryRunProvider is the Provider subset needed by `peng query run`.
type queryRunProvider interface {
	Provider
	RunQuery(ctx context.Context, sql string, args []any) (*peng.QueryResult, error)
}
