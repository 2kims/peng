package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	flag "github.com/spf13/pflag"
	"gopkg.in/yaml.v3"

	"github.com/2kims/peng"
	"github.com/2kims/peng/internal/order"
	"github.com/2kims/peng/pg"
)

// scratchDSNVar names the environment variable `peng order verify` and
// `peng order append` read when --scratch-dsn is not given.
const scratchDSNVar = "PENG_SCRATCH_DSN"

const scratchDSNUsage = "Postgres server to replay on: peng creates a temporary database there and drops it (default $PENG_SCRATCH_DSN; SQLite needs none)"

// runOrderVerifyTo handles `peng order verify`: it replays the base
// branch's migrations and then this branch's new ones on a scratch
// database. It reads the base through Git, so the branch need not be up to
// date, and changes neither the worktree nor the project's database.
func runOrderVerifyTo(ctx context.Context, w io.Writer, args []string) error {
	fs := flag.NewFlagSet("order verify", flag.ContinueOnError)
	fs.SetOutput(w)
	base := fs.String("base", "origin/main", "commit or branch this branch will merge into; fetch it first")
	scratch := fs.String("scratch-dsn", "", scratchDSNUsage)
	if err := parseNoArgs(fs, args); err != nil {
		return err
	}
	cfg, err := loadOrderConfig()
	if err != nil {
		return fmt.Errorf("order verify: %w", err)
	}
	plan, err := order.PlanBranch(ctx, cfg.MigrationsDir, *base)
	if err != nil {
		return fmt.Errorf("order verify: %w", err)
	}
	if !plan.Changed {
		fmt.Fprintf(w, "✓  No new migrations compared to %s.\n", *base)
		return nil
	}

	n, err := replayPlan(ctx, cfg, plan, *scratch)
	if err != nil {
		if e, ok := failedMigration(plan, n, err); ok {
			if plan.Branch[e.ID()] {
				return fmt.Errorf("order verify: %s does not work on top of %s: %w", e.ID(), *base, err)
			}
			return fmt.Errorf("order verify: %s, which is already on %s, fails, so nothing after it can be added; fix it here or in another pull request: %w", e.ID(), *base, err)
		}
		return fmt.Errorf("order verify: %w", err)
	}
	if len(plan.Branch) == 0 {
		fmt.Fprintf(w, "✓  No new migrations; the others still work with this branch's changes.\n")
		return nil
	}
	fmt.Fprintf(w, "✓  %d migration(s) from this branch work on top of %s:\n", len(plan.Branch), *base)
	for _, e := range plan.Pending {
		if plan.Branch[e.ID()] {
			fmt.Fprintf(w, "     %s\n", e.ID())
		}
	}
	return nil
}

// runOrderAppendTo handles `peng order append`: it replays the migrations
// that have no line, in the order they reached the branch, and adds a line
// for each one that works, up to the first that fails.
func runOrderAppendTo(ctx context.Context, w io.Writer, args []string) error {
	fs := flag.NewFlagSet("order append", flag.ContinueOnError)
	fs.SetOutput(w)
	dryRun := fs.Bool("dry-run", false, "print the lines without writing them")
	scratch := fs.String("scratch-dsn", "", scratchDSNUsage)
	if err := parseNoArgs(fs, args); err != nil {
		return err
	}
	cfg, err := loadOrderConfig()
	if err != nil {
		return fmt.Errorf("order append: %w", err)
	}
	plan, err := order.PlanMain(ctx, cfg.MigrationsDir)
	if err != nil {
		return fmt.Errorf("order append: %w", err)
	}
	if len(plan.Pending) == 0 {
		fmt.Fprintln(w, "✓  Every migration is in the order file.")
		return nil
	}

	n, replayErr := replayPlan(ctx, cfg, plan, *scratch)
	added := plan.Pending[:max(0, n-len(plan.Lines))]
	if len(added) > 0 && !*dryRun {
		if err := order.Append(cfg.MigrationsDir, added); err != nil {
			return fmt.Errorf("order append: %w", err)
		}
	}
	verb := "Added"
	if *dryRun {
		verb = "Would add"
	}
	for _, e := range added {
		fmt.Fprintf(w, "  ✓  %s %s\n", verb, e.ID())
	}
	if replayErr == nil {
		return nil
	}
	if e, ok := failedMigration(plan, n, replayErr); ok {
		if n < len(plan.Lines) {
			return fmt.Errorf("order append: %s, which is already in the order file, fails on an empty database: %w", e.ID(), replayErr)
		}
		msg := ""
		if blocked := len(plan.Pending) - len(added) - 1; blocked > 0 {
			msg = fmt.Sprintf(" (%d migration(s) after it wait)", blocked)
		}
		return fmt.Errorf("order append: %s fails%s: %w", e.ID(), msg, replayErr)
	}
	return fmt.Errorf("order append: %w", replayErr)
}

