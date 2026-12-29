package cli

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	flag "github.com/spf13/pflag"

	"github.com/2kims/peng"
)

const defaultSquashName = "squashed"

var (
	squashNow        = func() time.Time { return time.Now().UTC() }
	squashContext    = withSquashContext
	squashLoadConfig = loadFileConfig
	squashOpen       = openProvider
)

type squashReplaceProvider interface {
	Provider
	ReplaceAppliedMigrations(ctx context.Context, migs []peng.Migration) error
}

func runSquash(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("squash: subcommand required (plan | create | mark-applied)")
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "plan":
		return runSquashPlan(ctx, rest)
	case "create":
		return runSquashCreate(ctx, rest)
	case "mark-applied":
		return runSquashMarkApplied(ctx, rest)
	default:
		return fmt.Errorf("squash: unknown subcommand %q (expected plan | create | mark-applied)", sub)
	}
}

func runSquashPlan(ctx context.Context, args []string) error {
	return runSquashPlanTo(ctx, os.Stdout, args)
}

func runSquashPlanTo(ctx context.Context, w io.Writer, args []string) error {
	fs := flag.NewFlagSet("squash plan", flag.ContinueOnError)
	fs.SetOutput(w)
	name := fs.String("name", defaultSquashName, "name for the generated squashed migration")
	archiveDir := fs.String("archive-dir", "", "directory for archived old migrations (defaults to <migrations_dir>/archive/<version>)")
	scratchDSN := fs.String("scratch-dsn", "", "optional scratch database DSN for full schema drift check")
	explicitVersion := fs.String("version", "", "version for the squashed migration (default: a UTC timestamp; must sort above every existing version)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if !peng.MigrationNamePattern.MatchString(*name) {
		return fmt.Errorf("squash plan: invalid --name %q (must match %s)", *name, peng.MigrationNamePattern.String())
	}
	if err := checkVersionFlag("squash plan", *explicitVersion); err != nil {
		return err
	}

	return squashContext(ctx, func(cfg *fileConfig, p Provider, plan squashPlan) error {
		version, err := squashVersion("squash plan", plan, *explicitVersion)
		if err != nil {
			return err
		}
		targetArchive := squashArchiveDir(cfg.MigrationsDir, *archiveDir, version)
		fmt.Fprintln(w, "Squash plan:")
		fmt.Fprintf(w, "  migrations dir:     %s\n", cfg.MigrationsDir)
		fmt.Fprintf(w, "  current head:       %s\n", printableEmpty(plan.HeadVersion, "(none)"))
		fmt.Fprintf(w, "  active migrations:  %d\n", len(plan.Migrations))
		fmt.Fprintf(w, "  pending migrations: %d\n", plan.Pending)
		fmt.Fprintf(w, "  new migration:      %s_%s\n", version, *name)
		fmt.Fprintf(w, "  archive dir:        %s\n", targetArchive)
		if err := checkSquashSafety(ctx, p, cfg, plan, *scratchDSN, false); err != nil {
			fmt.Fprintf(w, "  safety:             blocked: %v\n", err)
			return nil
		}
		fmt.Fprintln(w, "  safety:             ok")
		fmt.Fprintln(w)
		fmt.Fprintln(w, "Run `peng squash create` to write the squashed baseline.")
		return nil
	})
}

func runSquashCreate(ctx context.Context, args []string) error {
	return runSquashCreateTo(ctx, os.Stdout, os.Stdin, args)
}

