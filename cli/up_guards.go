package cli

import (
	"fmt"

	flag "github.com/spf13/pflag"

	"github.com/2kims/peng/sqlite"
)

// configurer is a Provider that takes engine options after it is built
// (*sqlite.Provider).
type configurer interface {
	Configure(opts ...sqlite.Option) error
}

// upGuards are the opt-in flags of `peng up` and `peng status`.
type upGuards struct {
	requireDir      *bool
	newer           *string
	checksumChanged *string
	atomic          *bool
	warnings        []string
}

// addUpGuardFlags registers --require-dir and, for up, --newer,
// --checksum-changed and --atomic.
func addUpGuardFlags(fs *flag.FlagSet, up bool) *upGuards {
	g := &upGuards{requireDir: fs.Bool("require-dir", false, "fail when the migrations directory is missing or holds no migrations")}
	if up {
		g.newer = fs.String("newer", "", "error|warn when an applied version is above the highest migration file")
		g.checksumChanged = fs.String("checksum-changed", "", "error|warn when an applied migration's file changed")
		g.atomic = fs.Bool("atomic", false, "apply every pending migration in one transaction")
	}
	return g
}

func guardPolicy(flagName, v string) (sqlite.Policy, error) {
	switch v {
	case "":
		return sqlite.PolicyOff, nil
	case "error":
		return sqlite.PolicyError, nil
	case "warn":
		return sqlite.PolicyWarn, nil
	}
	return 0, fmt.Errorf("--%s must be error or warn, not %q", flagName, v)
}

// validate checks the guard values, so a typo fails before the config is
// loaded or the database opened.
func (g *upGuards) validate() error {
	if g.newer == nil {
		return nil
	}
	if _, err := guardPolicy("newer", *g.newer); err != nil {
		return err
	}
	_, err := guardPolicy("checksum-changed", *g.checksumChanged)
	return err
}

// checkedByUp reports whether a guard that Up checks against the applied
// rows (--newer, --checksum-changed) is set.
func (g *upGuards) checkedByUp() bool {
	return g.newer != nil && (*g.newer != "" || *g.checksumChanged != "")
}

// apply configures p with the flags given; a Provider that cannot take
// them (Postgres) fails only when one is set.
func (g *upGuards) apply(p Provider) error {
	var opts []sqlite.Option
	if *g.requireDir {
		opts = append(opts, sqlite.WithRequireMigrations())
	}
	if g.newer != nil {
		for _, f := range []struct {
			name, value string
			opt         func(sqlite.Policy) sqlite.Option
		}{{"newer", *g.newer, sqlite.WithNewer}, {"checksum-changed", *g.checksumChanged, sqlite.WithChecksumChanged}} {
			pol, err := guardPolicy(f.name, f.value)
			if err != nil {
				return err
			}
			if pol != sqlite.PolicyOff {
				opts = append(opts, f.opt(pol))
			}
		}
		if *g.atomic {
			opts = append(opts, sqlite.WithAtomic())
		}
	}
	if len(opts) == 0 {
		return nil
	}
	c, ok := p.(configurer)
	if !ok {
		return fmt.Errorf("--require-dir, --newer, --checksum-changed and --atomic are only supported for SQLite")
	}
	opts = append(opts, sqlite.WithWarnFunc(func(err error) { g.warnings = append(g.warnings, err.Error()) }))
	return c.Configure(opts...)
}
