package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	flag "github.com/spf13/pflag"

	"github.com/2kims/peng"
)

// schemaModelProvider is the cli.Provider subset needed by `peng tui`.
// Postgres satisfies it via pg.Provider.SchemaModel.
type schemaModelProvider interface {
	Provider
	SchemaModel(ctx context.Context) (*peng.Schema, error)
}

func runTUI(ctx context.Context, args []string) error {
	return runTUITo(ctx, os.Stdout, args)
}

func runTUITo(ctx context.Context, w io.Writer, args []string) error {
	fs := flag.NewFlagSet("tui", flag.ContinueOnError)
	fs.SetOutput(w)
	format := fs.String("format", "auto", "output format: auto | ascii | json | tui (auto = tui if peng-tui is installed, else ascii)")
	if err := fs.Parse(args); err != nil {
		return err
	}

	// Re-load the config here (in addition to withProvider's internal
	// load) so we can pass the resolved DSN to peng-tui for its
	// query-execution pane. The loadFileConfig call is cheap (just a
	// YAML parse) so the duplicate isn't worth refactoring around.
	cfg, err := loadFileConfig(defaultConfigPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			fmt.Fprintln(w, "No peng.yaml found. Run `peng init` to set up peng in this directory.")
			fmt.Fprintln(w)
			printHelp()
			return nil
		}
		return err
	}

	return withProvider(ctx, func(p Provider) error {
		mp, ok := p.(schemaModelProvider)
		if !ok {
			return fmt.Errorf("tui: this dialect's Provider does not implement SchemaModel")
		}
		schema, err := mp.SchemaModel(ctx)
		if err != nil {
			return err
		}

		chosen := *format
		if chosen == "auto" {
			if _, err := findPengTUI(); err == nil {
				chosen = "tui"
			} else {
				chosen = "ascii"
			}
		}

		switch chosen {
		case "json":
			return writeSchemaJSON(w, schema)
		case "ascii":
			return writeSchemaASCII(w, schema)
		case "tui":
			return runPengTUIBinary(ctx, w, schema, cfg.DatabaseURL)
		default:
			return fmt.Errorf("tui: unknown format %q (expected auto | ascii | json | tui)", chosen)
		}
	})
}

func writeSchemaJSON(w io.Writer, s *peng.Schema) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(s)
}

// runPengTUIBinary invokes the bundled peng-tui binary, passing the
// schema via a temp-file `--schema` flag (see below for why) and the
// connection string via the PENG_DATABASE_URL env var (peng-tui
// uses this to execute queries from its editor pane). If peng-tui
// is not on PATH (or next to the peng binary), prints a hint and
// falls back to ASCII output.
func runPengTUIBinary(ctx context.Context, w io.Writer, schema *peng.Schema, dbURL string) error {
	tuiPath, err := findPengTUI()
	if err != nil {
		fmt.Fprintln(w, "peng-tui (the TUI companion) was not found.")
		fmt.Fprintln(w, "Install via the bundled release archive or `cargo install peng-tui`.")
		fmt.Fprintln(w, "Falling back to static ASCII output:")
		fmt.Fprintln(w)
		return writeSchemaASCII(w, schema)
	}

	// Stage the schema in a temp file and pass `--schema PATH` instead
	// of piping JSON to stdin. crossterm's /dev/tty fallback for keyboard
	// input is unreliable when stdin is a pipe on some macOS terminals
	// (surfaces as "Failed to initialize input reader"); keeping stdin
	// free as a TTY is the structural fix.
	schemaFile, err := os.CreateTemp("", "peng-schema-*.json")
	if err != nil {
		return fmt.Errorf("peng-tui schema tempfile: %w", err)
	}
	defer os.Remove(schemaFile.Name())
	if err := json.NewEncoder(schemaFile).Encode(schema); err != nil {
		schemaFile.Close()
		return fmt.Errorf("write schema to %s: %w", schemaFile.Name(), err)
	}
	if err := schemaFile.Close(); err != nil {
		return fmt.Errorf("close schema tempfile: %w", err)
	}

	cmd := exec.CommandContext(ctx, tuiPath, "--schema", schemaFile.Name())
	// Inherit ALL three std streams so peng-tui has a real TTY for
	// crossterm's input reader.
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	// Pass the resolved DB URL via a dedicated env var so peng-tui's
	// query editor knows where to connect. Using PENG_DATABASE_URL
	// instead of inheriting the user's DATABASE_URL avoids "I have
	// multiple Postgres URLs in my env and peng-tui connected to
	// the wrong one" surprises.
	//
	// Also pass PENG_MIGRATIONS_DIR (resolved to an absolute path)
	// so peng-tui's migration panel can read the local migration
	// files. Absolute path because peng-tui inherits our cwd but
	// we shouldn't depend on that staying constant.
	env := os.Environ()
	if dbURL != "" {
		env = append(env, "PENG_DATABASE_URL="+dbURL)
	}
	// resolveMigrationsDir is defined in create.go; returns the
	// configured dir as an absolute path (empty string on error).
	if dir := resolveMigrationsDir(); dir != "" {
		if abs, absErr := filepath.Abs(dir); absErr == nil {
			env = append(env, "PENG_MIGRATIONS_DIR="+abs)
		}
	}
	if dir := resolveQueriesDir(); dir != "" {
		if abs, absErr := filepath.Abs(dir); absErr == nil {
			env = append(env, "PENG_QUERIES_DIR="+abs)
		}
	}
	cmd.Env = env
	return cmd.Run()
}

