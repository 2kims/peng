package cli

import (
	"context"

	"github.com/2kims/gindog"
)

// Provider is the operations the CLI needs from any dialect-specific
// provider. The pg package's *pg.Provider satisfies it; sqlite (or
// future dialects) will satisfy it the same way.
//
// This interface lives in the cli package — not gindog root —
// because the CLI is the only place that benefits from polymorphism
// over dialects. Direct library users import the dialect package and
// use the concrete *Provider directly.
type Provider interface {
	Up(ctx context.Context) ([]gindog.Migration, error)
	Down(ctx context.Context) (*gindog.Migration, error)
	Status(ctx context.Context) ([]gindog.MigrationStatus, error)
	ApplySeed(ctx context.Context, name string, opts ...gindog.ApplySeedOption) (*gindog.SeedRunResult, error)
	ApplyAllSeeds(ctx context.Context, opts ...gindog.ApplySeedOption) ([]gindog.SeedRunResult, error)
	SeedStatus(ctx context.Context) ([]gindog.SeedStatus, error)
	Close()
}

// queryRunProvider is the Provider subset needed by `gindog query run`.
type queryRunProvider interface {
	Provider
	RunQuery(ctx context.Context, sql string, args []any) (*gindog.QueryResult, error)
}