func parseNoArgs(fs *flag.FlagSet, args []string) error {
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("%s: unexpected argument %q", fs.Name(), fs.Arg(0))
	}
	return nil
}

// loadOrderConfig reads the parts of peng.yaml the order commands use.
// Unlike loadFileConfig it does not need database_url to be set.
func loadOrderConfig() (*fileConfig, error) {
	data, err := os.ReadFile(defaultConfigPath)
	if err != nil {
		return nil, err
	}
	var cfg fileConfig
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("parse %s: %w", defaultConfigPath, err)
	}
	cfg.applyDefaults()
	if _, err := os.Stat(cfg.MigrationsDir); err != nil {
		return nil, fmt.Errorf("migrations directory: %w", err)
	}
	return &cfg, nil
}

// replayPlan applies the plan's migrations to a new, empty database and
// removes it. It returns how many were applied before any failure.
func replayPlan(ctx context.Context, cfg *fileConfig, plan *order.Plan, scratchDSN string) (n int, err error) {
	// An interrupted replay still removes its database; a second signal
	// ends the process.
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	defer context.AfterFunc(ctx, stop)()

	tmp, err := os.MkdirTemp("", "peng-order-")
	if err != nil {
		return 0, err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(tmp)) }()

	migDir := filepath.Join(tmp, "migrations")
	if err := os.Mkdir(migDir, 0o755); err != nil {
		return 0, err
	}
	entries := append(append([]order.Entry{}, plan.Lines...), plan.Pending...)
	for name, body := range plan.Files {
		if name == order.FileName {
			continue
		}
		if err := os.WriteFile(filepath.Join(migDir, name), body, 0o644); err != nil {
			return 0, err
		}
	}
	if err := os.WriteFile(order.Path(migDir), []byte(order.Format(entries)), 0o644); err != nil {
		return 0, err
	}

	run := func(dsn string) error {
		p, err := openProvider(ctx, &fileConfig{Dialect: cfg.Dialect, DatabaseURL: dsn, MigrationsDir: migDir, RequireOrder: true})
		if err != nil {
			return err
		}
		defer p.Close()
		applied, err := p.Up(ctx)
		n = len(applied)
		return err
	}
	switch cfg.Dialect {
	case peng.DialectSQLite:
		dsn, derr := normalizeDatabaseURL(cfg.Dialect, filepath.Join(tmp, "scratch.db"), "")
		if derr != nil {
			return 0, derr
		}
		err = run(dsn)
	case peng.DialectPostgres:
		if scratchDSN == "" {
			scratchDSN = os.Getenv(scratchDSNVar)
		}
		if scratchDSN == "" {
			return 0, fmt.Errorf("replaying Postgres migrations needs a server for a temporary database: set %s (or --scratch-dsn) to a development or CI server where peng may create one", scratchDSNVar)
		}
		if !strings.HasPrefix(scratchDSN, "postgres://") && !strings.HasPrefix(scratchDSN, "postgresql://") {
			return 0, fmt.Errorf("%s (or --scratch-dsn) must be a postgres:// URL", scratchDSNVar)
		}
		err = pg.WithAutoScratch(ctx, scratchDSN, run)
	default:
		return 0, fmt.Errorf("%s: unsupported dialect %q", defaultConfigPath, cfg.Dialect)
	}
	if err != nil && ctx.Err() != nil {
		return n, fmt.Errorf("the replay was interrupted: %w", ctx.Err())
	}
	if err != nil {
		err = &replayError{text: strings.ReplaceAll(err.Error(), migDir, cfg.MigrationsDir), err: err}
	}
	return n, err
}

// replayError is a replay's error, naming the project's files instead of
// the temporary copies.
type replayError struct {
	text string
	err  error
}

func (e *replayError) Error() string { return e.text }
func (e *replayError) Unwrap() error { return e.err }

// failedMigration returns the migration whose SQL made the replay fail
// after n were applied; false when the replay failed for another reason.
func failedMigration(plan *order.Plan, n int, err error) (order.Entry, bool) {
	var e order.Entry
	switch {
	case n < len(plan.Lines):
		e = plan.Lines[n]
	case n < len(plan.Lines)+len(plan.Pending):
		e = plan.Pending[n-len(plan.Lines)]
	default:
		return e, false
	}
	return e, strings.HasPrefix(err.Error(), "apply "+e.ID()+": ")
}
