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
func runAdoptTo(ctx context.Context, w io.Writer, r io.Reader, args []string) error {
	fs := flag.NewFlagSet("adopt", flag.ContinueOnError)
	fs.SetOutput(w)
	mode := fs.String("mode", "auto", "auto | import | baseline")
	yes := fs.Bool("yes", false, "skip the confirmation prompt")
	force := fs.Bool("force", false, "proceed even if .peng/migrations is non-empty or the database already has recorded migrations")
	if err := fs.Parse(args); err != nil {
		return err
	}
	switch *mode {
	case "auto", "import", "baseline":
	default:
		return fmt.Errorf("adopt: invalid --mode %q (expected auto | import | baseline)", *mode)
	}

	cfg, err := loadFileConfig(defaultConfigPath)
	if err != nil {
		return err
	}
	migDir := cfg.MigrationsDir
	if migDir == "" {
		migDir = peng.DefaultMigrationsDir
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
			chosenMode = "import"
			migs = scan.Migrations
		} else {
			if *mode == "import" {
				return fmt.Errorf("adopt: %s is not cleanly importable (see report above) — fix the flagged files or use --mode=baseline", source)
			}
			fmt.Fprintln(w, "\nNot cleanly importable — falling back to a schema-dump baseline.")
			chosenMode = "baseline"
		}
	}

	p, err := openProvider(ctx, cfg)
	if err != nil {
		return err
	}
	defer p.Close()

	ap, ok := p.(adoptProvider)
	if !ok {
		return fmt.Errorf("adopt: this dialect's Provider does not support adoption")
	}

	if chosenMode == "baseline" {
		dp, ok := p.(schemaDumpProvider)
		if !ok {
			return fmt.Errorf("adopt: this dialect's Provider does not implement SchemaDump (needed for a baseline)")
		}
		snap, err := dp.SchemaDump(ctx, cfg.DatabaseURL)
		if err != nil {
			return fmt.Errorf("adopt: dump live schema: %w", err)
		}
		version := time.Now().UTC().Format("20060102150405")
		migs = []peng.Migration{{
			Version: version,
			Name:    "baseline",
			UpSQL:   baselineUpSQL(snap.SQL),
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

	// Write files, then backfill bookkeeping.
	for _, m := range migs {
		written, err := peng.WriteMigrationPair(migDir, m)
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

// baselineUpSQL wraps a pg_dump schema body for use as a replayable
// peng migration. pg_dump resets search_path to ” (a hardening
// default), which would break the unqualified `INSERT INTO
// peng_migrations` that runs in the same transaction when this
// baseline is later replayed on a fresh database via `peng up`.
// Appending an explicit reset restores it. (During adoption itself no
// SQL is executed, so this only matters for fresh-DB replays.)
func baselineUpSQL(dump string) string {
	dump = strings.TrimRight(dump, "\n")
	return dump + "\n\n-- peng: restore search_path so replay bookkeeping resolves.\nSET search_path TO public;\n"
}
