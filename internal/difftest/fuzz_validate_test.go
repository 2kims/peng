//go:build pengoracle

package difftest

// The validator differential fuzzer (task R-f, layer D): bodies go
// through the validator, the foreign-key directive and the empty check of
// the Go engine (internal/oracle, in process) and of the Rust CLI
// (`peng-migrate vectors --stdio`, built from this worktree), and the
// projected responses must be identical. Native fuzzing:
//
//	go test -tags=pengoracle ./internal/difftest -run '^$' -fuzz FuzzValidateDiff -fuzztime 20000x
//
// A plain `go test` runs the seeds (the corpus vectors, the built-in
// seeds and any failing input `go test -fuzz` saved under
// testdata/fuzz/FuzzValidateDiff) and a fixed-budget dictionary
// mutation run, and proves with a planted fault that the harness finds
// differences.

import (
	"bytes"
	"testing"
)

// fuzzBudget is the fixed execution budget of the mutation runs.
const fuzzBudget = 20000

// fuzzMutationSeed seeds the mutation runs' PRNG.
const fuzzMutationSeed = 24301

func FuzzValidateDiff(f *testing.F) {
	for _, s := range fuzzSeeds(f) {
		f.Add(s)
	}
	rust := fuzzStartRust(f, false)
	// Fuzz workers (child processes started inside f.Fuzz with this
	// environment) reuse the binary built here instead of each running
	// cargo.
	bin, err := fuzzBuildRust(false)
	if err != nil {
		f.Fatal(err)
	}
	f.Setenv(fuzzWorkerBinEnv, bin)
	f.Fuzz(func(t *testing.T, body []byte) {
		diffs, err := fuzzCompare(rust, body)
		if err != nil {
			t.Fatal(err)
		}
		if len(diffs) > 0 {
			t.Fatalf("the Go and Rust engines disagree:\n%s", fuzzReport(body, diffs))
		}
	})
}

// TestFuzzDiff_DictionaryMutations runs the seeds and then mutated bodies
// (dictionary insertions, deletions, byte flips, splices) through both
// engines for the fixed budget; any difference fails with a minimized
// reproducer.
func TestFuzzDiff_DictionaryMutations(t *testing.T) {
	rust := fuzzStartRust(t, false)
	res, err := fuzzRun(rust, fuzzSeeds(t), fuzzBudget, fuzzMutationSeed)
	if err != nil {
		t.Fatal(err)
	}
	if res.Input == nil {
		t.Logf("%d executions, no difference", res.Execs)
		return
	}
	minimal, err := fuzzMinimize(rust, res.Input)
	if err != nil {
		t.Fatal(err)
	}
	diffs, err := fuzzCompare(rust, minimal)
	if err != nil {
		t.Fatal(err)
	}
	t.Fatalf("execution %d: the Go and Rust engines disagree; minimized:\n%s", res.Execs, fuzzReport(minimal, diffs))
}

// TestFuzzHarness_FindsPlantedBOMMutant proves the harness finds a real
// lexer defect: with peng-migrate built with the faults feature and
// PENG_FAULT=bom_not_whitespace (a BOM is lexed as a word), the mutation
// run must find a difference within its budget, starting from seeds that
// contain no BOM, so only a mutation can find it. The minimized input
// must contain a BOM and must agree with the unfaulted build, so the
// planted fault is the cause.
func TestFuzzHarness_FindsPlantedBOMMutant(t *testing.T) {
	var seeds [][]byte
	for _, s := range fuzzSeeds(t) {
		if !bytes.Contains(s, []byte(fuzzBOM)) {
			seeds = append(seeds, s)
		}
	}
	faulty := fuzzStartRust(t, true, "PENG_FAULT=bom_not_whitespace")
	res, err := fuzzRun(faulty, seeds, fuzzBudget, fuzzMutationSeed)
	if err != nil {
		t.Fatal(err)
	}
	if res.Input == nil {
		t.Fatalf("no difference in %d executions with bom_not_whitespace planted", res.Execs)
	}
	if res.Execs <= len(seeds) {
		t.Fatalf("a BOM-free seed differs (execution %d), so the find does not come from mutation:\n%s",
			res.Execs, fuzzReport(res.Input, res.Diffs))
	}
	minimal, err := fuzzMinimize(faulty, res.Input)
	if err != nil {
		t.Fatal(err)
	}
	diffs, err := fuzzCompare(faulty, minimal)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("found at execution %d of %d; minimized:\n%s", res.Execs, fuzzBudget, fuzzReport(minimal, diffs))
	if !bytes.Contains(minimal, []byte(fuzzBOM)) {
		t.Errorf("the minimized difference %q has no BOM", minimal)
	}
	clean, err := fuzzCompare(fuzzStartRust(t, false), minimal)
	if err != nil {
		t.Fatal(err)
	}
	if len(clean) > 0 {
		t.Errorf("the unfaulted build also differs on the minimized input:\n%s", fuzzReport(minimal, clean))
	}
}