func runSquashCreateTo(ctx context.Context, w io.Writer, r io.Reader, args []string) error {
	fs := flag.NewFlagSet("squash create", flag.ContinueOnError)
	fs.SetOutput(w)
	name := fs.String("name", defaultSquashName, "name for the generated squashed migration")
	archiveDir := fs.String("archive-dir", "", "directory for archived old migrations (defaults to <migrations_dir>/archive/<version>)")
	scratchDSN := fs.String("scratch-dsn", "", "optional scratch database DSN for full schema drift check")
	skipDriftCheck := fs.Bool("skip-drift-check", false, "skip checksum/orphan/out-of-order and optional schema drift checks")
	confirm := fs.Bool("confirm", false, "skip the interactive confirmation prompt")
	explicitVersion := fs.String("version", "", "version for the squashed migration (default: a UTC timestamp; must sort above every existing version)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if !peng.MigrationNamePattern.MatchString(*name) {
		return fmt.Errorf("squash create: invalid --name %q (must match %s)", *name, peng.MigrationNamePattern.String())
	}
	if err := checkVersionFlag("squash create", *explicitVersion); err != nil {
		return err
	}

	return squashContext(ctx, func(cfg *fileConfig, p Provider, plan squashPlan) error {
		if err := checkSquashSafety(ctx, p, cfg, plan, *scratchDSN, *skipDriftCheck); err != nil {
			return err
		}
		version, err := squashVersion("squash create", plan, *explicitVersion)
		if err != nil {
			return err
		}
		targetArchive := squashArchiveDir(cfg.MigrationsDir, *archiveDir, version)

		fmt.Fprintln(w, "This will:")
		fmt.Fprintln(w, "  - dump the current database schema")
		fmt.Fprintf(w, "  - create %s_%s.up.sql and .down.sql\n", version, *name)
		fmt.Fprintf(w, "  - archive %d existing migration(s) under %s\n", len(plan.Migrations), targetArchive)
		fmt.Fprintln(w, "  - not change database bookkeeping; run `peng squash mark-applied` after reviewing")
		if !*confirm {
			ok, err := promptForSquash(w, r)
			if err != nil {
				return err
			}
			if !ok {
				fmt.Fprintln(w, "Aborted.")
				return nil
			}
		}

		if err := preflightArchiveMigrations(targetArchive, plan.Migrations); err != nil {
			return fmt.Errorf("squash create: archive preflight: %w", err)
		}

		dp, ok := p.(schemaDumpProvider)
		if !ok {
			return fmt.Errorf("squash create: this dialect's Provider does not implement SchemaDump")
		}
		if _, ok := p.(peng.BaselineWrapper); !ok {
			return fmt.Errorf("squash create: this dialect's Provider does not implement peng.BaselineWrapper (needed to write a baseline migration)")
		}
		snap, err := dp.SchemaDump(ctx, cfg.DatabaseURL)
		if err != nil {
			return fmt.Errorf("squash create: dump live schema: %w", err)
		}
		upSQL, err := wrapBaseline("squash create", p, snap.SQL)
		if err != nil {
			return err
		}
		// Written under the version plan and the archive dir were named
		// after: CreateMigration would stamp a timestamp of its own.
		mig, err := writeNewMigrationPair(cfg.MigrationsDir, peng.Migration{
			Version: version,
			Name:    *name,
			UpSQL:   upSQL,
			DownSQL: squashDownSQL(version, *name),
		})
		if err != nil {
			return fmt.Errorf("squash create: write squashed migration: %w", err)
		}
		if err := archiveMigrations(targetArchive, plan.Migrations); err != nil {
			return fmt.Errorf("squash create: archive old migrations: %w", err)
		}
		fmt.Fprintln(w)
		fmt.Fprintf(w, "  ✓  Created %s\n", mig.UpPath)
		fmt.Fprintf(w, "  ✓  Created %s\n", mig.DownPath)
		fmt.Fprintf(w, "  ✓  Archived %d migration(s) to %s\n", len(plan.Migrations), targetArchive)
		fmt.Fprintln(w)
		fmt.Fprintln(w, "Next: review the generated SQL, then run `peng squash mark-applied` on existing databases.")
		return nil
	})
}

func runSquashMarkApplied(ctx context.Context, args []string) error {
	return runSquashMarkAppliedTo(ctx, os.Stdout, os.Stdin, args)
}

