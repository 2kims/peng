package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	flag "github.com/spf13/pflag"

	"github.com/2kims/peng"
	"github.com/2kims/peng/generator"
)

func runSeed(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("seed: subcommand required (create | apply | status)")
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "create":
		return runSeedCreate(ctx, rest)
	case "apply":
		return runSeedApply(ctx, rest)
	case "status":
		return runSeedStatus(ctx, rest)
	default:
		return fmt.Errorf("seed: unknown subcommand %q (expected create | apply | status)", sub)
	}
}

// ── seed create ────────────────────────────────────────────────

// sqlSeedTemplate is the body for a top-level <version>_<name>.sql
// seed. Runs inline in a peng-managed transaction; the comment
// header is just a hint to the author.
const sqlSeedTemplate = `-- Seed: %s
--
-- This file runs inside a peng-managed transaction. Return non-zero
-- (any SQL error) to abort; the seed will not be recorded as applied.
`

// goSeedRunnerTemplate is seed.go for a Go seed package. It is
// compiled into the peng-build seed-runner; the runner opens the
// pgx connection and calls Run(ctx, conn).
const goSeedRunnerTemplate = `package %s

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// Run is the seed entry point. peng's seed-runner opens a pgx
// connection from PENG_DSN and invokes Run. Return nil to mark
// the seed as applied; any error leaves the seed pending so a
// re-run can retry after the underlying issue is fixed.
//
// Tip: wrap multi-statement work in a transaction so a mid-run
// failure rolls back cleanly:
//
//	tx, err := conn.Begin(ctx)
//	if err != nil { return err }
//	defer tx.Rollback(ctx)
//	// ... your INSERTs ...
//	return tx.Commit(ctx)
func Run(ctx context.Context, conn *pgx.Conn) error {
	// TODO: insert seed data here.
	return nil
}
`

// goSeedQueryTemplate is the optional query.sql for sqlc generation
// inside a Go seed package. Users who don't need sqlc can delete it;
// `peng generate` then skips the package.
const goSeedQueryTemplate = `-- Queries used by the %s seed. Edit, then run ` + "`peng generate`" + `
-- to regenerate query.sql.go in this package. Delete this file if
-- you don't want sqlc-generated code for this seed.

-- name: Noop :exec
SELECT 1;
`

func runSeedCreate(ctx context.Context, args []string) error {
	return runSeedCreateTo(ctx, os.Stdout, args)
}

func runSeedCreateTo(ctx context.Context, w io.Writer, args []string) error {
	fs := flag.NewFlagSet("seed create", flag.ContinueOnError)
	fs.SetOutput(w)
	useGo := fs.Bool("go", false, "scaffold a Go seed package (default is a single SQL file)")
	skipGenerate := fs.Bool("skip-generate", false, "skip the sqlc generation step (write templates only)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() < 1 {
		return fmt.Errorf("seed create: name is required\nusage: peng seed create [--go] <name>")
	}
	name := fs.Arg(0)
	if !peng.MigrationNamePattern.MatchString(name) {
		return fmt.Errorf("seed create: %q is not a valid seed name (must match %s — also a valid Go identifier)", name, peng.MigrationNamePattern.String())
	}

	seedsDir, migrationsDir := resolveSeedsAndMigrationsDirs()
	if err := os.MkdirAll(seedsDir, 0o755); err != nil {
		return fmt.Errorf("create seeds dir: %w", err)
	}

	version := time.Now().UTC().Format("20060102150405")
	if *useGo {
		dialect, err := detectProjectDialect()
		if err != nil {
			return fmt.Errorf("seed create: %w", err)
		}
		return scaffoldGoSeed(ctx, w, seedsDir, migrationsDir, version, name, dialect, *skipGenerate)
	}
	return scaffoldSQLSeed(w, seedsDir, version, name)
}

func scaffoldSQLSeed(w io.Writer, seedsDir, version, name string) error {
	path := filepath.Join(seedsDir, fmt.Sprintf("%s_%s.sql", version, name))
	if _, err := os.Stat(path); err == nil {
		return fmt.Errorf("seed create: %s already exists", path)
	}
	if err := os.WriteFile(path, []byte(fmt.Sprintf(sqlSeedTemplate, name)), 0o644); err != nil {
		return err
	}
	fmt.Fprintf(w, "  ✓  Created %s\n", path)
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Edit the file, then apply with:  peng seed apply", name)
	return nil
}

