package peng

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

// Supported dialects.
const (
	DialectPostgres = "postgres"
	DialectSQLite   = "sqlite"
)

// Default paths used when Config fields are zero. The bookkeeping table
// names (peng_migrations, peng_seeds) are fixed in v1.
//
// The .peng/ directory is dot-prefixed because it is a self-contained
// Go module (own go.mod) consumed by the peng CLI, not by the parent
// project. Nothing in the parent module needs to import packages from
// inside .peng/, so Go's "skip dot-prefixed dirs" rule does not bite.
const (
	DefaultMigrationsDir = ".peng/migrations"
	DefaultSeedsDir      = ".peng/seeds"
	DefaultQueriesDir    = ".peng/queries"
	// DefaultBinDir is where `peng build` writes the compiled
	// seed-runner binary that `peng seed apply` exec()s.
	DefaultBinDir = ".peng/bin"
)

// SeedRunnerModule is the `module` line written to .peng/go.mod by
// `peng init`. The name is intentionally generic — .peng/ is its
// own world, decoupled from the parent project's module path.
const SeedRunnerModule = "peng-cli"

// SeedRunnerBinName is the unsuffixed seed-runner binary name written
// by `peng build`. Cross-compile targets append `-<os>-<arch>` so
// multiple arches can coexist under .peng/bin/.
const SeedRunnerBinName = "seed-runner"

// Config holds the static settings for a Provider. It excludes
// runtime concerns like the *sql.DB connection, which is passed
// separately to NewProvider.
type Config struct {
	Dialect       string
	MigrationsDir string
	SeedsDir      string
	QueriesDir    string
	// RequireOrder makes a missing migration order file (the file named
	// "order" in MigrationsDir) an error instead of version order.
	RequireOrder bool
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
		return fmt.Errorf("peng: dialect is required")
	case DialectPostgres, DialectSQLite:
		return nil
	default:
		return fmt.Errorf("peng: unsupported dialect %q (supported: %q, %q)", c.Dialect, DialectPostgres, DialectSQLite)
	}
}

// DialectFromDSN infers the dialect from a connection string, for
// callers that receive a DSN without a peng.yaml (for example
// `peng serve --live-dsn`). postgres:// and postgresql:// URLs and
// libpq keyword/value DSNs ("host=... dbname=...") are Postgres; sqlite:,
// sqlite3: and file: URLs, and paths ending in .db, .sqlite or
// .sqlite3, are SQLite.
func DialectFromDSN(dsn string) (string, error) {
	d := strings.TrimSpace(dsn)
	lower := strings.ToLower(d)
	switch {
	case d == "":
		return "", fmt.Errorf("peng: empty DSN")
	case strings.HasPrefix(lower, "postgres://"), strings.HasPrefix(lower, "postgresql://"):
		return DialectPostgres, nil
	case strings.HasPrefix(lower, "sqlite:"), strings.HasPrefix(lower, "sqlite3:"), strings.HasPrefix(lower, "file:"):
		return DialectSQLite, nil
	case keywordDSN.MatchString(d):
		// libpq keyword/value form ("user=app dbname=x ..."), even when
		// a value happens to end in .db.
		return DialectPostgres, nil
	}
	path := lower
	if i := strings.IndexByte(path, '?'); i >= 0 {
		path = path[:i]
	}
	for _, ext := range []string{".db", ".sqlite", ".sqlite3"} {
		if strings.HasSuffix(path, ext) {
			return DialectSQLite, nil
		}
	}
	return "", fmt.Errorf("peng: cannot infer dialect from DSN %q (use postgres://..., sqlite:<path> or file:<path>)", redactDSN(d))
}

// keywordDSN matches a libpq keyword/value connection string: it
// starts with key=value.
var keywordDSN = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*\s*=`)

// redactDSN hides a password in URL-style DSNs for error messages.
func redactDSN(dsn string) string {
	if u, err := url.Parse(dsn); err == nil && u.User != nil {
		if _, has := u.User.Password(); has {
			u.User = url.UserPassword(u.User.Username(), "xxxxx")
			return u.String()
		}
	}
	return dsn
}