func runSquashMarkAppliedTo(ctx context.Context, w io.Writer, r io.Reader, args []string) error {
	fs := flag.NewFlagSet("squash mark-applied", flag.ContinueOnError)
	fs.SetOutput(w)
	version := fs.String("version", "", "specific squashed migration version to record")
	confirm := fs.Bool("confirm", false, "skip the interactive confirmation prompt")
	if err := fs.Parse(args); err != nil {
		return err
	}

	cfg, err := squashLoadConfig(defaultConfigPath)
	if err != nil {
		return err
	}
	cfg.applyDefaults()
	if err := refuseOrderFile("squash", cfg.MigrationsDir); err != nil {
		return err
	}
	migs, err := peng.CollectMigrations(cfg.MigrationsDir)
	if err != nil {
		return err
	}
	mig, err := selectSquashedMigration(migs, *version)
	if err != nil {
		return err
	}

	fmt.Fprintln(w, "This will:")
	fmt.Fprintf(w, "  - replace all rows in peng_migrations with %s_%s\n", mig.Version, mig.Name)
	fmt.Fprintln(w, "  - store the checksum of the squashed .up.sql")
	fmt.Fprintln(w, "  - not execute the squashed migration SQL")
	if !*confirm {
		ok, err := promptForSquash(w, r)
		if err != nil {
			return err
		}
		if !ok {
			fmt.Fprintln(w, "Aborted.")
			return nil
		}
	}

	p, err := squashOpen(ctx, cfg)
	if err != nil {
		return err
	}
	defer p.Close()
	rp, ok := p.(squashReplaceProvider)
	if !ok {
		return fmt.Errorf("squash mark-applied: this dialect's Provider does not support replacing migration bookkeeping")
	}
	if err := rp.ReplaceAppliedMigrations(ctx, []peng.Migration{mig}); err != nil {
		return fmt.Errorf("squash mark-applied: replace bookkeeping: %w", err)
	}
	fmt.Fprintf(w, "\n  ✓  Recorded %s_%s as the applied baseline\n", mig.Version, mig.Name)
	return nil
}

// squashVersion is the version `squash plan` predicts and `squash
// create` writes. The versions it sees are the active migrations (which
// the squash archives) and the applied head.
func squashVersion(cmd string, plan squashPlan, explicit string) (string, error) {
	existing := make([]string, 0, len(plan.Migrations)+1)
	for _, m := range plan.Migrations {
		existing = append(existing, m.Version)
	}
	if plan.HeadVersion != "" {
		existing = append(existing, plan.HeadVersion)
	}
	return generateVersion(versionRequest{
		cmd:                cmd,
		existing:           existing,
		explicit:           explicit,
		now:                squashNow(),
		timestampAboveHead: true,
	})
}

type squashPlan struct {
	Migrations  []peng.Migration
	HeadVersion string
	Pending     int
}

func withSquashContext(ctx context.Context, fn func(*fileConfig, Provider, squashPlan) error) error {
	cfg, err := loadFileConfig(defaultConfigPath)
	if err != nil {
		return err
	}
	cfg.applyDefaults()
	if err := refuseOrderFile("squash", cfg.MigrationsDir); err != nil {
		return err
	}
	p, err := openProvider(ctx, cfg)
	if err != nil {
		return err
	}
	defer p.Close()
	plan, err := buildSquashPlan(ctx, p)
	if err != nil {
		return err
	}
	return fn(cfg, p, plan)
}

func buildSquashPlan(ctx context.Context, p Provider) (squashPlan, error) {
	statuses, err := p.Status(ctx)
	if err != nil {
		return squashPlan{}, err
	}
	plan := squashPlan{Migrations: make([]peng.Migration, 0, len(statuses))}
	for _, s := range statuses {
		plan.Migrations = append(plan.Migrations, s.Migration)
		if s.Applied {
			if s.Migration.Version > plan.HeadVersion {
				plan.HeadVersion = s.Migration.Version
			}
		} else {
			plan.Pending++
		}
	}
	return plan, nil
}

