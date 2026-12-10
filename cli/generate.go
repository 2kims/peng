package cli

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/2kims/peng/generator"

	"github.com/fsnotify/fsnotify"
	flag "github.com/spf13/pflag"
)

func runGenerate(ctx context.Context, args []string) error {
	return runGenerateTo(ctx, os.Stdout, args)
}

func runGenerateTo(ctx context.Context, w io.Writer, args []string) error {
	fs := flag.NewFlagSet("generate", flag.ContinueOnError)
	fs.SetOutput(w)
	if err := fs.Parse(args); err != nil {
		return err
	}

	seedsDir, migrationsDir := resolveSeedsAndMigrationsDirs()
	dialect, err := detectProjectDialect()
	if err != nil {
		return fmt.Errorf("generate: %w", err)
	}
	g := generator.NewForDialect(seedsDir, migrationsDir, dialect)

	if err := g.WriteConfig(); err != nil {
		return fmt.Errorf("write sqlc config: %w", err)
	}
	fmt.Fprintln(w, "  ✓  Wrote", g.SqlcConfigPath)

	// Skip the sqlc subprocess when there are no seeds — sqlc rejects
	// a config with an empty sql: list.
	seeds, _ := generator.DiscoverSeeds(seedsDir)
	if len(seeds) == 0 {
		fmt.Fprintln(w, "  •  No seeds to generate (run `peng seed create <name>` first)")
		return nil
	}

	if err := g.Run(ctx); err != nil {
		return fmt.Errorf("sqlc generate: %w", err)
	}
	fmt.Fprintln(w, "  ✓  Ran sqlc generate")
	return nil
}

// runWatch uses fsnotify to react to .sql file changes under the
// seeds directory and regenerate. Events are debounced so a burst of
// writes (an editor's save-on-write pattern, a multi-file commit)
// coalesces into one regenerate call. peng's own regen writes
// (query.sql.go, models.go, db.go, registry.go, sqlc.yaml) don't
// retrigger because we filter to the ".sql" suffix only — every
// peng-written file ends in .go or .yaml.
func runWatch(ctx context.Context, args []string) error {
	return runWatchTo(ctx, os.Stdout, args)
}

func runWatchTo(ctx context.Context, w io.Writer, args []string) error {
	flagSet := flag.NewFlagSet("watch", flag.ContinueOnError)
	flagSet.SetOutput(w)
	debounce := flagSet.Duration("debounce", 200*time.Millisecond, "coalesce events within this window before regenerating")
	if err := flagSet.Parse(args); err != nil {
		return err
	}

	seedsDir, migrationsDir := resolveSeedsAndMigrationsDirs()
	dialect, err := detectProjectDialect()
	if err != nil {
		return fmt.Errorf("watch: %w", err)
	}
	g := generator.NewForDialect(seedsDir, migrationsDir, dialect)

	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		return fmt.Errorf("create watcher: %w", err)
	}
	defer watcher.Close()

	if err := addDirsRecursively(watcher, seedsDir); err != nil {
		return fmt.Errorf("watch seeds dir: %w", err)
	}
	fmt.Fprintf(w, "Watching %s for .sql changes (Ctrl-C to stop)\n", seedsDir)

	var debounceTimer *time.Timer
	regenerate := func() {
		ts := time.Now().Format("15:04:05")
		fmt.Fprintf(w, "[%s] change detected — regenerating...\n", ts)
		if err := g.Generate(ctx); err != nil {
			fmt.Fprintf(w, "[%s] %v\n", ts, err)
			return
		}
		fmt.Fprintf(w, "[%s] done.\n", ts)
	}

	for {
		select {
		case <-ctx.Done():
			if debounceTimer != nil {
				debounceTimer.Stop()
			}
			return ctx.Err()

		case ev, ok := <-watcher.Events:
			if !ok {
				return nil
			}
			// Auto-watch newly-created subdirectories so `peng seed
			// create` mid-watch picks up the new seed dir's query.sql.
			if ev.Op&fsnotify.Create != 0 {
				if info, statErr := os.Stat(ev.Name); statErr == nil && info.IsDir() {
					_ = watcher.Add(ev.Name)
				}
			}
			// Only react to user-edited *.sql files. Every peng-
			// generated file ends in .go or .yaml, so this filter
			// prevents the regenerate-loop self-trigger.
			if !strings.HasSuffix(ev.Name, ".sql") {
				continue
			}
			if debounceTimer != nil {
				debounceTimer.Stop()
			}
			debounceTimer = time.AfterFunc(*debounce, regenerate)

		case err, ok := <-watcher.Errors:
			if !ok {
				return nil
			}
			fmt.Fprintf(w, "watch error: %v\n", err)
		}
	}
}

// addDirsRecursively registers every directory under root with the
// watcher. fsnotify doesn't recurse natively; we walk once and rely
// on the Create-is-dir handler in runWatchTo to pick up new dirs
// added after watching starts.
func addDirsRecursively(w *fsnotify.Watcher, root string) error {
	return filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if d.IsDir() {
			return w.Add(path)
		}
		return nil
	})
}
