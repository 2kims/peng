//go:build integration

package cli_test

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/2kims/gindog/cli"
	"github.com/2kims/gindog/internal/integtest"
)

// TestV1_FullFlow_SQLSeed exercises the v1 user journey end-to-end:
// init → create migration → up → SQL seed create → seed apply.
// Driven through cli.Dispatch so the test reflects the same code path
// a real user hits.
func TestV1_FullFlow_SQLSeed(t *testing.T) {
	pool := integtest.StartPostgres(t)
	dsn := dsnFromPool(t, pool)
	defer pool.Close()

	root := chdirToTempProject(t, "v1.example")
	writeGindogYAML(t, root, dsn)

	ctx := context.Background()

	// 1. init scaffolds .gindog/{migrations,seeds,gindog.yaml,go.mod,.gitignore}
	mustDispatch(t, ctx, "init")
	for _, p := range []string{
		".gindog/migrations/.gitkeep",
		".gindog/seeds/.gitkeep",
		".gindog/go.mod",
		".gindog/.gitignore",
	} {
		if _, err := os.Stat(filepath.Join(root, p)); err != nil {
			t.Fatalf("init missing %s: %v", p, err)
		}
	}
	// init overwrites gindog.yaml — restore the test DSN.
	writeGindogYAML(t, root, dsn)

	// 2. create writes a migration pair under .gindog/migrations
	mustDispatch(t, ctx, "create", "create_widgets")
	upMatches, _ := filepath.Glob(filepath.Join(root, ".gindog", "migrations", "*_create_widgets.up.sql"))
	if len(upMatches) != 1 {
		t.Fatalf("expected one up migration, got %d", len(upMatches))
	}
	if err := os.WriteFile(upMatches[0],
		[]byte("CREATE TABLE widgets (id BIGSERIAL PRIMARY KEY, name TEXT NOT NULL);"), 0o644); err != nil {
		t.Fatal(err)
	}
	downPath := strings.TrimSuffix(upMatches[0], ".up.sql") + ".down.sql"
	if err := os.WriteFile(downPath, []byte("DROP TABLE widgets;"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 3. up applies the migration; pass --no-preview so no stdin prompt
	mustDispatch(t, ctx, "up", "--no-preview")
	if !tableExists(t, pool, "widgets") {
		t.Fatal("widgets table missing after `gindog up`")
	}

	// 4. seed create defaults to a top-level SQL seed
	mustDispatch(t, ctx, "seed", "create", "seed_one_widget")
	seedMatches, _ := filepath.Glob(filepath.Join(root, ".gindog", "seeds", "*_seed_one_widget.sql"))
	if len(seedMatches) != 1 {
		t.Fatalf("expected one SQL seed, got %d", len(seedMatches))
	}
	if err := os.WriteFile(seedMatches[0],
		[]byte("INSERT INTO widgets (name) VALUES ('from-seed');"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 5. seed apply runs the file inline via pgx — no `go build` needed
	mustDispatch(t, ctx, "seed", "apply", "seed_one_widget")
	if rowCount(t, pool, "widgets") != 1 {
		t.Fatal("expected one widget row after seed apply")
	}

	// 6. Re-apply: run-once gate skips
	mustDispatch(t, ctx, "seed", "apply", "seed_one_widget")
	if rowCount(t, pool, "widgets") != 1 {
		t.Fatal("expected exactly one widget row (re-apply must skip)")
	}
}

// TestV1_FullFlow_GoSeed adds the Go-seed leg: scaffold a Go seed,
// `gindog build` it, then `gindog seed apply`. Requires the `go`
// toolchain on PATH (skipped otherwise).
func TestV1_FullFlow_GoSeed(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("`go` not on PATH; skipping gindog build leg")
	}

	pool := integtest.StartPostgres(t)
	dsn := dsnFromPool(t, pool)
	defer pool.Close()

	root := chdirToTempProject(t, "v1.example")
	writeGindogYAML(t, root, dsn)

	ctx := context.Background()
	mustDispatch(t, ctx, "init")
	writeGindogYAML(t, root, dsn)

	mustDispatch(t, ctx, "create", "create_widgets")
	upMatches, _ := filepath.Glob(filepath.Join(root, ".gindog", "migrations", "*_create_widgets.up.sql"))
	if err := os.WriteFile(upMatches[0],
		[]byte("CREATE TABLE widgets (id BIGSERIAL PRIMARY KEY, name TEXT NOT NULL);"), 0o644); err != nil {
		t.Fatal(err)
	}
	downPath := strings.TrimSuffix(upMatches[0], ".up.sql") + ".down.sql"
	if err := os.WriteFile(downPath, []byte("DROP TABLE widgets;"), 0o644); err != nil {
		t.Fatal(err)
	}
	mustDispatch(t, ctx, "up", "--no-preview")

	// Scaffold the Go seed with --skip-generate (no sqlc subprocess).
	mustDispatch(t, ctx, "seed", "create", "--go", "--skip-generate", "go_seed")
	seedMatches, _ := filepath.Glob(filepath.Join(root, ".gindog", "seeds", "*_go_seed"))
	if len(seedMatches) != 1 {
		t.Fatalf("expected one Go seed dir, got %d", len(seedMatches))
	}
	seedDir := seedMatches[0]

	// Replace the placeholder seed.go with one that inserts a row.
	seedBody := `package go_seed

import (
	"context"

	"github.com/jackc/pgx/v5"
)

func Run(ctx context.Context, conn *pgx.Conn) error {
	_, err := conn.Exec(ctx, "INSERT INTO widgets (name) VALUES ('from-go-seed')")
	return err
}
`
	if err := os.WriteFile(filepath.Join(seedDir, "seed.go"), []byte(seedBody), 0o644); err != nil {
		t.Fatal(err)
	}
	// Drop query.sql so generator doesn't try to feed it to sqlc — we're
	// testing the build/exec path here, not sqlc generation.
	_ = os.Remove(filepath.Join(seedDir, "query.sql"))

	// build compiles the seed-runner.
	mustDispatch(t, ctx, "build")
	binPath := filepath.Join(root, ".gindog", "bin", "seed-runner")
	if _, err := os.Stat(binPath); err != nil {
		t.Fatalf("seed-runner not built: %v", err)
	}

	// seed apply exec()s the runner.
	mustDispatch(t, ctx, "seed", "apply", "go_seed")
	if rowCount(t, pool, "widgets") != 1 {
		t.Fatal("expected one widget row after Go seed apply")
	}
}

// TestV1_BuildCrossCompile exercises `gindog build --target linux/amd64`
// on the macOS or Linux host. The output binary is named with the OS/
// arch suffix and coexists with a host build. Pure file-system checks
// after a successful go build — no Postgres needed.
func TestV1_BuildCrossCompile(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("`go` not on PATH; skipping cross-compile leg")
	}
	root := chdirToTempProject(t, "v1.crosscompile")
	writeGindogYAML(t, root, "postgres://unused")
	ctx := context.Background()
	mustDispatch(t, ctx, "init")
	writeGindogYAML(t, root, "postgres://unused")

	// Scaffold a minimal Go seed so build has something to compile.
	mustDispatch(t, ctx, "seed", "create", "--go", "--skip-generate", "demo")
	seedMatches, _ := filepath.Glob(filepath.Join(root, ".gindog", "seeds", "*_demo"))
	if len(seedMatches) != 1 {
		t.Fatalf("expected one Go seed dir, got %d", len(seedMatches))
	}
	// Drop query.sql so sqlc isn't relevant.
	_ = os.Remove(filepath.Join(seedMatches[0], "query.sql"))

	mustDispatch(t, ctx, "build", "--target", "linux/amd64")
	target := filepath.Join(root, ".gindog", "bin", "seed-runner-linux-amd64")
	if _, err := os.Stat(target); err != nil {
		t.Fatalf("cross-compiled binary missing: %v", err)
	}
}

// ── helpers ─────────────────────────────────────────────────────

func chdirToTempProject(t *testing.T, modulePath string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"),
		[]byte("module "+modulePath+"\n\ngo 1.25\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	prev, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(prev) })
	return dir
}

func writeGindogYAML(t *testing.T, root, dsn string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(root, ".gindog"), 0o755); err != nil {
		t.Fatal(err)
	}
	yaml := fmt.Sprintf("dialect: postgres\ndatabase_url: %s\n", dsn)
	if err := os.WriteFile(filepath.Join(root, ".gindog", "gindog.yaml"),
		[]byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
}

func mustDispatch(t *testing.T, ctx context.Context, args ...string) {
	t.Helper()
	if err := cli.Dispatch(ctx, args); err != nil {
		t.Fatalf("dispatch %v: %v", args, err)
	}
}

func dsnFromPool(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	return pool.Config().ConnString()
}

func tableExists(t *testing.T, pool *pgxpool.Pool, name string) bool {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var n int
	row := pool.QueryRow(ctx,
		"SELECT COUNT(*) FROM information_schema.tables WHERE table_schema='public' AND table_name=$1",
		name)
	if err := row.Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n > 0
}

func rowCount(t *testing.T, pool *pgxpool.Pool, table string) int {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var n int
	row := pool.QueryRow(ctx, "SELECT COUNT(*) FROM "+table)
	if err := row.Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

