// Package baseline freezes peng's observable Postgres behavior as
// golden files, recorded on main before the SQLite work began.
//
// The tests are black-box where they can be: they build the peng
// binary and drive it the way a user would, so internal refactors
// cannot break them by renaming functions. Implementation tasks may
// not edit this package (see .agents/tasks/*.yaml); a golden that
// changes is a behavior change and needs a human decision.
//
// Regenerate only on purpose: go test ./internal/baseline -update
package baseline

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/2kims/peng/generator"
)

var update = flag.Bool("update", false, "rewrite golden files")

var pengBin string

func TestMain(m *testing.M) {
	flag.Parse()
	dir, err := os.MkdirTemp("", "peng-baseline-bin-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	pengBin = filepath.Join(dir, "peng")
	if runtime.GOOS == "windows" {
		pengBin += ".exe"
	}
	build := exec.Command("go", "build", "-o", pengBin, "github.com/2kims/peng/cmd/peng")
	build.Stdout, build.Stderr = os.Stderr, os.Stderr
	if err := build.Run(); err != nil {
		fmt.Fprintln(os.Stderr, "build peng:", err)
		os.Exit(1)
	}
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

// versionRE matches the versions peng generates (a 14-digit timestamp,
// with four random digits from `peng create`), which differ
// on every run.
var versionRE = regexp.MustCompile(`\d{14}(\d{4})?`)

func normalize(s string) string { return versionRE.ReplaceAllString(s, "<VERSION>") }

func golden(t *testing.T, name, got string) {
	t.Helper()
	path := filepath.Join("testdata", name+".golden")
	if *update {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read golden %s: %v (run with -update on main to record)", path, err)
	}
	if string(want) != got {
		t.Errorf("%s differs from the recorded Postgres baseline.\n--- want\n%s\n--- got\n%s", path, want, got)
	}
}

// runPeng runs the built binary in dir and returns combined output.
func runPeng(t *testing.T, dir string, env []string, args ...string) (string, error) {
	t.Helper()
	// Bound every peng run so a hang fails this test with a message
	// instead of stalling the package until go test's global timeout.
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, pengBin, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	cmd.WaitDelay = 10 * time.Second
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		return string(out), fmt.Errorf("peng %s: timed out after 3m: %w", strings.Join(args, " "), err)
	}
	return string(out), err
}

func mustPeng(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := runPeng(t, dir, nil, args...)
	if err != nil {
		t.Fatalf("peng %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return out
}

// snapshotTree renders every regular file under root (relative path +
// contents), sorted, skipping paths for which skip returns true.
func snapshotTree(t *testing.T, root string, skip func(rel string) bool) string {
	t.Helper()
	var files []string
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		rel = filepath.ToSlash(rel)
		if skip != nil && skip(rel) {
			return nil
		}
		files = append(files, rel)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(files)
	var b strings.Builder
	for _, rel := range files {
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&b, "=== %s\n%s\n", rel, data)
	}
	return normalize(b.String())
}

// newProject makes an empty temp directory with no go.mod above it
// that peng could find.
func newProject(t *testing.T) string {
	t.Helper()
	return t.TempDir()
}

// TestBaseline_InitTree: the files and output of `peng init`.
func TestBaseline_InitTree(t *testing.T) {
	dir := newProject(t)
	out := mustPeng(t, dir, "init")
	golden(t, "init_stdout", normalize(out))
	golden(t, "init_tree", snapshotTree(t, dir, nil))
}

// TestBaseline_Scaffolds: migration, SQL seed and Go seed scaffolds.
func TestBaseline_Scaffolds(t *testing.T) {
	dir := newProject(t)
	mustPeng(t, dir, "init")
	before := map[string]bool{}
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, _ error) error {
		if !d.IsDir() {
			rel, _ := filepath.Rel(dir, p)
			before[filepath.ToSlash(rel)] = true
		}
		return nil
	})
	var outs []string
	outs = append(outs, mustPeng(t, dir, "create", "add_users"))
	outs = append(outs, mustPeng(t, dir, "seed", "create", "demo_sql"))
	outs = append(outs, mustPeng(t, dir, "seed", "create", "--go", "demo_users"))
	golden(t, "scaffold_stdout", normalize(strings.Join(outs, "\n---\n")))
	golden(t, "scaffold_tree", snapshotTree(t, dir, func(rel string) bool { return before[rel] }))
}

// TestBaseline_SqlcConfig: the sqlc.yaml peng writes for Go seeds.
func TestBaseline_SqlcConfig(t *testing.T) {
	dir := newProject(t)
	mustPeng(t, dir, "init")
	// Create in name order: seeds sort by version, then name, so this
	// keeps the order stable even when the two land in different
	// seconds (different versions).
	mustPeng(t, dir, "seed", "create", "--go", "demo_orgs")
	mustPeng(t, dir, "seed", "create", "--go", "demo_users")
	g := generator.New(filepath.Join(dir, ".peng", "seeds"), filepath.Join(dir, ".peng", "migrations"))
	if err := g.WriteConfig(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(g.SqlcConfigPath)
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "sqlc_yaml", normalize(string(data)))
}

// TestBaseline_SeedRunnerDispatcher: the generated seed-runner main.go.
// --skip-tidy keeps the test offline; the build step itself may fail
// without a go.sum, so only the written dispatcher is compared.
func TestBaseline_SeedRunnerDispatcher(t *testing.T) {
	dir := newProject(t)
	mustPeng(t, dir, "init")
	// Create in name order: seeds sort by version, then name, so this
	// keeps the order stable even when the two land in different
	// seconds (different versions).
	mustPeng(t, dir, "seed", "create", "--go", "demo_orgs")
	mustPeng(t, dir, "seed", "create", "--go", "demo_users")
	_, _ = runPeng(t, dir, nil, "build", "--skip-tidy")
	data, err := os.ReadFile(filepath.Join(dir, ".peng", "cmd", "seed-runner", "main.go"))
	if err != nil {
		t.Fatalf("dispatcher not written: %v", err)
	}
	golden(t, "seed_runner_main", normalize(string(data)))
}
