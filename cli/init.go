package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"

	flag "github.com/spf13/pflag"

	"github.com/2kims/gindog"
	"github.com/2kims/gindog/internal/modpath"
)

const gindogYAMLTemplate = `# Gindog configuration.

dialect: postgres

# database_url reads GINDOG_DATABASE_URL by default rather than the
# generic DATABASE_URL so a direnv / .zshrc / .envrc for another
# project doesn't quietly hijack gindog (a common foot-gun on dev
# machines that juggle several apps). Replace with $DATABASE_URL if
# you'd rather share the var with the rest of your stack.
database_url: ${GINDOG_DATABASE_URL}

# Defaults shown; uncomment to override:
# migrations_dir: .gindog/migrations
# seeds_dir: .gindog/seeds
`

// gindogGoModTemplate is written to .gindog/go.mod by `gindog init`.
//
// .gindog/ is its own self-contained Go module — decoupled from the
// parent project's module — and is the world the seed-runner is built
// in. The module name is the constant gindog.SeedRunnerModule
// ("gindog-cli"), independent of the parent's module path so that:
//
//   - Renaming or moving the parent module doesn't break this one
//   - There is no false implication that .gindog/ can import parent
//     packages (it cannot, on purpose; if you need parent code, run
//     a migration or expose it via the DB)
//
// The pgx version is pinned to whatever gindog itself was built
// against, keeping the seed-runner's pgx and gindog's bookkeeping in
// step. `gindog build` runs `go mod tidy` to pick up any additional
// imports the user adds inside their Go seed packages.
const gindogGoModTemplate = `module ` + gindog.SeedRunnerModule + `

go 1.25

require github.com/jackc/pgx/v5 v5.10.0
`

// gindogGitIgnore lives at .gindog/.gitignore and hides the build
// products from git — both the compiled seed-runner and the
// generated dispatcher main, neither of which should be committed.
const gindogGitIgnore = `# Compiled seed-runner binary (cross-arch outputs land here too).
bin/
# Generated dispatcher main rewritten on every ` + "`gindog build`" + `.
cmd/seed-runner/
# Resolved by ` + "`gindog build`" + ` via go mod tidy.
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
	if err := fs.Parse(args); err != nil {
		return err
	}

	cwd, err := os.Getwd()
	if err != nil {
		return err
	}

	moduleRoot, _, err := modpath.Find(cwd)
	if err != nil {
		return fmt.Errorf("%w\nrun `go mod init <module-path>` first", err)
	}

	gindogDir := filepath.Join(moduleRoot, ".gindog")
	migrationsDir := filepath.Join(gindogDir, "migrations")
	seedsDir := filepath.Join(gindogDir, "seeds")
	gindogYAML := filepath.Join(gindogDir, "gindog.yaml")
	gindogGoMod := filepath.Join(gindogDir, "go.mod")
	gindogIgnore := filepath.Join(gindogDir, ".gitignore")

	type step struct {
		label string
		path  string
		write func() error
	}
	steps := []step{
		{
			label: ".gindog/migrations/",
			path:  migrationsDir,
			write: func() error {
				if err := os.MkdirAll(migrationsDir, 0o755); err != nil {
					return err
				}
				return os.WriteFile(filepath.Join(migrationsDir, ".gitkeep"), nil, 0o644)
			},
		},
		{
			label: ".gindog/seeds/",
			path:  seedsDir,
			write: func() error {
				if err := os.MkdirAll(seedsDir, 0o755); err != nil {
					return err
				}
				return os.WriteFile(filepath.Join(seedsDir, ".gitkeep"), nil, 0o644)
			},
		},
		{
			label: ".gindog/gindog.yaml",
			path:  gindogYAML,
			write: func() error {
				if err := os.MkdirAll(gindogDir, 0o755); err != nil {
					return err
				}
				return os.WriteFile(gindogYAML, []byte(gindogYAMLTemplate), 0o644)
			},
		},
		{
			label: ".gindog/go.mod",
			path:  gindogGoMod,
			write: func() error {
				return os.WriteFile(gindogGoMod, []byte(gindogGoModTemplate), 0o644)
			},
		},
		{
			label: ".gindog/.gitignore",
			path:  gindogIgnore,
			write: func() error {
				return os.WriteFile(gindogIgnore, []byte(gindogGitIgnore), 0o644)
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
		fmt.Fprintln(w, "  1. Edit .gindog/gindog.yaml to point at your database")
		fmt.Fprintln(w, "  2. Create your first migration:  gindog create init_schema")
		fmt.Fprintln(w, "  3. Apply pending migrations:     gindog up")
	} else {
		fmt.Fprintln(w)
		fmt.Fprintln(w, "gindog is already initialized. Use --force to regenerate scaffolded files.")
	}
	return nil
}

func pathExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}
