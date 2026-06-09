package cli

import (
	"context"
	"errors"
	"fmt"
	flag "github.com/spf13/pflag"
	"io"
	"io/fs"
	"os"
	"os/exec"
)

func runValidate(ctx context.Context, args []string) error {
	return runValidateTo(ctx, os.Stdout, args)
}

func runValidateTo(ctx context.Context, w io.Writer, args []string) error {
	fs := flag.NewFlagSet("validate", flag.ContinueOnError)
	fs.SetOutput(w)
	sqlcConfig := fs.String("sqlc-config", "sqlc.yaml", "path to your project's sqlc.yaml (the one defining your app queries)")
	if err := fs.Parse(args); err != nil {
		return err
	}

	if _, err := os.Stat(*sqlcConfig); err != nil {
		if errors.Is(err, fsErrNotExist()) {
			return fmt.Errorf("validate: no sqlc config at %s — pass --sqlc-config <path> or create one in this directory", *sqlcConfig)
		}
		return fmt.Errorf("validate: %w", err)
	}

	fmt.Fprintf(w, "  ↻  Running sqlc compile against %s...\n", *sqlcConfig)
	out, err := runSqlcCompile(ctx, *sqlcConfig)
	if out != "" {
		fmt.Fprintln(w, out)
	}
	if err != nil {
		return fmt.Errorf("sqlc compile failed: %w", err)
	}
	fmt.Fprintln(w, "  ✓  All sqlc queries compile against the schema.")
	return nil
}

// runSqlcCompile invokes `sqlc compile -f <cfg>` and returns the
// combined output along with any error from the subprocess. Shared by
// the validate CLI command and the migrate_validate MCP tool.
func runSqlcCompile(ctx context.Context, cfgPath string) (string, error) {
	cmd := exec.CommandContext(ctx, "sqlc", "compile", "-f", cfgPath)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func fsErrNotExist() error { return fs.ErrNotExist }