// goSeedTemplateFor returns the seed.go template (a fmt format taking
// the package name) for a dialect: Run(ctx, *pgx.Conn) for Postgres,
// Run(ctx, *sql.DB) for SQLite (design decision D5).
func goSeedTemplateFor(dialect string) string {
	if dialect == peng.DialectSQLite {
		return goSeedRunnerTemplateSQLite
	}
	return goSeedRunnerTemplate
}

func scaffoldGoSeed(ctx context.Context, w io.Writer, seedsDir, migrationsDir, version, name, dialect string, skipGenerate bool) error {
	dir := filepath.Join(seedsDir, fmt.Sprintf("%s_%s", version, name))
	if _, err := os.Stat(dir); err == nil {
		return fmt.Errorf("seed create: %s already exists", dir)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create seed dir: %w", err)
	}

	seedPath := filepath.Join(dir, "seed.go")
	queryPath := filepath.Join(dir, "query.sql")
	if err := os.WriteFile(seedPath, []byte(fmt.Sprintf(goSeedTemplateFor(dialect), name)), 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(queryPath, []byte(fmt.Sprintf(goSeedQueryTemplate, name)), 0o644); err != nil {
		return err
	}
	fmt.Fprintf(w, "  ✓  Created %s\n", seedPath)
	fmt.Fprintf(w, "  ✓  Created %s\n", queryPath)

	g := generator.NewForDialect(seedsDir, migrationsDir, dialect)
	if err := g.WriteConfig(); err != nil {
		return fmt.Errorf("update sqlc config: %w", err)
	}
	fmt.Fprintln(w, "  ✓  Regenerated .peng/sqlc.yaml")

	if skipGenerate {
		fmt.Fprintln(w, "\nSkipped `sqlc generate` (--skip-generate). Run `peng generate` when ready.")
		return nil
	}
	if err := g.Run(ctx); err != nil {
		return fmt.Errorf("sqlc generate: %w", err)
	}
	fmt.Fprintf(w, "  ✓  Generated query.sql.go in %s\n", dir)
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Next steps:")
	fmt.Fprintln(w, "  1. Edit", seedPath)
	fmt.Fprintln(w, "  2. Build the seed-runner:        peng build")
	fmt.Fprintln(w, "  3. Apply the seed:               peng seed apply", name)
	return nil
}

// ── seed apply ────────────────────────────────────────────────

func runSeedApply(ctx context.Context, args []string) error {
	return runSeedApplyTo(ctx, os.Stdout, args)
}

func runSeedApplyTo(ctx context.Context, w io.Writer, args []string) error {
	fs := flag.NewFlagSet("seed apply", flag.ContinueOnError)
	fs.SetOutput(w)
	all := fs.Bool("all", false, "apply every registered seed")
	force := fs.Bool("force", false, "re-run seeds that are already applied")
	asJSON := fs.Bool("json", false, "emit results as JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}

	opts := []peng.ApplySeedOption{}
	if *force {
		opts = append(opts, peng.WithForce())
	}

	if !*all && fs.NArg() < 1 {
		return fmt.Errorf("seed apply: provide a seed name or --all")
	}
	if *all && fs.NArg() > 0 {
		return fmt.Errorf("seed apply: --all cannot be combined with a seed name")
	}

	if err := ensureSeedRunnerFresh(ctx, w); err != nil {
		return err
	}

	return withProvider(ctx, func(p Provider) error {
		if *all {
			results, err := p.ApplyAllSeeds(ctx, opts...)
			if err != nil {
				return err
			}
			return printSeedResults(w, *asJSON, results)
		}
		result, err := p.ApplySeed(ctx, fs.Arg(0), opts...)
		if err != nil {
			return err
		}
		return printSeedResults(w, *asJSON, []peng.SeedRunResult{*result})
	})
}

func printSeedResults(w io.Writer, asJSON bool, results []peng.SeedRunResult) error {
	if asJSON {
		return writeJSON(w, struct {
			Results []seedRunOut `json:"results"`
		}{Results: seedResultsToOut(results)})
	}
	appliedCount, skippedCount := 0, 0
	for _, r := range results {
		if r.Applied {
			fmt.Fprintf(w, "  ✓  %s  (%dms)\n", r.Name, r.DurationMs)
			appliedCount++
		} else {
			fmt.Fprintf(w, "  •  %s  already applied (skipped)\n", r.Name)
			skippedCount++
		}
	}
	fmt.Fprintf(w, "\nApplied %d, skipped %d.\n", appliedCount, skippedCount)
	return nil
}

// ── seed status ────────────────────────────────────────────────

func runSeedStatus(ctx context.Context, args []string) error {
	return runSeedStatusTo(ctx, os.Stdout, args)
}

func runSeedStatusTo(ctx context.Context, w io.Writer, args []string) error {
	fs := flag.NewFlagSet("seed status", flag.ContinueOnError)
	fs.SetOutput(w)
	asJSON := fs.Bool("json", false, "emit results as JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}

	return withProvider(ctx, func(p Provider) error {
		statuses, err := p.SeedStatus(ctx)
		if err != nil {
			return err
		}
		if asJSON != nil && *asJSON {
			return writeJSON(w, struct {
				Seeds []entryOut `json:"seeds"`
			}{Seeds: seedStatusesToOut(statuses)})
		}
		if len(statuses) == 0 {
			fmt.Fprintln(w, "No seeds registered.")
			return nil
		}
		fmt.Fprintln(w, "  status   version          name             applied_at")
		fmt.Fprintln(w, "  ──────   ──────────────   ──────────────   ─────────────────────")
		applied, pending := 0, 0
		for _, s := range statuses {
			marker := "•"
			at := ""
			if s.Applied {
				marker = "✓"
				at = s.AppliedAt.Format("2006-01-02 15:04:05 UTC")
				applied++
			} else {
				pending++
			}
			fmt.Fprintf(w, "  %s        %-14s   %-14s   %s\n", marker, s.Version, s.Name, at)
		}
		fmt.Fprintf(w, "\n%d seed(s) — %d applied, %d pending.\n", len(statuses), applied, pending)
		return nil
	})
}

// ── helpers ────────────────────────────────────────────────────

// ensureSeedRunnerFresh rebuilds the seed-runner binary when the
// configured seedsDir contains Go seeds and either (a) no binary
// exists yet or (b) the existing one is older than any .go file under
// seedsDir. Silent when nothing needs rebuilding; surfaces a hint when
// a rebuild is needed but `go` isn't on PATH.
func ensureSeedRunnerFresh(ctx context.Context, w io.Writer) error {
	seedsDir, _ := resolveSeedsAndMigrationsDirs()
	pengDir := filepath.Dir(seedsDir)

	seeds, err := peng.DiscoverSeeds(seedsDir)
	if err != nil {
		return err
	}
	hasGo := false
	for _, s := range seeds {
		if s.Kind == peng.SeedGo {
			hasGo = true
			break
		}
	}
	if !hasGo {
		return nil
	}

	stale, err := seedRunnerIsStale(pengDir, seedsDir)
	if err != nil {
		return err
	}
	if !stale {
		return nil
	}
	if !goAvailable() {
		return fmt.Errorf("seed-runner binary missing or stale and `go` toolchain not on PATH — run `peng build` on a Go-capable host first")
	}
	fmt.Fprintln(w, "  •  Seed-runner is stale; rebuilding…")
	return runBuildTo(ctx, w, nil)
}

func resolveSeedsAndMigrationsDirs() (seedsDir, migrationsDir string) {
	seedsDir = peng.DefaultSeedsDir
	migrationsDir = peng.DefaultMigrationsDir
	if cfg, err := loadFileConfig(defaultConfigPath); err == nil {
		if cfg.SeedsDir != "" {
			seedsDir = cfg.SeedsDir
		}
		if cfg.MigrationsDir != "" {
			migrationsDir = cfg.MigrationsDir
		}
	}
	return seedsDir, migrationsDir
}