// findPengTUI returns the path to the peng-tui executable.
// Checks (1) sibling to the running peng binary, then (2) $PATH.
// The sibling check matters because release archives extract both
// binaries to the same directory; users may add the archive dir to
// PATH or not.
func findPengTUI() (string, error) {
	exe, err := os.Executable()
	if err == nil {
		sibling := filepath.Join(filepath.Dir(exe), "peng-tui")
		if info, err := os.Stat(sibling); err == nil && !info.IsDir() {
			return sibling, nil
		}
	}
	return exec.LookPath("peng-tui")
}

// writeSchemaASCII renders the schema as labeled boxes with FKs
// listed below. No layout / no arrows; works in any terminal.
func writeSchemaASCII(w io.Writer, s *peng.Schema) error {
	if len(s.Tables) == 0 {
		fmt.Fprintln(w, "(no tables found)")
		return nil
	}

	for _, t := range s.Tables {
		writeTableBox(w, t)
		fmt.Fprintln(w)
	}

	if len(s.ForeignKeys) > 0 {
		fmt.Fprintln(w, "Foreign keys:")
		for _, fk := range s.ForeignKeys {
			fmt.Fprintf(w, "  %s(%s)  →  %s(%s)",
				fk.FromTable, strings.Join(fk.FromColumns, ", "),
				fk.ToTable, strings.Join(fk.ToColumns, ", "))
			if fk.OnDelete != "" && fk.OnDelete != "NO ACTION" {
				fmt.Fprintf(w, "   ON DELETE %s", fk.OnDelete)
			}
			fmt.Fprintln(w)
		}
		fmt.Fprintln(w)
	}

	fmt.Fprintf(w, "%d table(s), %d foreign key(s)", len(s.Tables), len(s.ForeignKeys))
	if len(s.Views) > 0 {
		fmt.Fprintf(w, ", %d view(s)", len(s.Views))
	}
	if len(s.Functions) > 0 {
		fmt.Fprintf(w, ", %d function(s)", len(s.Functions))
	}
	if len(s.Enums) > 0 {
		fmt.Fprintf(w, ", %d enum(s)", len(s.Enums))
	}
	fmt.Fprintln(w)
	return nil
}

func writeTableBox(w io.Writer, t peng.Table) {
	// Compute a width wide enough for the longest "  name  type" line
	// + a 2-char margin on each side.
	header := t.Qualified()
	maxName, maxType := 0, 0
	for _, c := range t.Columns {
		if len(c.Name) > maxName {
			maxName = len(c.Name)
		}
		if len(c.Type) > maxType {
			maxType = len(c.Type)
		}
	}
	colWidth := maxName + 2 + maxType + 4 // name + spaces + type + " PK" marker etc
	if len(header)+4 > colWidth {
		colWidth = len(header) + 4
	}

	rule := strings.Repeat("─", colWidth+2)
	fmt.Fprintln(w, "┌"+rule+"┐")
	fmt.Fprintf(w, "│ %-*s │\n", colWidth, header)
	fmt.Fprintln(w, "├"+rule+"┤")
	for _, c := range t.Columns {
		marker := ""
		if c.IsPK {
			marker = " PK"
		} else if !c.Nullable {
			marker = "  •" // non-null marker
		}
		line := fmt.Sprintf("%-*s  %-*s%s", maxName, c.Name, maxType, c.Type, marker)
		fmt.Fprintf(w, "│ %-*s │\n", colWidth, line)
	}
	fmt.Fprintln(w, "└"+rule+"┘")
}
