//go:build pengoracle

package difftest

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

var flagProfile = flag.String("difftest.profile", "", "peng-migrate build the harness builds and runs: debug (default) or release; PENG_DIFFTEST_PROFILE when the flag is unset")

// built holds the binaries TestMain builds from this worktree.
var built struct {
	dir        string
	oracle     string
	lockholder string
	err        error // building pengoracle
	lockErr    error // building the lockholder
}

func TestMain(m *testing.M) {
	// The test binary doubles as a misbehaving engine for the planted
	// process divergences (see TestDiff_DetectsPlantedDivergence).
	switch os.Getenv("DIFFTEST_HELPER") {
	case "crash":
		panic("difftest: planted engine crash")
	case "hang":
		time.Sleep(time.Hour)
		os.Exit(0)
	}
	flag.Parse()
	// A native fuzzing worker re-runs this binary: it builds nothing and
	// runs only the fuzz target it is given.
	if f := flag.Lookup("test.fuzzworker"); f != nil && f.Value.String() == "true" {
		os.Exit(m.Run())
	}
	if p := rustProfile(); p != ProfileDebug && p != ProfileRelease {
		fmt.Fprintf(os.Stderr, "difftest: -difftest.profile / PENG_DIFFTEST_PROFILE is %q, want debug or release\n", p)
		os.Exit(2)
	}
	dir, err := os.MkdirTemp("", "difftest-bin-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	built.dir = dir
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	built.oracle, built.err = BuildGoProgram(ctx, dir, "./internal/tools/pengoracle", "pengoracle")
	built.lockholder, built.lockErr = BuildGoProgram(ctx, dir, "./internal/difftest/lockholder", "lockholder")
	cancel()
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

// oracle returns a pengoracle engine named name (two names let interop
// tests tell the sides' engines apart).
func oracle(t *testing.T, name string) Engine {
	t.Helper()
	if built.err != nil {
		t.Fatalf("building the engines from the worktree failed: %v", built.err)
	}
	return &CmdEngine{EngineName: name, Path: built.oracle}
}

func lockholderBin(t *testing.T) string {
	t.Helper()
	if built.lockErr != nil {
		t.Fatalf("building the lockholder from the worktree failed: %v", built.lockErr)
	}
	return built.lockholder
}

// rustProfile is the Cargo profile under test (validated in TestMain).
func rustProfile() RustProfile {
	p := *flagProfile
	if p == "" {
		p = os.Getenv("PENG_DIFFTEST_PROFILE")
	}
	if p == "" {
		return ProfileDebug
	}
	return RustProfile(p)
}

// corpusDir is the repository's corpus/.
func corpusDir(t *testing.T) string {
	t.Helper()
	root, err := RepoRoot()
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(root, "corpus")
}

// allScenarios returns the corpus scenarios plus the harness's own
// testdata scenarios (written in the same format).
func allScenarios(t *testing.T) []*Case {
	t.Helper()
	cases, err := LoadScenarios(corpusDir(t))
	if err != nil {
		t.Fatal(err)
	}
	own, err := LoadScenarios("testdata")
	if err != nil {
		t.Fatal(err)
	}
	if len(own) == 0 {
		t.Fatal("no testdata scenarios")
	}
	for _, c := range own {
		c.ID = "testdata/" + c.ID
	}
	return append(cases, own...)
}
