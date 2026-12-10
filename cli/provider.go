package cli

import (
	"context"
	"fmt"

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

// withProviderScratch runs fn against a temporary scratch database
// that p creates next to liveDSN and removes afterwards. Providers
// opt in by implementing peng.Scratcher; op names the command in the
// error returned when p doesn't.
func withProviderScratch(ctx context.Context, op string, p Provider, liveDSN string, fn func(scratchDSN string) error) error {
	s, ok := p.(peng.Scratcher)
	if !ok {
		return fmt.Errorf("%s: this dialect's Provider cannot create a temporary scratch database (no peng.Scratcher); pass --scratch-dsn explicitly", op)
	}
	return s.WithScratch(ctx, liveDSN, fn)
}

// wrapBaseline turns a schema dump into the body of a baseline
// migration using p's peng.BaselineWrapper; op names the command in
// the error returned when p doesn't implement it.
func wrapBaseline(op string, p Provider, dump string) (string, error) {
	bw, ok := p.(peng.BaselineWrapper)
	if !ok {
		return "", fmt.Errorf("%s: this dialect's Provider does not implement peng.BaselineWrapper (needed to write a baseline migration)", op)
	}
	return bw.WrapBaseline(dump), nil
}
