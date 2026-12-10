package cli

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/2kims/peng"
)

// detectDialect returns the dialect the project at configPath is set up
// for, reading only the `dialect:` key of peng.yaml.
//
// It is used by the offline seed toolchain (seed create, build,
// generate), so unlike loadFileConfig it does no env expansion and does
// not require database_url: those commands must work without a
// database. A missing file or an empty dialect means postgres, which
// keeps projects created before SQLite support working unchanged. An
// unreadable or unparseable file, or an unknown dialect, is an error.
func detectDialect(configPath string) (string, error) {
	data, err := os.ReadFile(configPath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return peng.DialectPostgres, nil
		}
		return "", fmt.Errorf("read %s: %w", configPath, err)
	}
	var c struct {
		Dialect string `yaml:"dialect"`
	}
	if err := yaml.Unmarshal(data, &c); err != nil {
		return "", fmt.Errorf("parse %s: %w", configPath, err)
	}
	d := strings.TrimSpace(c.Dialect)
	switch d {
	case "":
		return peng.DialectPostgres, nil
	case peng.DialectPostgres, peng.DialectSQLite:
		return d, nil
	default:
		return "", fmt.Errorf("%s: unsupported dialect %q (supported: %q, %q)", configPath, d, peng.DialectPostgres, peng.DialectSQLite)
	}
}

// detectProjectDialect is detectDialect for the conventional
// .peng/peng.yaml relative to the working directory.
func detectProjectDialect() (string, error) {
	return detectDialect(defaultConfigPath)
}