func checkSquashSafety(ctx context.Context, p Provider, cfg *fileConfig, plan squashPlan, scratchDSN string, skipDriftCheck bool) error {
	if len(plan.Migrations) == 0 {
		return fmt.Errorf("squash: no migrations found")
	}
	if plan.Pending > 0 {
		return fmt.Errorf("squash: refusing with %d pending migration(s); run `peng up` first", plan.Pending)
	}
	if skipDriftCheck {
		return nil
	}
	dp, ok := p.(driftProvider)
	if !ok {
		return fmt.Errorf("squash: this dialect's Provider does not implement Drift")
	}
	report, err := dp.Drift(ctx)
	if err != nil {
		return err
	}
	if len(report.Issues) > 0 {
		return fmt.Errorf("squash: refusing because drift was detected; run `peng drift` first")
	}
	if scratchDSN != "" {
		sdp, ok := p.(schemaDiffProvider)
		if !ok {
			return fmt.Errorf("squash: this dialect's Provider does not implement SchemaDiff")
		}
		diff, err := sdp.SchemaDiff(ctx, cfg.DatabaseURL, scratchDSN)
		if err != nil {
			return err
		}
		if diff != "" {
			return fmt.Errorf("squash: refusing because live schema differs from cumulative migrations")
		}
	}
	return nil
}

func promptForSquash(w io.Writer, r io.Reader) (bool, error) {
	fmt.Fprint(w, "\nType \"squash\" to continue: ")
	line, err := bufio.NewReader(r).ReadString('\n')
	if err != nil && strings.TrimSpace(line) == "" {
		return false, nil
	}
	return strings.TrimSpace(line) == "squash", nil
}

func squashArchiveDir(migrationsDir, override, version string) string {
	if override != "" {
		return override
	}
	return filepath.Join(migrationsDir, "archive", version)
}

func archiveMigrations(archiveDir string, migs []peng.Migration) error {
	if err := preflightArchiveMigrations(archiveDir, migs); err != nil {
		return err
	}
	if err := os.MkdirAll(archiveDir, 0o755); err != nil {
		return err
	}
	for _, m := range migs {
		for _, path := range []string{m.UpPath, m.DownPath} {
			dst := filepath.Join(archiveDir, filepath.Base(path))
			if _, err := os.Stat(dst); err == nil {
				return fmt.Errorf("%s already exists", dst)
			}
			if err := os.Rename(path, dst); err != nil {
				return fmt.Errorf("move %s to %s: %w", path, dst, err)
			}
		}
	}
	return nil
}

func preflightArchiveMigrations(archiveDir string, migs []peng.Migration) error {
	for _, m := range migs {
		for _, path := range []string{m.UpPath, m.DownPath} {
			if path == "" {
				return fmt.Errorf("migration %s_%s has an empty path", m.Version, m.Name)
			}
			if _, err := os.Stat(path); err != nil {
				return fmt.Errorf("source %s: %w", path, err)
			}
			dst := filepath.Join(archiveDir, filepath.Base(path))
			if _, err := os.Stat(dst); err == nil {
				return fmt.Errorf("%s already exists", dst)
			} else if !os.IsNotExist(err) {
				return fmt.Errorf("check %s: %w", dst, err)
			}
		}
	}
	return nil
}

func selectSquashedMigration(migs []peng.Migration, version string) (peng.Migration, error) {
	if version != "" {
		for _, m := range migs {
			if m.Version == version {
				return m, nil
			}
		}
		return peng.Migration{}, fmt.Errorf("squash mark-applied: no active migration with version %s", version)
	}
	if len(migs) != 1 {
		return peng.Migration{}, fmt.Errorf("squash mark-applied: expected exactly one active migration after squash, found %d; pass --version", len(migs))
	}
	return migs[0], nil
}

func squashDownSQL(version, name string) string {
	return fmt.Sprintf(`-- Squashed baseline migration: %s_%s
-- Down migration is intentionally not generated because dropping a full schema is destructive.
-- Fill this in manually if you need rollback support.

`, version, name)
}

func printableEmpty(s, fallback string) string {
	if s == "" {
		return fallback
	}
	return s
}

func (c *fileConfig) applyDefaults() {
	if c.MigrationsDir == "" {
		c.MigrationsDir = peng.DefaultMigrationsDir
	}
	if c.SeedsDir == "" {
		c.SeedsDir = peng.DefaultSeedsDir
	}
	if c.QueriesDir == "" {
		c.QueriesDir = peng.DefaultQueriesDir
	}
}
