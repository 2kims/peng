package cli

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	flag "github.com/spf13/pflag"

	"github.com/2kims/peng"
)

// Seams for tests of `peng adopt`.
var (
	adoptLoadConfig = loadFileConfig
	adoptOpen       = openProvider
	adoptNow        = func() time.Time { return time.Now().UTC() }
)

// adoptProvider is the Provider subset `peng adopt` needs to record
// migrations as already-applied.
type adoptProvider interface {
	Provider
	MarkApplied(ctx context.Context, migs []peng.Migration, force bool) error
}

func runAdopt(ctx context.Context, args []string) error {
	return runAdoptTo(ctx, os.Stdout, os.Stdin, args)
}

// runAdoptTo handles `peng adopt`. It onboards a project that already
// uses another migration tool (golang-migrate or goose) onto peng:
//
//  1. Scan the source folder, detect the format, parse its migrations.
//  2. Bring them into .peng/migrations (import mode) — or, when the
//     folder can't be cleanly translated, dump the live schema into a
//     single *_baseline migration (baseline mode).
//  3. Record every imported/baseline migration in peng_migrations as
//     already-applied, so the existing database is untouched and a
//     fresh database can replay the files.
//
// Flags:
//
//	--mode=auto|import|baseline   auto (default) imports when possible,
//	                              else falls back to a baseline
//	--yes                         skip the confirmation prompt
//	--force                       proceed even if .peng/migrations is
//	                              non-empty or the DB already has rows
//	--version <v>                 version of the baseline (default: a
//	                              UTC timestamp; must sort above every
//	                              existing version)
func runAdoptTo(ctx context.Context, w io.Writer, r io.Reader, args []string) error {
	fs := flag.NewFlagSet("adopt", flag.ContinueOnError)
	fs.SetOutput(w)
	mode := fs.String("mode", "auto", "auto | import | baseline")
	yes := fs.Bool("yes", false, "skip the confirmation prompt")
	force := fs.Bool("force", false, "proceed even if .peng/migrations is non-empty or the database already has recorded migrations")
	explicitVersion := fs.String("version", "", "version of the baseline migration (default: a UTC timestamp; must sort above every existing version)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	switch *mode {
	case "auto", "import", "baseline":
	default:
		return fmt.Errorf("adopt: invalid --mode %q (expected auto | import | baseline)", *mode)
	}
	if err := checkVersionFlag("adopt", *explicitVersion); err != nil {
		return err
	}
	versionNotForImport := fmt.Errorf("adopt: --version applies only to a baseline; an import keeps the source's versions")
	if *explicitVersion != "" && *mode == "import" {
		return versionNotForImport
	}

	cfg, err := adoptLoadConfig(defaultConfigPath)
	if err != nil {
		return err
	}
	migDir := cfg.MigrationsDir
	if migDir == "" {
		migDir = peng.DefaultMigrationsDir
	}

	if err := refuseOrderFile("adopt", migDir); err != nil {
		return err
	}

	// "Start fresh": refuse to adopt on top of existing peng migrations
	// unless the user insists.
	existing, err := peng.CollectMigrations(migDir)
	if err != nil {
		return err
	}
	if len(existing) > 0 && !*force {
		return fmt.Errorf("adopt: %s already contains %d migration(s) — adopt expects a fresh project (re-run with --force to override)", migDir, len(existing))
	}

	source := ""
	if fs.NArg() > 0 {
		source = fs.Arg(0)
	}

	// Decide the mode and gather the migrations to write.
	chosenMode := *mode
	var migs []peng.Migration
	// The versions a baseline must follow: the peng migrations already
	// there, and the source migrations the baseline stands in for.
	seenVersions := make([]string, 0, len(existing))
	for _, m := range existing {
		seenVersions = append(seenVersions, m.Version)
	}

	if *mode != "baseline" {
		if source == "" {
			return fmt.Errorf("adopt: a source migrations directory is required (or use --mode=baseline)")
		}
		scan, err := peng.ScanSource(source)
		if err != nil {
			return err
		}
		printScanReport(w, source, scan)

		if scan.Importable() {
			if *explicitVersion != "" {
				return versionNotForImport
			}
			chosenMode = "import"
			migs = scan.Migrations
		} else {
			for _, m := range scan.Migrations {
				seenVersions = append(seenVersions, m.Version)
			}
			skipped := make([]string, 0, len(scan.Skipped))
			for _, sk := range scan.Skipped {
				skipped = append(skipped, sk.Path)
			}
			seenVersions = append(seenVersions, versionsOfFiles(skipped)...)
			if *mode == "import" {
				return fmt.Errorf("adopt: %s is not cleanly importable (see report above) — fix the flagged files or use --mode=baseline", source)
			}
			fmt.Fprintln(w, "\nNot cleanly importable — falling back to a schema-dump baseline.")
			chosenMode = "baseline"
		}
	}

	p, err := adoptOpen(ctx, cfg)
	if err != nil {
		return err
	}
	defer p.Close()

	ap, ok := p.(adoptProvider)
	if !ok {
		return fmt.Errorf("adopt: this dialect's Provider does not support adoption")
	}

	if chosenMode == "baseline" {
		if err := checkBaselineAdoptSupported(p, cfg, *mode); err != nil {
			return err
		}
		// Without --force, MarkApplied refuses a database that records
		// any migration, so the baseline cannot land below a recorded
		// row. Only --force reads the rows here, before the prompt: on
		// Postgres reading them creates the bookkeeping tables and waits
		// for the lock.
		var recorded []string
		if *force {
			if recorded, err = recordedVersions(ctx, p); err != nil {
				return err
			}
		}
		version, err := generateVersion(versionRequest{
			cmd:      "adopt",
			existing: append(seenVersions, recorded...),
			explicit: *explicitVersion,
			now:      adoptNow(),
		})
		if err != nil {
			return err
		}
		dp, ok := p.(schemaDumpProvider)
		if !ok {
			return fmt.Errorf("adopt: this dialect's Provider does not implement SchemaDump (needed for a baseline)")
		}
		snap, err := dp.SchemaDump(ctx, cfg.DatabaseURL)
		if err != nil {
			return fmt.Errorf("adopt: dump live schema: %w", err)
		}
		upSQL, err := wrapBaseline("adopt", p, snap.SQL)
		if err != nil {
			return err
		}
		migs = []peng.Migration{{
			Version: version,
			Name:    "baseline",
			UpSQL:   upSQL,
			DownSQL: "-- baseline snapshot; no down migration\n",
		}}
	}

	// Preview + confirm.
	fmt.Fprintf(w, "\nAbout to adopt via %s mode:\n", chosenMode)
	fmt.Fprintf(w, "  • write %d migration(s) to %s\n", len(migs), migDir)
	fmt.Fprintf(w, "  • record them as already-applied in the database (no SQL is executed against it)\n")
	if !*yes {
		fmt.Fprintf(w, "\nProceed? [y/N]: ")
		line, _ := bufio.NewReader(r).ReadString('\n')
		switch strings.ToLower(strings.TrimSpace(line)) {
		case "y", "yes":
		default:
			fmt.Fprintln(w, "Aborted.")
			return nil
		}
	}
	fmt.Fprintln(w)

	// Without --force MarkApplied refuses a database that records any
	// migration: find that out before writing files it would leave behind.
	// (Read after the prompt: on Postgres it creates the bookkeeping
	// tables, as MarkApplied would.)
	if !*force {
		recorded, err := recordedVersions(ctx, p)
		if err != nil {
			return err
		}
		if len(recorded) > 0 {
			return fmt.Errorf("adopt: the database already records %d migration(s); nothing was written (re-run with --force to add anyway)", len(recorded))
		}
	}

	// Write files, then backfill bookkeeping. A baseline never replaces a
	// file already there.
	write := peng.WriteMigrationPair
	if chosenMode == "baseline" {
		write = writeNewMigrationPair
	}
	for _, m := range migs {
		written, err := write(migDir, m)
		if err != nil {
			return fmt.Errorf("adopt: write %s_%s: %w", m.Version, m.Name, err)
		}
		fmt.Fprintf(w, "  ✓  %s_%s\n", written.Version, written.Name)
	}

	if err := ap.MarkApplied(ctx, migs, *force); err != nil {
		return fmt.Errorf("adopt: record migrations as applied: %w", err)
	}

	fmt.Fprintf(w, "\nAdopted %d migration(s) via %s mode.\n", len(migs), chosenMode)
	fmt.Fprintln(w, "Your existing database was left untouched; `peng up` is now a no-op.")
	fmt.Fprintln(w, "Next: run `peng status` to confirm, and `peng drift` to verify checksums.")
	return nil
}

