//go:build pengoracle

package corpus

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
)

func corpusDir(t *testing.T) string {
	t.Helper()
	root, err := ModuleRoot(".")
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(root, "corpus")
}

var (
	oracleOnce sync.Once
	oracleBin  string
	oracleErr  error
	oracleTmp  string
)

// oracle builds pengoracle once per test binary.
func oracle(t *testing.T) *Engine {
	t.Helper()
	oracleOnce.Do(func() {
		root, err := ModuleRoot(".")
		if err != nil {
			oracleErr = err
			return
		}
		if oracleTmp, err = os.MkdirTemp("", "corpus-oracle-"); err != nil {
			oracleErr = err
			return
		}
		oracleBin, oracleErr = BuildOracle(context.Background(), root, oracleTmp)
	})
	if oracleErr != nil {
		t.Fatal(oracleErr)
	}
	return &Engine{Bin: oracleBin}
}

func TestMain(m *testing.M) {
	code := m.Run()
	if oracleTmp != "" {
		_ = os.RemoveAll(oracleTmp)
	}
	os.Exit(code)
}

func loadCorpus(t *testing.T) *Corpus {
	t.Helper()
	c, err := Load(corpusDir(t))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// TestCorpusGo runs the whole corpus against the Go engine: every
// expectation must hold (corpus/README.md, "Blessing").
func TestCorpusGo(t *testing.T) {
	c := loadCorpus(t)
	r := &Runner{Engine: oracle(t), TempDir: t.TempDir()}
	all, _ := ParseKinds("")
	results, skipped, err := r.Run(context.Background(), c, all)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range skipped {
		t.Logf("not on %s: %s", runtime.GOOS, s)
	}
	if len(results) == 0 {
		t.Fatal("no case ran")
	}
	for _, res := range results {
		name := "scenario/" + res.ID
		if res.Kind != "scenario" {
			name = "vectors/" + res.Kind + "/" + res.ID
		}
		t.Run(name, func(t *testing.T) {
			if res.Outcome != OutcomeOK {
				t.Errorf("%s: %s\n  %s\n  results: %s", res.Name(), res.Outcome, strings.Join(res.Failures, "\n  "), show(res.Results))
			}
		})
	}
}

// TestCorpusGo_WindowsProjection runs the vector kinds with the Windows
// projection on every platform (Runner.GOOS "windows": rule 3 turns
// every backslash in results and in expectations into a slash). Any
// case whose expectation holds escaped text (Go %q escapes, the C:\
// label) must still pass, as it must on a real Windows runner.
func TestCorpusGo_WindowsProjection(t *testing.T) {
	c := loadCorpus(t)
	r := &Runner{Engine: oracle(t), GOOS: "windows", TempDir: t.TempDir()}
	sel, err := ParseKinds(strings.Join(VectorKinds, ","))
	if err != nil {
		t.Fatal(err)
	}
	results, _, err := r.Run(context.Background(), c, sel)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) == 0 {
		t.Fatal("no case ran")
	}
	for _, res := range results {
		if res.Outcome != OutcomeOK {
			t.Errorf("%s: %s\n  %s", res.Name(), res.Outcome, strings.Join(res.Failures, "\n  "))
		}
	}
}

