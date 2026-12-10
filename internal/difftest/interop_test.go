//go:build pengoracle

package difftest

import (
	"context"
	"fmt"
	"testing"
)

// interopConfig is engine A and engine B in interop (mixed) mode.
func interopConfig(t *testing.T, a, b Engine) Config {
	return Config{A: a, B: b, Lockholder: lockholderBin(t), Mixed: true}
}

// checkEngines verifies that the mixed side ran each engine step with
// the engine the step names and the pure side always ran engine A.
func checkEngines(t *testing.T, res *CaseResult) {
	t.Helper()
	for i, s := range res.Case.Steps {
		if !s.IsEngineStep() {
			continue
		}
		if got := res.A.Steps[i].Engine; s.Op != "concurrent_up" && got != "a" {
			t.Errorf("step %d (%s): pure side ran engine %q", i, s.Op, got)
		}
		want := s.Engine
		if want == "" {
			want = "b"
		}
		got := res.B.Steps[i].Engine
		switch {
		case s.Op == "concurrent_up" && s.Engine == "ab":
			if got != "abababab"[:s.N] {
				t.Errorf("step %d: mixed concurrent up ran engines %q", i, got)
			}
		case s.Op != "concurrent_up" && got != want:
			t.Errorf("step %d (%s): mixed side ran engine %q, want %q", i, s.Op, got, want)
		}
	}
}

// runInterop runs interop cases as parallel subtests.
func runInterop(t *testing.T, cfg Config, cases []*Case, tr *Tracker, check func(t *testing.T, res *CaseResult)) {
	t.Helper()
	for _, c := range cases {
		if !c.Applies() {
			t.Logf("skipping %s: platform %s", c.ID, c.Platform)
			continue
		}
		t.Run(c.ID, func(t *testing.T) {
			t.Parallel()
			res := RunCase(context.Background(), cfg, c, t.TempDir())
			if res.Err != nil {
				t.Fatal(res.Err)
			}
			if un := tr.Unlisted(res.Diffs); len(un) > 0 {
				t.Error(Report(res, un, ""))
			}
			if check != nil {
				check(t, res)
			}
		})
	}
}

// TestInterop_SelfCheck runs every interop sequence with two oracle
// instances: the mixed run must end exactly where the single-engine run
// does, and each step must have run on the engine it names.
func TestInterop_SelfCheck(t *testing.T) {
	cfg := interopConfig(t, oracle(t, "go-a"), oracle(t, "go-b"))
	cases := InteropCases()
	if len(cases) < 16 {
		t.Fatalf("only %d interop cases", len(cases))
	}
	tr := NewTracker(nil)
	runInterop(t, cfg, cases, tr, func(t *testing.T, res *CaseResult) {
		checkEngines(t, res)
		checkLockRefused(t, res)
	})
}

// checkLockRefused: an up or down with a short lock timeout right after
// a long hold_lock must fail with a lock error on both sides (sides
// agreeing is not enough: neither might have been blocked).
func checkLockRefused(t *testing.T, res *CaseResult) {
	t.Helper()
	for i, s := range res.Case.Steps {
		if i == 0 || s.LockTimeoutMS == 0 || res.Case.Steps[i-1].Op != "hold_lock" || res.Case.Steps[i-1].MS < 1000 {
			continue
		}
		for _, tr := range []*Trace{res.A, res.B} {
			obj, _ := tr.Steps[i].JSON.(map[string]any)
			if cat := errCategory(obj); cat != "lock" {
				t.Errorf("side %s step %d (%s): %v, want a lock error while the lock is held", tr.Side, i, s.Op, obj)
			}
		}
	}
}

// TestInterop_KillMidMigration: an engine SIGKILLed mid-migration
// leaves a hot journal; meanwhile the other engine is refused the lock;
// afterwards the other engine recovers the journal, reports the slow
// migration pending and applies it.
func TestInterop_KillMidMigration(t *testing.T) {
	cfg := interopConfig(t, oracle(t, "go-a"), oracle(t, "go-b"))
	kills := KillCases(InteropCases())
	if len(kills) != 2 {
		t.Fatalf("want the kill case in both engine orders, got %d", len(kills))
	}
	runInterop(t, cfg, kills, NewTracker(nil), func(t *testing.T, res *CaseResult) {
		checkEngines(t, res)
		checkKillTrace(t, res.Case, res.B)
		checkKillTrace(t, res.Case, res.A)
	})
}

// checkKillTrace checks one side of the kill case on its own (both
// sides agreeing is not enough: they could agree on a wrong state).
func checkKillTrace(t *testing.T, c *Case, tr *Trace) {
	t.Helper()
	kill := -1
	for i, s := range c.Steps {
		if s.Op == "up_kill" {
			kill = i
		}
	}
	if kill < 0 {
		t.Fatal("no up_kill step")
	}
	k := tr.Steps[kill].JSON.(map[string]any)
	if k["killed"] != true || k["hot_journal"] != true {
		t.Errorf("side %s: kill step = %v, want killed with a hot journal", tr.Side, k)
	}
	while := k["while"].([]any)
	if len(while) != 1 {
		t.Fatalf("side %s: %d while steps", tr.Side, len(while))
	}
	w := while[0].(map[string]any)["engine_json"].(map[string]any)
	if cat := errCategory(w); w["ok"] != false || cat != "lock" {
		t.Errorf("side %s: up during the killed run = %v, want a lock error", tr.Side, w)
	}
	status := tr.Steps[kill+1].JSON.(map[string]any)
	if status["ok"] != true {
		t.Fatalf("side %s: status after the kill failed: %v", tr.Side, status)
	}
	got := fmt.Sprint(applied(status))
	if got != "[1:true 2:false]" {
		t.Errorf("side %s: status after the kill = %s, want 1 applied and 2 pending", tr.Side, got)
	}
	f := tr.Final
	if f == nil || f.Header["integrity_check"] != "ok" {
		t.Errorf("side %s: final integrity_check = %v", tr.Side, f)
	}
	for p := range f.Files {
		if p == "db/app.db-journal" {
			t.Errorf("side %s: journal still present at the end", tr.Side)
		}
	}
}

func errCategory(obj map[string]any) string {
	e, _ := obj["error"].(map[string]any)
	c, _ := e["category"].(string)
	return c
}

// applied summarizes a status result as version:applied pairs.
func applied(status map[string]any) []string {
	var out []string
	ms, _ := status["migrations"].([]any)
	for _, m := range ms {
		mm := m.(map[string]any)
		out = append(out, fmt.Sprintf("%v:%v", mm["version"], mm["applied"]))
	}
	return out
}
