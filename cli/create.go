package cli

import (
	"context"
	"errors"
	"fmt"
	flag "github.com/spf13/pflag"
	"io"
	"os"

	"github.com/2kims/gindog"
)

func runCreate(_ context.Context, args []string) error {
	return runCreateTo(os.Stdout, args)
}

func runCreateTo(w io.Writer, args []string) error {
	fs := flag.NewFlagSet("create", flag.ContinueOnError)
	fs.SetOutput(w)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() < 1 {
		return fmt.Errorf("create: migration name is required\nusage: gindog create <name>")
	}
	name := fs.Arg(0)
	m, err := gindog.CreateMigration(resolveMigrationsDir(), name, nil)
	if err != nil {
		if errors.Is(err, gindog.ErrInvalidMigrationName) {
			return fmt.Errorf("create: %w", err)
		}
		return err
	}
	fmt.Fprintf(w, "  ✓  Created %s\n", m.UpPath)
	fmt.Fprintf(w, "  ✓  Created %s\n", m.DownPath)
	return nil
}

// resolveMigrationsDir returns the migrations directory honoring
// gindog.yaml if present, otherwise the default.
func resolveMigrationsDir() string {
	if cfg, err := loadFileConfig(defaultConfigPath); err == nil && cfg.MigrationsDir != "" {
		return cfg.MigrationsDir
	}
	return gindog.DefaultMigrationsDir
}
