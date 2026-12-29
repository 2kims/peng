package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	flag "github.com/spf13/pflag"
	"gopkg.in/yaml.v3"

	"github.com/2kims/peng"
	"github.com/2kims/peng/internal/order"
)

// orderedProvider is the Provider subset that knows the migration order
// file (*pg.Provider and *sqlite.Provider).
type orderedProvider interface {
	// CheckUp returns the order file error Up would return, applying
	// nothing.
	CheckUp(ctx context.Context, unordered bool) error
	// UpUnordered is Up on a development database.
	UpUnordered(ctx context.Context) ([]peng.Migration, error)
}

// checkUp runs p's CheckUp, if it has one.
func checkUp(ctx context.Context, p Provider, dev bool) error {
	if op, ok := p.(orderedProvider); ok {
		return op.CheckUp(ctx, dev)
	}
	return nil
}

// up runs Up or, for a development database, UpUnordered.
func up(ctx context.Context, p Provider, dev bool) ([]peng.Migration, error) {
	if !dev {
		return p.Up(ctx)
	}
	op, ok := p.(orderedProvider)
	if !ok {
		return nil, fmt.Errorf("--dev: this dialect's Provider does not support a migration order file")
	}
	return op.UpUnordered(ctx)
}

// lateWarnings describes the migrations `up --dev` applies after ones
// they come before in the order file.
func lateWarnings(ctx context.Context, p Provider) ([]string, error) {
	c, ok := p.(interface{ Config() peng.Config })
	if !ok {
		return nil, nil
	}
	if has, err := order.Exists(c.Config().MigrationsDir); err != nil || !has {
		return nil, err
	}
	statuses, err := p.Status(ctx)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, s := range statuses {
		if s.OutOfOrder {
			out = append(out, fmt.Sprintf("%s_%s comes before migrations this database already has; rebuild the database to match the shared ones", s.Migration.Version, s.Migration.Name))
		}
	}
	return out, nil
}

// refuseOrderFile fails for a command that would leave the order file
// wrong because it does not update it.
func refuseOrderFile(cmd, migrationsDir string) error {
	if migrationsDir == "" {
		migrationsDir = peng.DefaultMigrationsDir
	}
	has, err := order.Exists(migrationsDir)
	if err != nil {
		return fmt.Errorf("%s: %w", cmd, err)
	}
	if has {
		return fmt.Errorf("%s: not supported yet in a project with a migration order file (%s)", cmd, order.Path(migrationsDir))
	}
	return nil
}

func runOrder(ctx context.Context, args []string) error {
	return runOrderTo(ctx, os.Stdout, args)
}

func runOrderTo(ctx context.Context, w io.Writer, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("order: subcommand required (init | verify | append)")
	}
	switch args[0] {
	case "init":
		return runOrderInitTo(w, args[1:])
	case "verify":
		return runOrderVerifyTo(ctx, w, args[1:])
	case "append":
		return runOrderAppendTo(ctx, w, args[1:])
	default:
		return fmt.Errorf("order: unknown subcommand %q (expected init | verify | append)", args[0])
	}
}

// runOrderInitTo handles `peng order init`: it writes the order file with
// the current migrations in version order, the order `peng up` used so
// far, and sets require_order in peng.yaml. It does not open the database.
func runOrderInitTo(w io.Writer, args []string) error {
	fs := flag.NewFlagSet("order init", flag.ContinueOnError)
	fs.SetOutput(w)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("order init: unexpected argument %q", fs.Arg(0))
	}

	config, err := os.ReadFile(defaultConfigPath)
	if err != nil {
		return fmt.Errorf("order init: read %s: %w", defaultConfigPath, err)
	}
	newConfig, err := requireOrderInYAML(config)
	if err != nil {
		return fmt.Errorf("order init: %w", err)
	}
	// Not loadFileConfig: it needs database_url to be set, and this
	// command does not use the database.
	var cfg fileConfig
	if err := yaml.Unmarshal(config, &cfg); err != nil {
		return fmt.Errorf("order init: parse %s: %w", defaultConfigPath, err)
	}
	dir := cfg.MigrationsDir
	if dir == "" {
		dir = peng.DefaultMigrationsDir
	}
	// CollectMigrations takes a missing directory as empty; here it is more
	// likely a mistyped migrations_dir.
	if _, err := os.Stat(dir); err != nil {
		return fmt.Errorf("order init: migrations directory: %w", err)
	}
	migs, err := peng.CollectMigrations(dir)
	if err != nil {
		return fmt.Errorf("order init: %w", err)
	}
	entries := make([]order.Entry, len(migs))
	for i, m := range migs {
		entries[i] = order.EntryFor(m)
	}

	path := order.Path(dir)
	if err := writeNewFile(path, order.Format(entries)); err != nil {
		if errors.Is(err, errFileExists) {
			return fmt.Errorf("order init: %s already exists", path)
		}
		return fmt.Errorf("order init: %w", err)
	}
	if err := os.WriteFile(defaultConfigPath, newConfig, 0o644); err != nil {
		_ = os.Remove(path)
		return fmt.Errorf("order init: %w", err)
	}

	fmt.Fprintf(w, "  ✓  Created %s with %d migration(s)\n", path, len(entries))
	fmt.Fprintf(w, "  ✓  Set require_order: true in %s\n", defaultConfigPath)
	// The lines hold checksums of the exact bytes.
	attributes := filepath.Join(dir, ".gitattributes")
	switch err := writeNewFile(attributes, "# The order file has checksums of these files: keep their bytes.\n*.sql -text\n"); {
	case errors.Is(err, errFileExists):
		fmt.Fprintf(w, "  •  %s exists: make sure it has the line `*.sql -text`\n", attributes)
	case err != nil:
		fmt.Fprintf(w, "  ⚠  Could not write %s (%v): add the line `*.sql -text` to it\n", attributes, err)
	default:
		fmt.Fprintf(w, "  ✓  Created %s, so Git does not convert line endings\n", attributes)
	}
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Commit these files. `peng up` now follows the order file and refuses")
	fmt.Fprintln(w, "migrations that are not in it; on a development database, use `peng up --dev`.")
	return nil
}

var errFileExists = errors.New("file exists")

// writeNewFile writes path, failing with errFileExists if it is there.
func writeNewFile(path, content string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if errors.Is(err, fs.ErrExist) {
		return errFileExists
	}
	if err != nil {
		return err
	}
	_, werr := f.WriteString(content)
	if err := errors.Join(werr, f.Close()); err != nil {
		_ = os.Remove(path)
		return err
	}
	return nil
}

var requireOrderLine = regexp.MustCompile(`(?m)^require_order:[^\r\n]*`)

// requireOrderInYAML returns config with require_order: true, keeping its
// comments and formatting.
func requireOrderInYAML(config []byte) ([]byte, error) {
	const line = "require_order: true"
	out, eol := string(config), "\n"
	if strings.Contains(out, "\r\n") {
		eol = "\r\n"
	}
	if requireOrderLine.MatchString(out) {
		out = requireOrderLine.ReplaceAllString(out, line)
	} else {
		if out != "" && out[len(out)-1] != '\n' {
			out += eol
		}
		out += eol + "# `peng up` fails if the migration order file is missing." + eol + line + eol
	}
	var cfg fileConfig
	if err := yaml.Unmarshal([]byte(out), &cfg); err != nil || !cfg.RequireOrder {
		return nil, fmt.Errorf("cannot set %s in %s; add it by hand", line, defaultConfigPath)
	}
	return []byte(out), nil
}
