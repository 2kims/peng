//go:build pengoracle

package difftest

import (
	"fmt"
	"reflect"
	"sort"
	"testing"
)

// TestDiff_SelfCheck runs the oracle against itself over every corpus
// scenario, the harness's testdata scenarios and the generated
// sequences: the harness must report zero differences, or it compares
// something nondeterministic.
func TestDiff_SelfCheck(t *testing.T) {
	cfg := Config{A: oracle(t, "go"), B: oracle(t, "go"), Lockholder: lockholderBin(t)}
	tr := NewTracker(nil)
	Suite(t, "scenarios", cfg, allScenarios(t), tr, nil)
	seed := Seed()
	Suite(t, "generated", cfg, GenerateSequences(seed, SequenceCount(SelfCheckSequences)), tr, DescribeGenerated)
	if t.Failed() {
		t.Logf("generated sequences used -difftest.seed=%d", seed)
	}
}

// TestDiff_GeneratedSequences_SelfCheck checks the generator itself:
// the same seed gives the same sequences, every action kind occurs, and
// a second seed's sequences also run oracle against oracle with zero
// differences.
func TestDiff_GeneratedSequences_SelfCheck(t *testing.T) {
	seed := Seed()
	n := 200
	a := GenerateSequences(seed, n)
	b := GenerateSequences(seed, n)
	if !reflect.DeepEqual(a, b) {
		t.Fatalf("seed %d: generation is not deterministic", seed)
	}
	if reflect.DeepEqual(GenerateSequence(seed, 0).Steps, GenerateSequence(seed+1, 0).Steps) {
		t.Errorf("seeds %d and %d generate the same sequence", seed, seed+1)
	}
	counts := map[string]int{}
	ops := map[string]int{}
	dsns := map[string]bool{}
	for i := 0; i < n; i++ {
		for k, v := range GeneratedActions(seed, i) {
			counts[k] += v
		}
		for _, s := range a[i].Steps {
			ops[s.Op]++
		}
		dsns[a[i].EffectiveDSN()] = true
	}
	want := []string{ActAddUp, ActStatus, ActDownUp, ActFailAt, ActEdit, ActDelete, ActDeleteDown, ActOutOfOrder,
		ActDirective, ActOrphan, ActNewOrphan, ActValidator, ActEmpty, ActDuplicate, ActConcurrent, ActOutOfBand, ActVersionTrap}
	for _, k := range want {
		if counts[k] == 0 {
			t.Errorf("seed %d: no generated sequence exercises %s", seed, k)
		}
	}
	for _, op := range []string{"write", "delete", "exec_sql", "up", "down", "status", "drift", "concurrent_up"} {
		if ops[op] == 0 {
			t.Errorf("seed %d: no generated step has op %s", seed, op)
		}
	}
	if len(dsns) < 3 {
		t.Errorf("seed %d: only %d distinct DSNs generated", seed, len(dsns))
	}
	var keys []string
	for k, v := range counts {
		keys = append(keys, fmt.Sprintf("%s=%d", k, v))
	}
	sort.Strings(keys)
	t.Logf("seed %d, %d sequences: %v", seed, n, keys)

	cfg := Config{A: oracle(t, "go"), B: oracle(t, "go"), Lockholder: lockholderBin(t)}
	tr := NewTracker(nil)
	Suite(t, "seed+1", cfg, GenerateSequences(seed+1, 8), tr, DescribeGenerated)
}
