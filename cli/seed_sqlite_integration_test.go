//go:build integration

package cli

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/2kims/peng"
	"github.com/2kims/peng/sqlite"
)

// TestBuild_SQLiteSeedRunnerRunsCGOFree drives the SQLite Go-seed
// toolchain end to end without a sqlite Provider: init, seed create,
// build with cgo off, then run the built seed-runner directly the way
// peng will (PENG_DSN = normalized DSN) and check the row landed.
func TestBuild_SQLiteSeedRunnerRunsCGOFree(t *testing.T) {
	ctx := context.Background()
	dir := withTempProject(t, "example.com/sqliteapp")
	t.Setenv("CGO_ENABLED", "0")
	t.Setenv("PENG_DATABASE_URL", "") // the toolchain must not need it

	if err := runInitTo(&bytes.Buffer{}, []string{"--dialect=sqlite"}); err != nil {
		t.Fatal(err)
	}
	if err := runSeedCreateTo(ctx, &bytes.Buffer{}, []string{"--go", "--skip-generate", "add_widget"}); err != nil {
		t.Fatal(err)
	}
	seedDirs, _ := filepath.Glob(filepath.Join(dir, ".peng", "seeds", "*_add_widget"))
	if len(seedDirs) != 1 {
		t.Fatalf("expected 1 seed dir, got %v", seedDirs)
	}
	// Uses the scaffolded signature (D5) and a transaction, as the
	// template's doc comment suggests.
	seedGo := `package add_widget

import (
	"context"
	"database/sql"
)

func Run(ctx context.Context, db *sql.DB) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "INSERT INTO widgets (name) VALUES ('from-seed')"); err != nil {
		return err
	}
	return tx.Commit()
}
`
	if err := os.WriteFile(filepath.Join(seedDirs[0], "seed.go"), []byte(seedGo), 0o644); err != nil {
		t.Fatal(err)
	}

	var buildOut bytes.Buffer
	if err := runBuildTo(ctx, &buildOut, nil); err != nil {
		t.Fatalf("peng build (CGO_ENABLED=0): %v\n%s", err, buildOut.String())
	}
	bin, err := findSeedRunnerBinary(filepath.Join(dir, ".peng"))
	if err != nil {
		t.Fatal(err)
	}

	// The runner must not have pulled in a cgo driver.
	goMod := readFile(t, filepath.Join(dir, ".peng", "go.mod"))
	if strings.Contains(goMod, "mattn/go-sqlite3") {
		t.Fatalf(".peng/go.mod pulled in a cgo sqlite driver:\n%s", goMod)
	}

	dsn, err := sqlite.NormalizeDSN("sqlite:data/app.db", dir)
	if err != nil {
		t.Fatal(err)
	}
	db, err := sqlite.Open(ctx, dsn, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, "CREATE TABLE widgets (id INTEGER PRIMARY KEY, name TEXT NOT NULL)"); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	run := func(env []string, args ...string) (string, int) {
		t.Helper()
		cmd := exec.CommandContext(ctx, bin, args...)
		cmd.Env = append(os.Environ(), env...)
		out, err := cmd.CombinedOutput()
		if err == nil {
			return string(out), 0
		}
		var ee *exec.ExitError
		if !errors.As(err, &ee) {
			t.Fatalf("run seed-runner: %v\n%s", err, out)
		}
		return string(out), ee.ExitCode()
	}

	if out, code := run([]string{"PENG_DSN=" + dsn}, "--seed=add_widget"); code != 0 {
		t.Fatalf("seed-runner exit %d:\n%s", code, out)
	}

	db, err = sqlite.Open(ctx, dsn, false)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n int
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM widgets WHERE name = 'from-seed'").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("want 1 seeded row, got %d", n)
	}

	// Same usage exit codes as the Postgres dispatcher.
	if out, code := run([]string{"PENG_DSN=" + dsn}, "--seed=nope"); code != 2 {
		t.Errorf("unknown seed: exit %d, want 2:\n%s", code, out)
	}
	if out, code := run([]string{"PENG_DSN=" + dsn}); code != 2 {
		t.Errorf("missing --seed: exit %d, want 2:\n%s", code, out)
	}
	if out, code := run([]string{"PENG_DSN="}, "--seed=add_widget"); code != 2 {
		t.Errorf("missing PENG_DSN: exit %d, want 2:\n%s", code, out)
	}
	// A seed error (here: the table is gone) exits 1.
	if _, err := db.ExecContext(ctx, "DROP TABLE widgets"); err != nil {
		t.Fatal(err)
	}
	if out, code := run([]string{"PENG_DSN=" + dsn}, "--seed=add_widget"); code != 1 {
		t.Errorf("failing seed: exit %d, want 1:\n%s", code, out)
	}

	// Sanity: the build used peng's dialect detection, not the default.
	if d, err := detectProjectDialect(); err != nil || d != peng.DialectSQLite {
		t.Errorf("detectProjectDialect = %q, %v; want sqlite", d, err)
	}
}
