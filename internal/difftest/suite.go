//go:build pengoracle

package difftest

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
)

// CaseResult is the outcome of running one case on both sides.
type CaseResult struct {
	Case  *Case
	A, B  *Trace
	Diffs []Difference
	// Err is a harness failure on either side; the sides are not
	// compared then.
	Err error
}

// Surfaces returns the distinct surfaces with differences, sorted.
func (r *CaseResult) Surfaces() []string {
	set := map[string]bool{}
	for _, d := range r.Diffs {
		set[d.Surface] = true
	}
	var out []string
	for s := range set {
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

// RunCase runs c on both sides, each in a new directory under tmp, and
// compares them.
func RunCase(ctx context.Context, cfg Config, c *Case, tmp string) *CaseResult {
	res := &CaseResult{Case: c}
	rootA := filepath.Join(tmp, "a")
	rootB := filepath.Join(tmp, "b")
	for _, d := range []string{rootA, rootB} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			res.Err = err
			return res
		}
	}
	if cfg.Sequential {
		res.A = RunSide(ctx, cfg, c, "A", rootA)
		res.B = RunSide(ctx, cfg, c, "B", rootB)
	} else {
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); res.A = RunSide(ctx, cfg, c, "A", rootA) }()
		go func() { defer wg.Done(); res.B = RunSide(ctx, cfg, c, "B", rootB) }()
		wg.Wait()
	}
	if res.A.Err != nil || res.B.Err != nil {
		var msgs []string
		for _, tr := range []*Trace{res.A, res.B} {
			if tr.Err != nil {
				msgs = append(msgs, tr.Err.Error())
			}
		}
		res.Err = fmt.Errorf("%s: harness failure: %s", c.ID, strings.Join(msgs, "; "))
		return res
	}
	res.Diffs = Compare(c, res.A, res.B)
	return res
}

// Report renders unlisted differences with enough context to debug
// them: the case, the step, both sides' raw stdout for engine steps.
func Report(r *CaseResult, diffs []Difference, extra string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%d unlisted difference(s) in %s%s\n", len(diffs), r.Case.ID, extra)
	for i, d := range diffs {
		if i == 40 {
			fmt.Fprintf(&b, "  … and %d more\n", len(diffs)-i)
			break
		}
		fmt.Fprintf(&b, "  %s\n", d)
	}
	shown := map[int]bool{}
	for _, d := range diffs {
		if d.Step < 0 || d.Step >= len(r.A.Steps) || d.Step >= len(r.B.Steps) || shown[d.Step] {
			continue
		}
		shown[d.Step] = true
		sa, sb := r.A.Steps[d.Step], r.B.Steps[d.Step]
		if sa.Stdout == "" && sb.Stdout == "" {
			continue
		}
		fmt.Fprintf(&b, "  step %d stdout A (%s): %s", d.Step, sa.Engine, clip(sa.Stdout))
		fmt.Fprintf(&b, "  step %d stdout B (%s): %s", d.Step, sb.Engine, clip(sb.Stdout))
		if sa.Stderr != "" || sb.Stderr != "" {
			fmt.Fprintf(&b, "  stderr A: %s\n  stderr B: %s\n", clip(sa.Stderr), clip(sb.Stderr))
		}
	}
	return b.String()
}

// Suite runs cases as parallel subtests of t and filters each case's
// differences through the tracker; describe adds context to failure
// messages (the seed of generated sequences). Callers check
// tracker.Stale() after Suite returns.
func Suite(t *testing.T, name string, cfg Config, cases []*Case, tr *Tracker, describe func(*Case) string) {
	t.Helper()
	t.Run(name, func(t *testing.T) {
		for _, c := range cases {
			if !c.Applies() {
				t.Logf("skipping %s: platform %s", c.ID, c.Platform)
				continue
			}
			t.Run(c.ID, func(t *testing.T) {
				t.Parallel()
				res := RunCase(context.Background(), cfg, c, t.TempDir())
				extra := ""
				if describe != nil {
					extra = describe(c)
				}
				if res.Err != nil {
					t.Fatalf("%v%s", res.Err, extra)
				}
				if un := tr.Unlisted(res.Diffs); len(un) > 0 {
					t.Error(Report(res, un, extra))
				}
			})
		}
	})
}

// StaleReport renders stale ledger entries.
func StaleReport(stale []LedgerEntry) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%d ledger entr(y/ies) never fired in this run (remove them or fix the run):\n", len(stale))
	for _, e := range stale {
		fmt.Fprintf(&b, "  %s (%s): cases %q path %q\n", e.ID, e.Decision, e.Cases, e.Path)
	}
	return b.String()
}
