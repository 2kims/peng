package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	flag "github.com/spf13/pflag"

	"github.com/2kims/peng"
	"github.com/2kims/peng/internal/modpath"
)

const pengYAMLTemplate = `# Peng configuration.

dialect: postgres

# database_url reads PENG_DATABASE_URL by default rather than the
# generic DATABASE_URL so a direnv / .zshrc / .envrc for another
# project doesn't quietly hijack peng (a common foot-gun on dev
# machines that juggle several apps). Replace with $DATABASE_URL if
# you'd rather share the var with the rest of your stack.
database_url: ${PENG_DATABASE_URL}

# Defaults shown; uncomment to override:
# migrations_dir: .peng/migrations
# seeds_dir: .peng/seeds
`

// pengGoModTemplate is written to .peng/go.mod by `peng init`.
//
// .peng/ is its own self-contained Go module — decoupled from the
// parent project's module — and is the world the seed-runner is built
// in. The module name is the constant peng.SeedRunnerModule
// ("peng-cli"), independent of the parent's module path so that:
//
//   - Renaming or moving the parent module doesn't break this one
//   - There is no false implication that .peng/ can import parent
//     packages (it cannot, on purpose; if you need parent code, run
//     a migration or expose it via the DB)
//
// The pgx version is pinned to whatever peng itself was built
// against, keeping the seed-runner's pgx and peng's bookkeeping in
// step. `peng build` runs `go mod tidy` to pick up any additional
// imports the user adds inside their Go seed packages.
const pengGoModTemplate = `module ` + peng.SeedRunnerModule + `

go 1.25

require github.com/jackc/pgx/v5 v5.10.0
`

// pengGitIgnore lives at .peng/.gitignore and hides the build
// products from git — both the compiled seed-runner and the
// generated dispatcher main, neither of which should be committed.
const pengGitIgnore = `# Compiled seed-runner binary (cross-arch outputs land here too).
bin/
# Generated dispatcher main rewritten on every ` + "`peng build`" + `.
cmd/seed-runner/
# Resolved by ` + "`peng build`" + ` via go mod tidy.
go.sum
# Local-only env overrides — credentials, DSNs, etc. Don't commit.
.env.local
`

func runInit(ctx context.Context, args []string) error {
	return runInitTo(os.Stdout, args)
}

// runInitTo is the testable form. It writes status output to w and
// performs all filesystem work relative to the caller's working
// directory (which tests change via os.Chdir under t.TempDir).
func runInitTo(w io.Writer, args []string) error {
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	fs.SetOutput(w)
	force := fs.Bool("force", false, "overwrite existing files")
	dialect := fs.String("dialect", peng.DialectPostgres, "database dialect to scaffold for: postgres or sqlite")
	if err := fs.Parse(args); err != nil {
		return err
	}
	yamlTemplate, goModTemplate, err := initTemplates(*dialect)
	if err != nil {
		return err
	}

	cwd, err := os.Getwd()
	if err != nil {
		return err
	}

	moduleRoot, _, err := modpath.Find(cwd)
	if err != nil {
		if !errors.Is(err, modpath.ErrNotFound) {
			return err
		}
		moduleRoot = cwd
	}

	pengDir := filepath.Join(moduleRoot, ".peng")
	migrationsDir := filepath.Join(pengDir, "migrations")
	seedsDir := filepath.Join(pengDir, "seeds")
	pengYAML := filepath.Join(pengDir, "peng.yaml")
	pengGoMod := filepath.Join(pengDir, "go.mod")
	pengIgnore := filepath.Join(pengDir, ".gitignore")

	type step struct {
		label string
		path  string
		write func() error
	}
	steps := []step{
		{
			label: ".peng/migrations/",
			path:  migrationsDir,
			write: func() error {
				if err := os.MkdirAll(migrationsDir, 0o755); err != nil {
					return err
				}
				return os.WriteFile(filepath.Join(migrationsDir, ".gitkeep"), nil, 0o644)
			},
		},
		{
			label: ".peng/seeds/",
			path:  seedsDir,
			write: func() error {
				if err := os.MkdirAll(seedsDir, 0o755); err != nil {
					return err
				}
				return os.WriteFile(filepath.Join(seedsDir, ".gitkeep"), nil, 0o644)
			},
		},
		{
			label: ".peng/peng.yaml",
			path:  pengYAML,
			write: func() error {
				if err := os.MkdirAll(pengDir, 0o755); err != nil {
					return err
				}
				return os.WriteFile(pengYAML, []byte(yamlTemplate), 0o644)
			},
		},
		{
			label: ".peng/go.mod",
			path:  pengGoMod,
			write: func() error {
				return os.WriteFile(pengGoMod, []byte(goModTemplate), 0o644)
			},
		},
		{
			label: ".peng/.gitignore",
			path:  pengIgnore,
			write: func() error {
				return os.WriteFile(pengIgnore, []byte(pengGitIgnore), 0o644)
			},
		},
	}

	createdAny := false
	for _, s := range steps {
		if pathExists(s.path) && !*force {
			fmt.Fprintf(w, "  •  %s already exists\n", s.label)
			continue
		}
		if err := s.write(); err != nil {
			return fmt.Errorf("create %s: %w", s.label, err)
		}
		fmt.Fprintf(w, "  ✓  Created %s\n", s.label)
		createdAny = true
	}

	if createdAny {
		fmt.Fprintln(w)
		fmt.Fprintln(w, "Next steps:")
		fmt.Fprintln(w, "  1. Edit .peng/peng.yaml to point at your database")
		fmt.Fprintln(w, "  2. Create your first migration:  peng create init_schema")
		fmt.Fprintln(w, "  3. Apply pending migrations:     peng up")
	} else {
		fmt.Fprintln(w)
		fmt.Fprintln(w, "peng is already initialized. Use --force to regenerate scaffolded files.")
	}
	return nil
}

// initTemplates returns the peng.yaml and .peng/go.mod contents for a
// dialect. Postgres keeps the original templates byte for byte.
func initTemplates(dialect string) (yamlTemplate, goModTemplate string, err error) {
	switch dialect {
	case peng.DialectPostgres:
		return pengYAMLTemplate, pengGoModTemplate, nil
	case peng.DialectSQLite:
		return pengYAMLTemplateSQLite, pengGoModTemplateSQLite, nil
	default:
		return "", "", fmt.Errorf("init: unsupported --dialect %q (supported: %q, %q)", dialect, peng.DialectPostgres, peng.DialectSQLite)
	}
}

func pathExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}
