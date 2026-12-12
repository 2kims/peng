//go:build pengoracle

package difftest

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func writeLedger(t *testing.T, body string) *Ledger {
	t.Helper()
	p := filepath.Join(t.TempDir(), "divergences.yaml")
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	l, err := LoadLedger(p)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

// plantedJSONRun runs the planted case with the JSON surface perturbed.
func plantedJSONRun(t *testing.T) *CaseResult {
	t.Helper()
	p := plantedSurfaces[SurfaceJSON](t)
	p.inner, p.t = oracle(t, "go"), t
	res := RunCase(context.Background(), Config{A: oracle(t, "go"), B: p}, plantedCase(), t.TempDir())
	if res.Err != nil {
		t.Fatal(res.Err)
	}
	if len(res.Diffs) == 0 {
		t.Fatal("the planted JSON divergence produced no difference")
	}
	return res
}

// TestDiff_LedgerUnlistedFails: a difference that no ledger entry
// accepts is reported; once an entry accepts it, it is not, and the
// entry has fired.
func TestDiff_LedgerUnlistedFails(t *testing.T) {
	res := plantedJSONRun(t)

	unrelated := writeLedger(t, `entries:
  - id: other-case
    decision: D-R5
    cases: "scenario/*"
    path: "migrations[0].name"
    go: "*"
    rust: "*"
    reason: "matches the path but not the case"
  - id: other-value
    decision: D-R5
    cases: "planted/*"
    path: "migrations[0].name"
    go: "parent"
    rust: "something_else"
    reason: "matches case and path but not Rust's value"
`)
	tr := NewTracker(unrelated)
	if un := tr.Unlisted(res.Diffs); len(un) != len(res.Diffs) {
		t.Fatalf("entries that do not match accepted %d of %d differences", len(res.Diffs)-len(un), len(res.Diffs))
	}
	if stale := tr.Stale(); len(stale) != 2 {
		t.Fatalf("stale = %v, want both entries", stale)
	}

	listed := writeLedger(t, `# accepts the planted rename
entries:
  - id: planted-name
    decision: D-R5
    cases: "planted/all-*"
    path: "migrations\\[0\\].name"
    go: "parent"
    rust: "*_planted"
    reason: "test entry"
`)
	tr = NewTracker(listed)
	if un := tr.Unlisted(res.Diffs); len(un) != 0 {
		t.Fatalf("listed divergence still reported:\n%s", Report(res, un, ""))
	}
	if stale := tr.Stale(); len(stale) != 0 {
		t.Fatalf("an entry that fired is stale: %v", stale)
	}

	bySurface := writeLedger(t, `entries:
  - id: planted-json-surface
    decision: D-R5
    cases: "planted/*"
    path: "json"
    go: "*"
    rust: "*"
    reason: "a surface name matches every path of that surface"
`)
	if un := NewTracker(bySurface).Unlisted(res.Diffs); len(un) != 0 {
		t.Fatalf("surface entry did not accept:\n%s", Report(res, un, ""))
	}
}

// TestDiff_LedgerStaleEntryFails: an entry that accepts nothing in a
// run is reported as stale.
func TestDiff_LedgerStaleEntryFails(t *testing.T) {
	l := writeLedger(t, `entries:
  - id: never-fires
    decision: D-R8
    cases: "*"
    path: "error.message"
    go: "*"
    rust: "*"
    reason: "oracle against oracle has no differences"
`)
	tr := NewTracker(l)
	cfg := Config{A: oracle(t, "go"), B: oracle(t, "go"), Lockholder: lockholderBin(t)}
	res := RunCase(context.Background(), cfg, plantedCase(), t.TempDir())
	if res.Err != nil {
		t.Fatal(res.Err)
	}
	if un := tr.Unlisted(res.Diffs); len(un) != 0 {
		t.Fatalf("oracle against oracle differs:\n%s", Report(res, un, ""))
	}
	stale := tr.Stale()
	if len(stale) != 1 || stale[0].ID != "never-fires" {
		t.Fatalf("stale = %v, want [never-fires]", stale)
	}
	if !strings.Contains(StaleReport(stale), "never-fires") {
		t.Fatal("stale report does not name the entry")
	}
}

// TestDiff_LedgerFormat loads the repository's ledger and rejects
// malformed ones.
func TestDiff_LedgerFormat(t *testing.T) {
	if _, err := LoadLedger(filepath.Join(corpusDir(t), "divergences.yaml")); err != nil {
		t.Fatalf("corpus/divergences.yaml: %v", err)
	}
	bad := map[string]string{
		"unknown key":   "entries:\n  - id: a\n    decision: D-R1\n    cases: x\n    path: x\n    go: x\n    rust: x\n    reason: x\n    extra: y\n",
		"missing field": "entries:\n  - id: a\n    decision: D-R1\n    cases: x\n    path: x\n    go: x\n    rust: x\n",
		"bad decision":  "entries:\n  - id: a\n    decision: R1\n    cases: x\n    path: x\n    go: x\n    rust: x\n    reason: x\n",
		"bad id":        "entries:\n  - id: Not_Kebab\n    decision: D-R1\n    cases: x\n    path: x\n    go: x\n    rust: x\n    reason: x\n",
		"duplicate id":  "entries:\n  - {id: a, decision: D-R1, cases: x, path: x, go: x, rust: x, reason: x}\n  - {id: a, decision: D-R2, cases: y, path: y, go: y, rust: y, reason: y}\n",
		"top-level key": "entries: []\nnotes: x\n",
	}
	for name, body := range bad {
		if _, err := ParseLedger(name, []byte(body)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestDiff_Glob(t *testing.T) {
	cases := []struct {
		p, s string
		want bool
	}{
		{"*", "", true},
		{"*", "a/b c", true},
		{"gen/*/3", "gen/20261210/3", true},
		{"gen/*/3", "gen/20261210/13", false},
		{"a?c", "abc", true},
		{"a?c", "ac", false},
		{`migrations\[0\].name`, "migrations[0].name", true},
		{`a\*`, "a*", true},
		{`a\*`, "ab", false},
		{"*_planted", "parent_planted", true},
		{"exact", "exact", true},
		{"exact", "exactly", false},
		{"*x*y", "axbxcy", true},
	}
	for _, c := range cases {
		if got := Glob(c.p, c.s); got != c.want {
			t.Errorf("Glob(%q, %q) = %v, want %v", c.p, c.s, got, c.want)
		}
	}
}

func TestLedgerPlatforms(t *testing.T) {
	other := "windows"
	if runtime.GOOS == "windows" {
		other = "linux"
	}
	l, err := ParseLedger("t", []byte(`entries:
  - {id: here, decision: D-R2, cases: "*", path: "*", go: "*", rust: "*", reason: r, platforms: [`+runtime.GOOS+`]}
  - {id: elsewhere, decision: D-R2, cases: "*", path: "*", go: "*", rust: "*", reason: r, platforms: [`+other+`]}
`))
	if err != nil {
		t.Fatal(err)
	}
	tr := NewTracker(l)
	if un := tr.Unlisted([]Difference{{Case: "c", Path: "p", A: "a", B: "b"}}); len(un) != 0 {
		t.Fatalf("unlisted %v", un)
	}
	if st := tr.Stale(); len(st) != 0 {
		t.Fatalf("stale %v: an entry for another platform must not be stale", st)
	}
	if l.Entries[1].Matches(Difference{Case: "c", Path: "p", A: "a", B: "b"}) {
		t.Fatal("an entry for another platform matched")
	}
	if _, err := ParseLedger("t", []byte(`entries:
  - {id: x, decision: D-R2, cases: "*", path: "*", go: "*", rust: "*", reason: r, platforms: [plan9]}
`)); err == nil {
		t.Fatal("unknown platform accepted")
	}
}

func TestLedgerOptionalNeverStale(t *testing.T) {
	l, err := ParseLedger("t", []byte(`entries:
  - {id: maybe, decision: D-R2, cases: "*", path: "*", go: "*", rust: "*", reason: r, optional: true}
  - {id: must, decision: D-R2, cases: "*", path: "*", go: "*", rust: "*", reason: r}
`))
	if err != nil {
		t.Fatal(err)
	}
	st := NewTracker(l).Stale()
	if len(st) != 1 || st[0].ID != "must" {
		t.Fatalf("stale = %v, want only must", st)
	}
}
