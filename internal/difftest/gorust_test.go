//go:build pengoracle && difftest_rust

package difftest

// The Go-versus-Rust run (wave 3 gate, review C6). Build with
// -tags=pengoracle,difftest_rust. peng-migrate is built from this
// worktree (debug by default; -difftest.profile=release or
// PENG_DIFFTEST_PROFILE=release for the release build); a failed build
// fails these tests, it never skips them. Every difference must match
// an entry of corpus/divergences.yaml, and every entry must fire.

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// goVsRustLedger loads the repository's divergence ledger.
func goVsRustLedger(t *testing.T) *Tracker {
	t.Helper()
	l, err := LoadLedger(filepath.Join(corpusDir(t), "divergences.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	return NewTracker(l)
}

// checkVersion: the Rust engine reports itself, and its SQLite
// version and compile options match the Go engine's (plan 1.9) unless
// the ledger accepts the difference (case id "version").
func checkVersion(t *testing.T, goe, rust Engine, tr *Tracker) {
	ctx := context.Background()
	gv, _, err := EngineVersion(ctx, goe, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	rv, ro, err := EngineVersion(ctx, rust, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if !rv.OK || rv.Engine != "rust" || rv.EngineVersion == "" {
		t.Fatalf("peng-migrate version: %s", ro.Stdout)
	}
	var diffs []Difference
	if gv.SQLiteVersion != rv.SQLiteVersion {
		diffs = append(diffs, Difference{Case: "version", Surface: SurfaceJSON, Op: "version", Path: "sqlite_version", A: gv.SQLiteVersion, B: rv.SQLiteVersion})
	}
	// Compile options are a set: compare by option name (the part before
	// "="), so one missing option is one difference, not a shifted list.
	options := func(list []string) map[string]string {
		m := map[string]string{}
		for _, o := range list {
			name, _, _ := strings.Cut(o, "=")
			m[name] = o
		}
		return m
	}
	compareStringMaps("compile_options", options(gv.CompileOptions), options(rv.CompileOptions), func(p, a, b string) {
		diffs = append(diffs, Difference{Case: "version", Surface: SurfaceJSON, Op: "version", Path: p, A: a, B: b})
	})
	for _, d := range tr.Unlisted(diffs) {
		t.Errorf("unlisted: %s", d)
	}
}

// TestGoVsRust_Differential compares the engines' versions, then runs
// every corpus scenario, the harness's
// testdata scenarios, the generated sequences and the interop
// sequences (both engine orders, including the SIGKILL recovery cases)
// with Go as engine A and Rust as engine B, then fails on stale ledger
// entries. Run it whole: a -run filter that skips cases makes the
// entries for those cases stale.
func TestGoVsRust_Differential(t *testing.T) {
	rust := rustEngine(t)
	goe := oracle(t, "go")
	tr := goVsRustLedger(t)
	t.Logf("peng-migrate profile %s; generated sequences: -difftest.seed=%d, %d sequences", rustProfile(), Seed(), SequenceCount(GoVsRustSequences))

	t.Run("version", func(t *testing.T) { checkVersion(t, goe, rust, tr) })

	cfg := Config{A: goe, B: rust, Lockholder: lockholderBin(t)}
	Suite(t, "scenarios", cfg, allScenarios(t), tr, nil)
	Suite(t, "generated", cfg, GenerateSequences(Seed(), SequenceCount(GoVsRustSequences)), tr, DescribeGenerated)

	icfg := interopConfig(t, goe, rust)
	t.Run("interop", func(t *testing.T) {
		runInterop(t, icfg, InteropCases(), tr, func(t *testing.T, res *CaseResult) {
			checkEngines(t, res)
			checkLockRefused(t, res)
			if strings.HasPrefix(res.Case.ID, "interop/kill-") {
				checkKillTrace(t, res.Case, res.A)
				checkKillTrace(t, res.Case, res.B)
			}
		})
	})

	if stale := tr.Stale(); len(stale) > 0 && !t.Failed() {
		t.Error(StaleReport(stale))
	} else if len(stale) > 0 {
		t.Log(StaleReport(stale))
	}
}

var rustBuild struct {
	once sync.Once
	path string
	err  error
}

// rustEngine builds peng-migrate once per test binary; a build failure
// fails the caller (never a skip).
func rustEngine(t *testing.T) Engine {
	t.Helper()
	rustBuild.once.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
		defer cancel()
		rustBuild.path, rustBuild.err = BuildRust(ctx, rustProfile())
	})
	if rustBuild.err != nil {
		t.Fatalf("building peng-migrate (%s) from the worktree failed: %v", rustProfile(), rustBuild.err)
	}
	return &CmdEngine{EngineName: "rust", Path: rustBuild.path}
}
