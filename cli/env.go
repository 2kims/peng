package cli

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/joho/godotenv"
)

// EnvVar is the env variable gindog reads to select which .env.<name>
// file (if any) to load. Set by --env=<name> on the CLI when present.
const EnvVar = "GINDOG_ENV"

// loadDotenvFiles loads .env files into the process environment using
// godotenv.Load — which does NOT overwrite existing variables. Files
// are loaded in priority order (highest first) because the first call
// to set a variable wins.
//
// Each tier is checked in two locations: the cwd (project root) and
// .gindog/. cwd wins over .gindog/ because a project-root .env is
// typically shared with the application; .gindog/ is the "private"
// location for env vars that only gindog should see.
//
// Priority, highest to lowest:
//  1. Existing process environment (never replaced)
//  2. .env.local           (project-root, machine-local, gitignored)
//  3. .gindog/.env.local   (gindog-only, machine-local, gitignored)
//  4. .env.<env>           (project-root, env-specific, e.g. .env.staging)
//  5. .gindog/.env.<env>   (gindog-only, env-specific)
//  6. .env                 (project-root, committed defaults)
//  7. .gindog/.env         (gindog-only, committed defaults)
//
// env may be empty — in that case .env.<env> tiers are skipped.
func loadDotenvFiles(env string) {
	// Build the per-tier name set, then load each tier from both
	// locations in cwd-first order so the priority above holds.
	tiers := []string{".env.local"}
	if env != "" {
		tiers = append(tiers, ".env."+env)
	}
	tiers = append(tiers, ".env")

	for _, name := range tiers {
		for _, dir := range []string{".", ".gindog"} {
			path := filepath.Join(dir, name)
			if _, err := os.Stat(path); err != nil {
				continue
			}
			// Best-effort: a malformed .env file shouldn't crash gindog.
			// godotenv prints to its own log on error; we ignore.
			_ = godotenv.Load(path)
		}
	}
}

// extractEnvFlag scans args for --env=<value> or --env <value> and
// removes the flag from the returned slice. The returned env string
// is the flag's value if found, otherwise the initial env value.
// Designed to run BEFORE the subcommand dispatcher so commands never
// see the global flag.
func extractEnvFlag(args []string, env string) ([]string, string) {
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		a := args[i]
		if v, ok := strings.CutPrefix(a, "--env="); ok {
			env = v
			continue
		}
		if a == "--env" && i+1 < len(args) {
			env = args[i+1]
			i++
			continue
		}
		out = append(out, a)
	}
	return out, env
}
