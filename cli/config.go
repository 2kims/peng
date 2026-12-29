package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/2kims/peng"
	"github.com/2kims/peng/sqlite"

	"gopkg.in/yaml.v3"
)

const defaultConfigPath = ".peng/peng.yaml"

// fileConfig mirrors peng.yaml. ${ENV_VAR} placeholders in
// DatabaseURL are expanded by loadFileConfig at parse time.
type fileConfig struct {
	Dialect       string `yaml:"dialect"`
	DatabaseURL   string `yaml:"database_url"`
	MigrationsDir string `yaml:"migrations_dir,omitempty"`
	SeedsDir      string `yaml:"seeds_dir,omitempty"`
	QueriesDir    string `yaml:"queries_dir,omitempty"`
	RequireOrder  bool   `yaml:"require_order,omitempty"`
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
	if c.Dialect == peng.DialectSQLite {
		root, err := projectRootFromConfigPath(path)
		if err != nil {
			return nil, err
		}
		dsn, err := normalizeDatabaseURL(c.Dialect, c.DatabaseURL, root)
		if err != nil {
			return nil, fmt.Errorf("%s: database_url: %w", path, err)
		}
		c.DatabaseURL = dsn
	}
	return &c, nil
}

// projectRootFromConfigPath returns the project root for a peng.yaml
// path: the absolute parent of the .peng directory that holds it
// (".peng/peng.yaml" -> the absolute form of "."). It is derived from
// the config path, not the working directory, so `peng serve --config`
// started elsewhere resolves the same files.
func projectRootFromConfigPath(configPath string) (string, error) {
	abs, err := filepath.Abs(configPath)
	if err != nil {
		return "", fmt.Errorf("resolve %s: %w", configPath, err)
	}
	return filepath.Dir(filepath.Dir(abs)), nil
}

// normalizeDatabaseURL puts a DSN into the canonical form its dialect
// expects. SQLite DSNs become absolute file: URIs (relative paths
// resolve against baseDir; "" means the working directory). Postgres
// and other DSNs are returned unchanged.
func normalizeDatabaseURL(dialect, dsn, baseDir string) (string, error) {
	if dialect != peng.DialectSQLite {
		return dsn, nil
	}
	return sqlite.NormalizeDSN(dsn, baseDir)
}

// openProvider constructs the dialect-specific Provider for cfg. It
// is the only place in the CLI that selects a provider by dialect.
// Caller must Close() the returned Provider.
func openProvider(ctx context.Context, cfg *fileConfig) (Provider, error) {
	switch cfg.Dialect {
	case peng.DialectPostgres:
		return openPostgresProvider(ctx, cfg)
	case peng.DialectSQLite:
		return openSQLiteProvider(ctx, cfg)
	default:
		return nil, fmt.Errorf("no provider registered for dialect %q", cfg.Dialect)
	}
}
