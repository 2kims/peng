package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"

	flag "github.com/spf13/pflag"

	"github.com/2kims/peng"
)

const defaultSchemaPath = "peng/schema.sql"

// Seams for tests of the schema subcommands.
var (
	schemaLoadConfig = loadFileConfig
	schemaOpen       = openProvider
)

// schemaDumpProvider is the Provider subset that schema dump uses.
type schemaDumpProvider interface {
	Provider
	SchemaDump(ctx context.Context, dsn string) (*peng.Snapshot, error)
}

// schemaApplyProvider is the Provider subset that schema apply uses.
type schemaApplyProvider interface {
	Provider
	SchemaApply(ctx context.Context, snap *peng.Snapshot) error
}

// schemaDiffProvider is the Provider subset that schema diff uses.
type schemaDiffProvider interface {
	Provider
	SchemaDiff(ctx context.Context, liveDSN, scratchDSN string) (string, error)
}

// schemaPreviewProvider is the Provider subset that schema preview uses.
type schemaPreviewProvider interface {
	Provider
	SchemaPreview(ctx context.Context, liveDSN, scratchDSN string) (string, error)
}

func runSchema(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("schema: subcommand required (dump | apply | diff | preview)")
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "dump":
		return runSchemaDump(ctx, rest)
	case "apply":
		return runSchemaApply(ctx, rest)
	case "diff":
		return runSchemaDiff(ctx, rest)
	case "preview":
		return runSchemaPreview(ctx, rest)
	default:
		return fmt.Errorf("schema: unknown subcommand %q (expected dump | apply | diff | preview)", sub)
	}
}

func runSchemaDump(ctx context.Context, args []string) error {
	return runSchemaDumpTo(ctx, os.Stdout, args)
}

func runSchemaDumpTo(ctx context.Context, w io.Writer, args []string) error {
	fs := flag.NewFlagSet("schema dump", flag.ContinueOnError)
	fs.SetOutput(w)
	output := fs.String("output", defaultSchemaPath, "path to write the snapshot")
	if err := fs.Parse(args); err != nil {
		return err
	}

	cfg, err := loadFileConfig(defaultConfigPath)
	if err != nil {
		return err
	}
	p, err := openProvider(ctx, cfg)
	if err != nil {
		return err
	}
	defer p.Close()

	dp, ok := p.(schemaDumpProvider)
	if !ok {
		return fmt.Errorf("schema dump: this dialect's Provider does not implement SchemaDump")
	}
	snap, err := dp.SchemaDump(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}

	if err := os.MkdirAll(filepath.Dir(*output), 0o755); err != nil {
		return fmt.Errorf("create snapshot dir: %w", err)
	}
	if err := snap.WriteTo(*output); err != nil {
		return fmt.Errorf("write snapshot: %w", err)
	}

	fmt.Fprintf(w, "  ✓  Wrote %s\n", *output)
	fmt.Fprintf(w, "     dialect: %s\n", snap.Dialect)
	fmt.Fprintf(w, "     head:    %s\n", snap.HeadVersion)
	fmt.Fprintf(w, "     size:    %d bytes\n", len(snap.SQL))
	return nil
}

func runSchemaDiff(ctx context.Context, args []string) error {
	return runSchemaDiffTo(ctx, os.Stdout, args)
}

func runSchemaDiffTo(ctx context.Context, w io.Writer, args []string) error {
	fs := flag.NewFlagSet("schema diff", flag.ContinueOnError)
	fs.SetOutput(w)
	liveDSN := fs.String("live-dsn", "", "DSN of the live database (defaults to peng.yaml's database_url)")
	scratchDSN := fs.String("scratch-dsn", "", "DSN of an empty scratch database to apply migrations against")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *scratchDSN == "" {
		return fmt.Errorf("schema diff: --scratch-dsn is required (point at an empty database; peng does not create or drop it)")
	}

	cfg, err := loadFileConfig(defaultConfigPath)
	if err != nil {
		return err
	}
	live, err := effectiveLiveDSN(cfg, *liveDSN)
	if err != nil {
		return err
	}

	p, err := openProvider(ctx, cfg)
	if err != nil {
		return err
	}
	defer p.Close()

	dp, ok := p.(schemaDiffProvider)
	if !ok {
		return fmt.Errorf("schema diff: this dialect's Provider does not implement SchemaDiff")
	}
	diff, err := dp.SchemaDiff(ctx, live, *scratchDSN)
	if err != nil {
		return err
	}
	if diff == "" {
		fmt.Fprintln(w, "✓  No schema drift between live and migrations.")
		return nil
	}
	fmt.Fprint(w, diff)
	// Non-zero exit so CI can gate on drift.
	return fmt.Errorf("schema drift detected — live differs from cumulative migrations")
}

