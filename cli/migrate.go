package cli

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"strings"

	flag "github.com/spf13/pflag"

	"github.com/2kims/peng"
)

// withProvider opens the peng.yaml config and the dialect-specific
// Provider, then runs fn. The Provider's Close (which closes any
// underlying pool / handle) runs on return.
func withProvider(ctx context.Context, fn func(Provider) error) error {
	cfg, err := loadFileConfig(defaultConfigPath)
	if err != nil {
		return err
	}
	p, err := openProvider(ctx, cfg)
	if err != nil {
		return err
	}
	defer p.Close()
	return fn(p)
}

func runUp(ctx context.Context, args []string) error {
	return runUpTo(ctx, os.Stdout, os.Stdin, args)
}

// runUpTo handles `peng up`. By default it previews pending
// migrations (each one's up.sql verbatim), prompts y/N, then applies
// on confirmation. The preview step doesn't need a scratch database;
// it only uses the live connection that's needed anyway to determine
// what's pending. Suitable for human-driven operation.
//
// Flags:
//
//	--no-preview        skip preview + prompt; apply immediately (CI/scripts)
//	--json              emit results as JSON; implies --no-preview
//	--diff              preview as a synthesized schema diff instead of
//	                    raw SQL; requires --scratch-dsn
//	--scratch-dsn=<dsn> empty database used to compute the diff
//	--dev               also apply migrations not in the order file yet
func runUpTo(ctx context.Context, w io.Writer, r io.Reader, args []string) error {
	fs := flag.NewFlagSet("up", flag.ContinueOnError)
	fs.SetOutput(w)
	asJSON := fs.Bool("json", false, "emit results as JSON (implies --no-preview)")
	noPreview := fs.Bool("no-preview", false, "skip preview + confirmation; apply immediately (CI/scripts)")
	useDiff := fs.Bool("diff", false, "preview as a synthesized schema diff (before/after) instead of raw SQL")
	scratchDSN := fs.String("scratch-dsn", "", "explicit scratch DB DSN for --diff; if omitted, peng creates and drops a temporary scratch DB on the same server (requires CREATEDB privilege)")
	dev := fs.Bool("dev", false, "development database: also apply migrations that are not in the migration order file yet")
	guards := addUpGuardFlags(fs, true)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := guards.validate(); err != nil {
		return err
	}

	skipInteractive := *asJSON || *noPreview
	if *useDiff && skipInteractive {
		return fmt.Errorf("up: --diff is incompatible with --no-preview / --json (it's a preview format)")
	}

	return withProvider(ctx, func(p Provider) error {
		if err := guards.apply(p); err != nil {
			return err
		}
		if !skipInteractive {
			// Up checks this too; fail before the preview asks.
			if err := checkUp(ctx, p, *dev); err != nil {
				return err
			}
		}
		var late []string
		if *dev {
			var err error
			if late, err = lateWarnings(ctx, p); err != nil {
				return err
			}
			if !skipInteractive {
				// Show them before the preview asks.
				for _, msg := range late {
					fmt.Fprintf(w, "  ⚠  %s\n", msg)
				}
				late = nil
			}
		}
		// With nothing pending the preview stops before Up, but --newer
		// and --checksum-changed are checked by Up: run it, applying
		// nothing, so they still fire.
		nothingPending := false
		if !skipInteractive && guards.checkedByUp() {
			n, err := pendingCount(ctx, p)
			if err != nil {
				return err
			}
			nothingPending = n == 0
		}
		if !skipInteractive && !nothingPending {
			if *useDiff {
				ok, err := diffPreviewAndConfirm(ctx, p, w, r, *scratchDSN)
				if err != nil {
					return err
				}
				if !ok {
					return nil
				}
			} else {
				ok, err := previewAndConfirm(ctx, p, w, r)
				if err != nil {
					return err
				}
				if !ok {
					return nil
				}
			}
		}

		applied, runErr := up(ctx, p, *dev)
		guards.warnings = append(guards.warnings, late...)
		if *asJSON {
			// The JSON carries the error for the caller; returning it
			// too makes the process exit 1 when a migration fails.
			if err := writeJSON(w, struct {
				Applied  []migrationOut `json:"applied"`
				Error    string         `json:"error,omitempty"`
				Warnings []string       `json:"warnings,omitempty"`
			}{
				Applied:  migrationsToOut(applied),
				Error:    errString(runErr),
				Warnings: guards.warnings,
			}); err != nil {
				return err
			}
			return runErr
		}
		for _, msg := range guards.warnings {
			fmt.Fprintf(w, "  ⚠  %s\n", msg)
		}
		for _, m := range applied {
			fmt.Fprintf(w, "  ✓  %s_%s\n", m.Version, m.Name)
		}
		if runErr != nil {
			return runErr
		}
		switch len(applied) {
		case 0:
			if skipInteractive || nothingPending {
				fmt.Fprintln(w, "No pending migrations.")
			}
			// interactive path already printed "No pending migrations" in previewAndConfirm
		default:
			fmt.Fprintf(w, "\nApplied %d migration(s).\n", len(applied))
		}
		return nil
	})
}

