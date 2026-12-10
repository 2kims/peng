// Package conformance is the dialect-neutral behavior suite: the
// same cases run against every dialect, and Postgres's results are
// the specification SQLite must meet.
//
// FROZEN CONTRACT (owned by the coordinator; see
// docs/sqlite-design-WIP.md): the Provider interface, the Dialect
// struct and the Run signature below. Task P1-d writes the cases
// behind Run; the SQLite core task registers a Dialect for sqlite.
// Nobody else edits this file.
package conformance

import (
	"context"
	"testing"

	"github.com/2kims/peng"
)

// Provider is everything conformance cases call on a dialect
// Provider. *pg.Provider satisfies it; *sqlite.Provider must too.
type Provider interface {
	Up(ctx context.Context) ([]peng.Migration, error)
	Down(ctx context.Context) (*peng.Migration, error)
	Status(ctx context.Context) ([]peng.MigrationStatus, error)
	Drift(ctx context.Context) (peng.DriftReport, error)
	ApplySeed(ctx context.Context, name string, opts ...peng.ApplySeedOption) (*peng.SeedRunResult, error)
	ApplyAllSeeds(ctx context.Context, opts ...peng.ApplySeedOption) ([]peng.SeedRunResult, error)
	SeedStatus(ctx context.Context) ([]peng.SeedStatus, error)
	MarkApplied(ctx context.Context, migs []peng.Migration, force bool) error
	ReplaceAppliedMigrations(ctx context.Context, migs []peng.Migration) error
	SchemaModel(ctx context.Context) (*peng.Schema, error)
	peng.SQLRunner
	peng.Describer
	Close()
}

// Dialect plugs one database into the suite.
type Dialect struct {
	// Name is the dialect name ("postgres", "sqlite"); it prefixes
	// every subtest and selects lines in exclusions.txt.
	Name string

	// NewDatabase returns the DSN of a fresh, empty database that
	// lives until the test ends.
	NewDatabase func(t testing.TB) string

	// Open builds a Provider for dsn. runner may be nil (no Go seeds).
	Open func(t testing.TB, dsn string, cfg peng.Config, runner peng.SeedRunner) Provider

	// Exec runs SQL directly against dsn, outside peng, for setup and
	// for asserting on database state independently of the Provider.
	Exec func(t testing.TB, dsn, sql string)

	// QueryInt returns the single integer that sql selects.
	QueryInt func(t testing.TB, dsn, sql string) int64

	// TableExists reports whether a user table with this name exists.
	TableExists func(t testing.TB, dsn, table string) bool
}

// Run executes every conformance case against d as subtests named
// "<d.Name>/<case>". Cases listed for d in exclusions.txt are not run
// and are reported with t.Log; the exclusions file is the only way to
// leave a case out.
func Run(t *testing.T, d Dialect) {
	t.Helper()
	runCases(t, d)
}
