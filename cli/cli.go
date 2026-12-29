package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime/debug"
)

// Version is the peng release version.
//
// Priority for the resolved value:
//  1. goreleaser-baked value via `-ldflags -X .../cli.Version=...`
//     (set for release binaries built by .github/workflows/release.yml)
//  2. Module version from runtime/debug.ReadBuildInfo (set for users
//     who installed via `go install github.com/2kims/peng/cmd/peng@vX.Y.Z`)
//  3. The default "0.1.0-dev" fallback (local builds from source)
//
// var rather than const because Go's -X ldflag only overrides variables.
var Version = "0.1.0-dev"

func init() {
	// Only consult build info if ldflags didn't already set a real version.
	if Version == "0.1.0-dev" {
		if info, ok := debug.ReadBuildInfo(); ok {
			v := info.Main.Version
			if v != "" && v != "(devel)" {
				Version = v
			}
		}
	}
}

// Run is the entrypoint for the peng CLI. The upstream `peng`
// binary and each project's cmd/peng/main.go both call it. On
// error, the message is written to stderr and the process exits 1.
//
// Before dispatching, Run extracts a global --env / PENG_ENV value
// and loads .env files in priority order (.env.local > .env.<env> >
// .env), without overwriting any variables already in the process
// environment. The subcommand dispatcher never sees --env.
func Run() {
	args, env := extractEnvFlag(os.Args[1:], os.Getenv(EnvVar))
	loadDotenvFiles(env)
	if err := Dispatch(context.Background(), args); err != nil {
		var exit *ExitCodeError
		if errors.As(err, &exit) {
			os.Exit(exit.Code)
		}
		fmt.Fprintln(os.Stderr, "Error:", err)
		os.Exit(1)
	}
}

// Dispatch parses subcommand args and routes to the matching handler.
// Exported so tests can drive it without going through os.Args /
// os.Exit.
func Dispatch(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return runTUI(ctx, nil)
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "help", "--help", "-h":
		printHelp()
		return nil
	case "version", "--version":
		fmt.Println("peng", Version)
		return nil
	case "init":
		return runInit(ctx, rest)
	case "adopt":
		return runAdopt(ctx, rest)
	case "create":
		return runCreate(ctx, rest)
	case "up":
		return runUp(ctx, rest)
	case "down":
		return runDown(ctx, rest)
	case "redo":
		return runRedo(ctx, rest)
	case "reset":
		return runReset(ctx, rest)
	case "status":
		return runStatus(ctx, rest)
	case "drift":
		return runDrift(ctx, rest)
	case "order":
		return runOrder(ctx, rest)
	case "schema":
		return runSchema(ctx, rest)
	case "squash":
		return runSquash(ctx, rest)
	case "seed":
		return runSeed(ctx, rest)
	case "build":
		return runBuild(ctx, rest)
	case "generate":
		return runGenerate(ctx, rest)
	case "watch":
		return runWatch(ctx, rest)
	case "validate":
		return runValidate(ctx, rest)
	case "lint":
		return runLint(ctx, rest)
	case "query":
		return runQuery(ctx, rest)
	case "tui":
		return runTUI(ctx, rest)
	case "mcp":
		return runMCP(ctx, rest)
	case "serve":
		return runServe(ctx, rest)
	default:
		return fmt.Errorf("unknown command %q (run `peng help` for the list)", sub)
	}
}

func printHelp() {
	const helpText = `peng — sqlc-powered database migrations and seeds

Usage:
  peng                       Launch the TUI (default)
  peng <command> [arguments]

Commands:
  init                 Bootstrap peng in the current directory
  adopt <dir>          Adopt an existing golang-migrate/goose folder (or --mode=baseline)
  create <name>        Create a new migration (.up.sql + .down.sql)
  up                   Preview pending migrations + confirm + apply (use --no-preview to skip)
  down                 Revert the most recently applied migration
  status               Show migration status
  drift                Detect checksum / orphan / out-of-order drift
  order init           Start a migration order file: every database applies the same order
  order verify         Check this branch's migrations against the latest main (run locally and in CI)
  order append         In CI on main: add merged migrations to the order file (--dry-run to preview)
  schema dump          Snapshot the current schema to peng/schema.sql
  schema apply         Apply a snapshot to a fresh database (then 'up')
  schema diff          Diff the live database against cumulative migrations
  schema preview       Show what pending migrations would change (live before/after)
  squash plan          Preview a migration squash
  squash create        Create one schema-dump baseline and archive old migrations
  squash mark-applied  Replace DB bookkeeping with the squashed baseline checksum
  query list           List available named queries in .peng/queries/
  query <name>         Run a named query (pass @params as --param=value flags)
  tui                  Launch the interactive TUI (peng-tui if installed, else ASCII)
  lint [paths]         Lint migrations before they run (peng-lint; see docs/lint.md)
  seed create <name>   Scaffold a new seed (--go for a Go seed; default SQL)
  seed apply <name>    Run a discovered seed (use --force to re-run)
  seed apply --all     Run every discovered seed
  seed status          Show seed status
  build                Compile the seed-runner binary used by Go seeds (--target os/arch)
  generate             Regenerate sqlc code from seed query.sql files
  watch                Regenerate on file change
  validate             Verify user sqlc queries against migrated schema
  version              Print peng version
  mcp                  Run the MCP stdio server

Run "peng <command> --help" for command-specific options.

Environment files:
  Before running any command, peng loads (highest priority first):
    .env.local              local overrides — gitignore this file
    .peng/.env.local      peng-only local overrides — gitignore this file
    .env.<env>              env-specific, selected by --env=<env> or PENG_ENV
    .peng/.env.<env>      peng-only env-specific
    .env                    base, committed
    .peng/.env            peng-only base, committed
  Project-root .env wins over .peng/.env when both set the same var.
  Existing process environment variables are never overwritten.

  Examples:
    peng --env=staging up
    PENG_ENV=prod peng status
`
	fmt.Print(helpText)
}

// Command stubs — replaced by later milestones. Each is intentionally
// reachable so the dispatcher's routing can be exercised in tests
// before the real implementations land.