// pendingCount is the number of migrations Status reports not applied.
func pendingCount(ctx context.Context, p Provider) (int, error) {
	statuses, err := p.Status(ctx)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, s := range statuses {
		if !s.Applied {
			n++
		}
	}
	return n, nil
}

// previewAndConfirm shows the pending migrations' raw up.sql and
// prompts y/N. Returns (true, nil) when the user confirms; (false,
// nil) when there's nothing to apply OR the user declines. Errors
// propagate from Status only.
func previewAndConfirm(ctx context.Context, p Provider, w io.Writer, r io.Reader) (bool, error) {
	statuses, err := p.Status(ctx)
	if err != nil {
		return false, err
	}
	var pending []peng.MigrationStatus
	for _, s := range statuses {
		if !s.Applied {
			pending = append(pending, s)
		}
	}
	if len(pending) == 0 {
		fmt.Fprintln(w, "✓  No pending migrations.")
		return false, nil
	}

	fmt.Fprintf(w, "%d pending migration(s):\n\n", len(pending))
	for _, m := range pending {
		printMigrationPreview(w, m)
	}

	fmt.Fprintf(w, "Apply these %d migration(s)? [y/N]: ", len(pending))
	line, _ := bufio.NewReader(r).ReadString('\n')
	ans := strings.ToLower(strings.TrimSpace(line))
	if ans != "y" && ans != "yes" {
		fmt.Fprintln(w, "Aborted.")
		return false, nil
	}
	fmt.Fprintln(w)
	return true, nil
}

// diffPreviewAndConfirm renders a synthesized before/after schema
// diff via the provider's SchemaPreview, then prompts y/N. When
// scratchDSN is empty, the provider's peng.Scratcher creates a
// temporary database next to the live DB (Postgres: on the same
// server) and drops it on return.
func diffPreviewAndConfirm(ctx context.Context, p Provider, w io.Writer, r io.Reader, scratchDSN string) (bool, error) {
	pp, ok := p.(schemaPreviewProvider)
	if !ok {
		return false, fmt.Errorf("up --diff: this dialect's Provider does not implement SchemaPreview")
	}
	cfg, err := loadFileConfig(defaultConfigPath)
	if err != nil {
		return false, err
	}

	render := func(scratch string) (bool, error) {
		diff, err := pp.SchemaPreview(ctx, cfg.DatabaseURL, scratch)
		if err != nil {
			return false, err
		}
		if diff == "" {
			fmt.Fprintln(w, "✓  No pending migrations would change the schema.")
			return false, nil
		}
		fmt.Fprintln(w, diff)
		fmt.Fprint(w, "Apply pending migrations? [y/N]: ")
		line, _ := bufio.NewReader(r).ReadString('\n')
		ans := strings.ToLower(strings.TrimSpace(line))
		if ans != "y" && ans != "yes" {
			fmt.Fprintln(w, "Aborted.")
			return false, nil
		}
		fmt.Fprintln(w)
		return true, nil
	}

	if scratchDSN != "" {
		return render(scratchDSN)
	}

	// Auto-create scratch on the same server as live. Check the
	// capability first so the progress line isn't printed for a
	// provider that can't make one.
	if _, ok := p.(peng.Scratcher); !ok {
		return false, fmt.Errorf("up --diff: this dialect's Provider cannot create a temporary scratch database (no peng.Scratcher); pass --scratch-dsn explicitly")
	}
	fmt.Fprintln(w, "→  Creating temporary scratch database on the same server...")
	var confirmed bool
	err = withProviderScratch(ctx, "up --diff", p, cfg.DatabaseURL, func(scratch string) error {
		var inner error
		confirmed, inner = render(scratch)
		return inner
	})
	return confirmed, err
}

const previewRule = "────────────────────────────────────────────────────────────"

func printMigrationPreview(w io.Writer, m peng.MigrationStatus) {
	fmt.Fprintln(w, previewRule)
	fmt.Fprintf(w, "  %s_%s\n", m.Migration.Version, m.Migration.Name)
	fmt.Fprintln(w, previewRule)
	fmt.Fprintln(w, indentBlock(m.Migration.UpSQL, "  "))
}

func indentBlock(s, indent string) string {
	trimmed := strings.TrimRight(s, "\n")
	if trimmed == "" {
		return indent + "(empty)"
	}
	lines := strings.Split(trimmed, "\n")
	for i := range lines {
		lines[i] = indent + lines[i]
	}
	return strings.Join(lines, "\n")
}

func runDown(ctx context.Context, args []string) error {
	return runDownTo(ctx, os.Stdout, args)
}