func runSchemaPreview(ctx context.Context, args []string) error {
	return runSchemaPreviewTo(ctx, os.Stdout, args)
}

func runSchemaPreviewTo(ctx context.Context, w io.Writer, args []string) error {
	fs := flag.NewFlagSet("schema preview", flag.ContinueOnError)
	fs.SetOutput(w)
	liveDSN := fs.String("live-dsn", "", "DSN of the live database (defaults to peng.yaml's database_url)")
	scratchDSN := fs.String("scratch-dsn", "", "DSN of an empty scratch database where the simulation runs (when omitted: peng auto-creates and drops a temporary scratch DB on the same server, requires CREATEDB)")
	if err := fs.Parse(args); err != nil {
		return err
	}

	cfg, err := schemaLoadConfig(defaultConfigPath)
	if err != nil {
		return err
	}
	live, err := effectiveLiveDSN(cfg, *liveDSN)
	if err != nil {
		return err
	}

	p, err := schemaOpen(ctx, cfg)
	if err != nil {
		return err
	}
	defer p.Close()

	pp, ok := p.(schemaPreviewProvider)
	if !ok {
		return fmt.Errorf("schema preview: this dialect's Provider does not implement SchemaPreview")
	}

	// Run the actual preview against `scratch`. Factored out so the
	// auto-scratch branch below can wrap it.
	render := func(scratch string) error {
		diff, err := pp.SchemaPreview(ctx, live, scratch)
		if err != nil {
			return err
		}
		if diff == "" {
			fmt.Fprintln(w, "✓  No pending migrations would change the schema.")
			return nil
		}
		fmt.Fprint(w, diff)
		return nil
	}

	if *scratchDSN != "" {
		return render(*scratchDSN)
	}
	// Let the provider create a temporary scratch database next to
	// live (Postgres: on the same server). Matches what `peng up
	// --diff` does when --scratch-dsn is omitted; this lets
	// `peng-tui`'s Diff Preview pane work without the user having to
	// configure a scratch DSN up front.
	//
	// The scratch is made next to the same live database SchemaPreview
	// reads, so --live-dsn picks the server for both.
	return withProviderScratch(ctx, "schema preview", p, live, render)
}

// effectiveLiveDSN returns the live database for schema diff/preview:
// the --live-dsn flag when set (normalized like peng.yaml's URL for
// dialects that need it, relative to the working directory), else
// cfg.DatabaseURL, which loadFileConfig has already normalized.
func effectiveLiveDSN(cfg *fileConfig, flagDSN string) (string, error) {
	if flagDSN == "" {
		return cfg.DatabaseURL, nil
	}
	dsn, err := normalizeDatabaseURL(cfg.Dialect, flagDSN, "")
	if err != nil {
		return "", fmt.Errorf("--live-dsn: %w", err)
	}
	return dsn, nil
}

func runSchemaApply(ctx context.Context, args []string) error {
	return runSchemaApplyTo(ctx, os.Stdout, args)
}

func runSchemaApplyTo(ctx context.Context, w io.Writer, args []string) error {
	fs := flag.NewFlagSet("schema apply", flag.ContinueOnError)
	fs.SetOutput(w)
	input := fs.String("file", defaultSchemaPath, "snapshot file to apply")
	if err := fs.Parse(args); err != nil {
		return err
	}

	snap, err := peng.ReadSnapshot(*input)
	if err != nil {
		return fmt.Errorf("read snapshot: %w", err)
	}

	return withProvider(ctx, func(p Provider) error {
		ap, ok := p.(schemaApplyProvider)
		if !ok {
			return fmt.Errorf("schema apply: this dialect's Provider does not implement SchemaApply")
		}
		if err := ap.SchemaApply(ctx, snap); err != nil {
			return err
		}
		fmt.Fprintf(w, "  ✓  Applied snapshot %s\n", *input)
		fmt.Fprintf(w, "     dialect: %s\n", snap.Dialect)
		fmt.Fprintf(w, "     head:    %s\n", snap.HeadVersion)
		fmt.Fprintln(w, "     Migrations up to head recorded as applied (empty checksums = snapshot-applied)")
		return nil
	})
}