// TestCorpusGo_DetectsWrongExpectation proves the runner can fail: a
// copy of one vector and one scenario with a wrong expectation (and an
// engine response with category internal) must not pass, while the
// untouched copies do.
func TestCorpusGo_DetectsWrongExpectation(t *testing.T) {
	src := corpusDir(t)
	c := loadCorpus(t)
	dir := t.TempDir()
	copyDir(t, filepath.Join(src, "schema"), filepath.Join(dir, "schema"))

	vc := c.Vectors["checksum"][0]
	var sc Scenario
	for _, s := range c.Scenarios {
		if s.ID == "up_again_is_noop" {
			sc = s
		}
	}
	if sc.ID == "" {
		t.Fatal("scenario up_again_is_noop not in the corpus")
	}
	rawScenario, err := os.ReadFile(filepath.Join(src, filepath.FromSlash(sc.File)))
	if err != nil {
		t.Fatal(err)
	}

	writeCase := func(dir string, expect map[string]any, steps []map[string]any) {
		t.Helper()
		v := map[string]any{"kind": "checksum", "cases": []any{map[string]any{"id": vc.ID, "request": vc.Request, "expect": expect}}}
		writeJSONFile(t, filepath.Join(dir, "vectors", "checksum", "x.json"), v)
		var doc map[string]any
		if err := json.Unmarshal(rawScenario, &doc); err != nil {
			t.Fatal(err)
		}
		if steps != nil {
			doc["steps"] = steps
		}
		writeJSONFile(t, filepath.Join(dir, "scenarios", sc.ID+".json"), doc)
	}
	run := func(dir string) map[string]CaseResult {
		t.Helper()
		cc, err := Load(dir)
		if err != nil {
			t.Fatal(err)
		}
		r := &Runner{Engine: oracle(t), TempDir: t.TempDir()}
		sel, _ := ParseKinds("checksum,scenario")
		res, _, err := r.Run(context.Background(), cc, sel)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]CaseResult{}
		for _, x := range res {
			out[x.Name()] = x
		}
		return out
	}

	// Control: the unchanged copies pass.
	good := filepath.Join(dir, "good")
	copyDir(t, filepath.Join(src, "schema"), filepath.Join(good, "schema"))
	writeCase(good, vc.Expect, nil)
	for name, res := range run(good) {
		if res.Outcome != OutcomeOK {
			t.Fatalf("control %s: %s %v", name, res.Outcome, res.Failures)
		}
	}

	// A wrong checksum, and a scenario step expecting the second Up to
	// apply something.
	bad := filepath.Join(dir, "bad")
	copyDir(t, filepath.Join(src, "schema"), filepath.Join(bad, "schema"))
	wrong := map[string]any{"ok": true, "checksum": strings.Repeat("0", 64)}
	steps := cloneSteps(t, sc.Steps)
	changed := false
	for i, st := range steps {
		if st["op"] == "up" && i > 0 && steps[i-1]["op"] == "up" {
			st["expect"] = map[string]any{"ok": true, "applied": []any{map[string]any{"version": "x", "name": "y"}}}
			changed = true
			break
		}
	}
	if !changed {
		t.Fatal("up_again_is_noop has no second up step")
	}
	writeCase(bad, wrong, steps)
	got := run(bad)
	for _, name := range []string{"checksum/" + vc.ID, "scenario/" + sc.ID} {
		if got[name].Outcome != OutcomeMismatch {
			t.Errorf("%s with a wrong expectation: outcome %q, want mismatch", name, got[name].Outcome)
		}
	}
	// A scenario with no engine step or assertion cannot pass.
	writeCase(bad, vc.Expect, []map[string]any{{"op": "mkdir", "path": "x"}})
	if res := run(bad)["scenario/"+sc.ID]; res.Outcome != OutcomeMismatch {
		t.Errorf("scenario without checks: outcome %q, want mismatch", res.Outcome)
	}
	// An expectation without ok cannot pass.
	writeCase(bad, map[string]any{"checksum": vc.Expect["checksum"]}, nil)
	if res := run(bad)["checksum/"+vc.ID]; res.Outcome != OutcomeMismatch {
		t.Errorf("vector without ok: outcome %q, want mismatch", res.Outcome)
	}
	// A response with category internal is an internal outcome.
	in := CaseResult{Kind: "checksum", ID: "x"}
	if !isInternal(map[string]any{"ok": false, "error": map[string]any{"category": "internal"}}) {
		t.Error("category internal not detected")
	}
	in.finish(true)
	if in.Outcome != OutcomeInternal {
		t.Errorf("internal outcome %q", in.Outcome)
	}
}