func runDownTo(ctx context.Context, w io.Writer, args []string) error {
	fs := flag.NewFlagSet("down", flag.ContinueOnError)
	fs.SetOutput(w)
	asJSON := fs.Bool("json", false, "emit results as JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}

	return withProvider(ctx, func(p Provider) error {
		reverted, runErr := p.Down(ctx)
		if *asJSON {
			var out *migrationOut
			if reverted != nil {
				m := migrationToOut(*reverted)
				out = &m
			}
			if err := writeJSON(w, struct {
				Reverted *migrationOut `json:"reverted"`
				Error    string        `json:"error,omitempty"`
			}{Reverted: out, Error: errString(runErr)}); err != nil {
				return err
			}
			return runErr
		}
		if runErr != nil {
			return runErr
		}
		if reverted == nil {
			fmt.Fprintln(w, "Nothing to revert.")
			return nil
		}
		fmt.Fprintf(w, "  ✓  Reverted %s_%s\n", reverted.Version, reverted.Name)
		return nil
	})
}

func runStatus(ctx context.Context, args []string) error {
	return runStatusTo(ctx, os.Stdout, args)
}

func runStatusTo(ctx context.Context, w io.Writer, args []string) error {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	fs.SetOutput(w)
	asJSON := fs.Bool("json", false, "emit results as JSON")
	guards := addUpGuardFlags(fs, false)
	if err := fs.Parse(args); err != nil {
		return err
	}

	return withProvider(ctx, func(p Provider) error {
		if err := guards.apply(p); err != nil {
			return err
		}
		statuses, err := p.Status(ctx)
		if err != nil {
			return err
		}
		if *asJSON {
			return writeJSON(w, struct {
				Migrations []entryOut `json:"migrations"`
			}{Migrations: statusesToOut(statuses)})
		}
		if len(statuses) == 0 {
			fmt.Fprintln(w, "No migrations.")
			return nil
		}
		fmt.Fprintln(w, "  status   version              name                            flags")
		fmt.Fprintln(w, "  ──────   ──────────────────   ────────────────────────────   ──────────────")
		applied, pending, drifted := 0, 0, 0
		for _, s := range statuses {
			marker := "•"
			if s.Applied {
				marker = "✓"
				applied++
			} else {
				pending++
			}
			flags := ""
			if s.ChecksumChanged {
				flags = "⚠ checksum_changed"
				drifted++
			}
			if s.OutOfOrder {
				flags = "⊘ out_of_order"
				drifted++
			}
			if s.Unordered {
				flags = strings.TrimSpace(flags + " ◌ not in the order file")
			}
			fmt.Fprintf(w, "  %s        %-18s   %-30s   %s\n", marker, s.Migration.Version, s.Migration.Name, flags)
		}
		fmt.Fprintf(w, "\n%d migration(s) — %d applied, %d pending", len(statuses), applied, pending)
		if drifted > 0 {
			fmt.Fprintf(w, ", %d with drift (run `peng drift` for details)", drifted)
		}
		fmt.Fprintln(w, ".")
		return nil
	})
}

// runRedo reverts the most recent migration and reapplies it.
func runRedo(ctx context.Context, args []string) error {
	return runRedoTo(ctx, os.Stdout, args)
}

func runRedoTo(ctx context.Context, w io.Writer, args []string) error {
	fs := flag.NewFlagSet("redo", flag.ContinueOnError)
	fs.SetOutput(w)
	dev := fs.Bool("dev", false, "development database: also apply migrations that are not in the migration order file yet")
	if err := fs.Parse(args); err != nil {
		return err
	}

	return withProvider(ctx, func(p Provider) error {
		// Up refuses a database or directory that does not match the order
		// file; find out before reverting.
		if err := checkUp(ctx, p, *dev); err != nil {
			return fmt.Errorf("redo: %w", err)
		}
		reverted, err := p.Down(ctx)
		if err != nil {
			return fmt.Errorf("revert step of redo: %w", err)
		}
		if reverted == nil {
			fmt.Fprintln(w, "Nothing to redo (no migrations applied).")
			return nil
		}
		fmt.Fprintf(w, "  ↩  Reverted %s_%s\n", reverted.Version, reverted.Name)

		applied, err := up(ctx, p, *dev)
		if err != nil {
			return fmt.Errorf("reapply step of redo: %w", err)
		}
		for _, m := range applied {
			fmt.Fprintf(w, "  ✓  Reapplied %s_%s\n", m.Version, m.Name)
		}
		return nil
	})
}

// runReset reverts every applied migration in turn.
func runReset(ctx context.Context, args []string) error {
	return runResetTo(ctx, os.Stdout, args)
}

func runResetTo(ctx context.Context, w io.Writer, args []string) error {
	fs := flag.NewFlagSet("reset", flag.ContinueOnError)
	fs.SetOutput(w)
	if err := fs.Parse(args); err != nil {
		return err
	}

	return withProvider(ctx, func(p Provider) error {
		count := 0
		for {
			m, err := p.Down(ctx)
			if err != nil {
				return err
			}
			if m == nil {
				break
			}
			fmt.Fprintf(w, "  ✓  Reverted %s_%s\n", m.Version, m.Name)
			count++
		}
		fmt.Fprintf(w, "\nReverted %d migration(s).\n", count)
		return nil
	})
}