// checkBaselineAdoptSupported rejects baseline adoption (D10) for any
// dialect but Postgres. The dialect comes from the provider's
// peng.Describer, falling back to the configured one.
func checkBaselineAdoptSupported(p Provider, cfg *fileConfig, requestedMode string) error {
	dialect := cfg.Dialect
	if d, ok := p.(peng.Describer); ok {
		dialect = d.Dialect()
	}
	if dialect == peng.DialectPostgres {
		return nil
	}
	if requestedMode == "baseline" {
		return fmt.Errorf("adopt: --mode=baseline is only supported for postgres (this project's dialect is %s); use --mode=import with a golang-migrate or goose migrations folder", dialect)
	}
	return fmt.Errorf("adopt: the source folder is not cleanly importable and the schema-dump baseline fallback is only supported for postgres (this project's dialect is %s); fix the flagged files (see report above) and re-run with --mode=import", dialect)
}

// printScanReport prints the detected format and any skipped files.
func printScanReport(w io.Writer, source string, scan *peng.AdoptScan) {
	fmt.Fprintf(w, "Scanned %s\n", source)
	fmt.Fprintf(w, "  format:     %s\n", scan.Format)
	fmt.Fprintf(w, "  migrations: %d\n", len(scan.Migrations))
	if len(scan.Skipped) == 0 {
		return
	}
	fmt.Fprintln(w, "  notes:")
	for _, s := range scan.Skipped {
		marker := "•"
		if s.Fatal {
			marker = "✗"
		}
		fmt.Fprintf(w, "    %s %s\n", marker, s.Reason)
	}
}

// recordedVersions lists the versions the database records as applied:
// the applied ones Status reports, plus orphaned rows (applied, but with
// no file) when the provider reports drift. A generated --version must
// sort above all of them, or the baseline collides with a recorded row
// or lands below the head `up` compares against.
func recordedVersions(ctx context.Context, p Provider) ([]string, error) {
	statuses, err := p.Status(ctx)
	if err != nil {
		return nil, fmt.Errorf("adopt: read applied migrations: %w", err)
	}
	var out []string
	for _, s := range statuses {
		if s.Applied {
			out = append(out, s.Migration.Version)
		}
	}
	if dp, ok := p.(driftProvider); ok {
		rep, err := dp.Drift(ctx)
		if err != nil {
			return nil, fmt.Errorf("adopt: read applied migrations: %w", err)
		}
		for _, is := range rep.Issues {
			if is.Kind == peng.DriftOrphaned {
				out = append(out, is.Version)
			}
		}
	}
	return out, nil
}
