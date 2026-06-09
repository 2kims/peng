package gindog

import "fmt"

// Supported dialects.
const (
	DialectPostgres = "postgres"
)

// Default paths used when Config fields are zero. The bookkeeping table
// names (gindog_migrations, gindog_seeds) are fixed in v1.
//
// The .gindog/ directory is dot-prefixed because it is a self-contained
// Go module (own go.mod) consumed by the gindog CLI, not by the parent
// project. Nothing in the parent module needs to import packages from
// inside .gindog/, so Go's "skip dot-prefixed dirs" rule does not bite.
const (
	DefaultMigrationsDir = ".gindog/migrations"
	DefaultSeedsDir      = ".gindog/seeds"
	DefaultQueriesDir    = ".gindog/queries"
	// DefaultBinDir is where `gindog build` writes the compiled
	// seed-runner binary that `gindog seed apply` exec()s.
	DefaultBinDir = ".gindog/bin"
)

// SeedRunnerModule is the `module` line written to .gindog/go.mod by
// `gindog init`. The name is intentionally generic — .gindog/ is its
// own world, decoupled from the parent project's module path.
const SeedRunnerModule = "gindog-cli"

// SeedRunnerBinName is the unsuffixed seed-runner binary name written
// by `gindog build`. Cross-compile targets append `-<os>-<arch>` so
// multiple arches can coexist under .gindog/bin/.
const SeedRunnerBinName = "seed-runner"

// Config holds the static settings for a Provider. It excludes
// runtime concerns like the *sql.DB connection, which is passed
// separately to NewProvider.
type Config struct {
	Dialect       string
	MigrationsDir string
	SeedsDir      string
	QueriesDir    string
}

// ApplyDefaults fills in default values for unset Config fields.
// Exported so dialect packages can call it from their constructors.
func (c *Config) ApplyDefaults() {
	if c.MigrationsDir == "" {
		c.MigrationsDir = DefaultMigrationsDir
	}
	if c.SeedsDir == "" {
		c.SeedsDir = DefaultSeedsDir
	}
	if c.QueriesDir == "" {
		c.QueriesDir = DefaultQueriesDir
	}
}

// Validate checks that Dialect is set and supported.
func (c Config) Validate() error {
	switch c.Dialect {
	case "":
		return fmt.Errorf("gindog: dialect is required")
	case DialectPostgres:
		return nil
	default:
		return fmt.Errorf("gindog: unsupported dialect %q (supported: %q)", c.Dialect, DialectPostgres)
	}
}