func cloneSteps(t *testing.T, steps []map[string]any) []map[string]any {
	t.Helper()
	b, err := json.Marshal(steps)
	if err != nil {
		t.Fatal(err)
	}
	var out []map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func writeJSONFile(t *testing.T, p string, v any) {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
}

func copyDir(t *testing.T, from, to string) {
	t.Helper()
	entries, err := os.ReadDir(from)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(to, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		b, err := os.ReadFile(filepath.Join(from, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(to, e.Name()), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// TestCorpusSchemas validates every corpus file against its schema and
// checks what the schemas cannot express (Load).
func TestCorpusSchemas(t *testing.T) {
	c := loadCorpus(t)
	n := len(c.Scenarios)
	for _, cases := range c.Vectors {
		n += len(cases)
	}
	if n == 0 {
		t.Fatal("empty corpus")
	}
	// Every file under vectors/ and scenarios/ was loaded.
	loaded := map[string]bool{}
	for _, cases := range c.Vectors {
		for _, vc := range cases {
			loaded[vc.File] = true
		}
	}
	for _, s := range c.Scenarios {
		loaded[s.File] = true
	}
	for _, sub := range []string{"vectors", "scenarios"} {
		err := filepath.WalkDir(filepath.Join(c.Dir, sub), func(p string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			rel, _ := filepath.Rel(c.Dir, p)
			if !loaded[filepath.ToSlash(rel)] {
				t.Errorf("%s was not loaded (wrong directory or kind?)", rel)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	// Engine steps carry only expectations the runner can check.
	for _, s := range c.Scenarios {
		for i, st := range s.Steps {
			if e, ok := st["expect"].(map[string]any); ok {
				if _, ok := e["ok"].(bool); !ok {
					t.Errorf("%s step %d: expect has no boolean ok", s.ID, i+1)
				}
			}
		}
	}
	for kind, cases := range c.Vectors {
		for _, vc := range cases {
			if _, ok := vc.Expect["ok"].(bool); !ok {
				t.Errorf("%s/%s: expect has no boolean ok", kind, vc.ID)
			}
			if vc.Setup != nil && vc.Platform == "any" {
				for _, st := range vc.Setup {
					if st["op"] == "symlink" || st["op"] == "chmod" {
						t.Errorf("%s/%s: setup with %s must set platform", kind, vc.ID, st["op"])
					}
				}
			}
		}
	}
}

// TestCorpusManifest checks corpus/MANIFEST.
func TestCorpusManifest(t *testing.T) {
	if err := CheckManifest(corpusDir(t)); err != nil {
		t.Fatal(err)
	}
}

// TestCorpusCaseCounts enforces the R-c minimums.
func TestCorpusCaseCounts(t *testing.T) {
	c := loadCorpus(t)
	min := map[string]int{
		"validator": 150, "directive": 40, "dsn": 50, "applied_at": 60, "filename": 30,
		"fk_encode": 40, "empty": 15, "checksum": 10, "collect": 15,
	}
	total := 0
	for _, k := range VectorKinds {
		n := len(c.Vectors[k])
		total += n
		if n < min[k] {
			t.Errorf("%s: %d vector cases, want at least %d", k, n, min[k])
		}
	}
	if total < 400 {
		t.Errorf("%d vector cases in total, want at least 400", total)
	}
	if len(c.Scenarios) < 40 {
		t.Errorf("%d scenarios, want at least 40", len(c.Scenarios))
	}
	t.Logf("%d vector cases, %d scenarios", total, len(c.Scenarios))
}

// unreachableCategories are the contract categories no corpus case can
// make the Go engine produce through the CLI (coordinator ruling on
// R-c): internal by definition, and these. usage was here too until adopt
// (contract 5.11) made it an engine outcome.
var unreachableCategories = map[string]string{
	"internal":           "a conforming engine never produces it",
	"database_not_found": "status and drift treat a missing file as empty and up and down create it, so no CLI operation reports it",
	"fk_toggle":          "PRAGMA foreign_keys cannot be made to fail or stick from a migration or the DSN",
	"cancelled":          "scenarios have no way to cancel or signal an engine process",
}

// contractCategories are the error categories of contract section 4.
var contractCategories = []string{
	"usage", "dsn_invalid", "database_not_found", "migrations_dir", "migration_pair",
	"out_of_order", "empty_migration", "validation", "directive", "lock", "sql",
	"fk_violation", "fk_toggle", "bookkeeping", "missing_files", "cancelled",
	"newer_database", "drift", "atomic_unsupported", "migration_order", "internal",
}

// TestCorpusCoversErrorCategories requires every category the Go engine
// can produce to appear in some expectation, and every exact-message
// error expectation to pin its message (contract 4.1).
func TestCorpusCoversErrorCategories(t *testing.T) {
	c := loadCorpus(t)
	seen := map[string]int{}
	check := func(where, op string, expect map[string]any) {
		e, ok := expect["error"].(map[string]any)
		if !ok {
			return
		}
		cat, _ := e["category"].(string)
		seen[cat]++
		// usage is expected only from adopt, whose engine refusals are
		// usage errors (contract 5.11); the runner builds every other
		// command line itself, so usage elsewhere is a runner bug.
		if cat == "usage" && op != "adopt" {
			t.Errorf("%s: only adopt may expect category usage", where)
		}
		if ExactMessageCategories[cat] {
			if _, ok := e["message"].(string); !ok {
				t.Errorf("%s: a %s error must pin its message (contract 4.1)", where, cat)
			}
		} else if _, ok := e["message"]; ok {
			t.Errorf("%s: a %s message is dropped by projection, so it must not be expected", where, cat)
		}
	}
	for kind, cases := range c.Vectors {
		for _, vc := range cases {
			check(kind+"/"+vc.ID, "", vc.Expect)
		}
	}
	for _, s := range c.Scenarios {
		for i, st := range s.Steps {
			if e, ok := st["expect"].(map[string]any); ok {
				op, _ := st["op"].(string)
				check("scenario/"+s.ID+" step "+strconv.Itoa(i+1), op, e)
			}
		}
	}
	var missing []string
	for _, cat := range contractCategories {
		if _, skip := unreachableCategories[cat]; skip {
			continue
		}
		if seen[cat] == 0 {
			missing = append(missing, cat)
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		t.Errorf("no expectation has error category %s", strings.Join(missing, ", "))
	}
	for cat := range seen {
		if !contains(contractCategories, cat) {
			t.Errorf("unknown error category %q in the corpus", cat)
		}
		if cat == "internal" {
			t.Errorf("the corpus expects category %s", cat)
		}
	}
	t.Logf("categories: %v", seen)
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// TestCorpusDigest_Deterministic runs the corpus twice: the digest lines
// must be identical.
func TestCorpusDigest_Deterministic(t *testing.T) {
	c := loadCorpus(t)
	all, _ := ParseKinds("")
	var runs [2][]string
	for i := range runs {
		r := &Runner{Engine: oracle(t), TempDir: t.TempDir()}
		res, _, err := r.Run(context.Background(), c, all)
		if err != nil {
			t.Fatal(err)
		}
		runs[i] = Lines(res)
	}
	if len(runs[0]) == 0 {
		t.Fatal("no digest lines")
	}
	if strings.Join(runs[0], "\n") != strings.Join(runs[1], "\n") {
		for i := range runs[0] {
			if i >= len(runs[1]) || runs[0][i] != runs[1][i] {
				t.Errorf("first difference:\n  %s\n  %s", runs[0][i], runs[1][min(i, len(runs[1])-1)])
				break
			}
		}
		t.Fatalf("two runs gave different digests (%d and %d lines)", len(runs[0]), len(runs[1]))
	}
	if !sort.StringsAreSorted(runs[0]) {
		t.Fatal("digest lines are not sorted")
	}
}
