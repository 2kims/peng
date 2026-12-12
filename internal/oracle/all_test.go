//go:build pengoracle

package oracle

import (
	"encoding/json"
	"sync"
	"testing"
)

// allCases are the bodies of the other TestOracle_* tests. The two tests
// below run every one of them and then check everything they produced.
var allCases = []struct {
	name string
	fn   func(*testing.T)
}{
	{"UpDownStatus", testUpDownStatus},
	{"Drift", testDrift},
	{"ExitCodes", testExitCodes},
	{"Version", testVersion},
	{"LockTimeout", testLockTimeout},
	{"StdioBatch", testStdioBatch},
	{"ErrorSitesCovered", testErrorSitesCovered},
	{"MatchesRealCLI", testMatchesRealCLI},
	{"Adopt", testAdopt},
}

var (
	allOnce sync.Once
	allRecs []record
)

// runAllCases runs every case once per test process, as subtests of
// whichever of the two tests runs first, and returns what they produced.
func runAllCases(t *testing.T) []record {
	t.Helper()
	allOnce.Do(func() {
		takeRecorded()
		for _, c := range allCases {
			t.Run(c.name, c.fn)
		}
		allRecs = takeRecorded()
	})
	if len(allRecs) < 100 {
		t.Fatalf("only %d results recorded", len(allRecs))
	}
	return allRecs
}

// errorOf returns the error object of a recorded result, or nil.
func errorOf(t *testing.T, r record) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(r.raw, &m); err != nil {
		t.Fatalf("%s %s: not JSON: %v\n%s", r.kind, r.what, err, r.raw)
	}
	if r.kind == "error" {
		return m
	}
	e, _ := m["error"].(map[string]any)
	return e
}

func TestOracle_SchemaValid(t *testing.T) {
	s := loadSchema(t)
	counts := map[string]int{}
	for _, r := range runAllCases(t) {
		counts[r.kind]++
		inst, err := decodeJSON(r.raw)
		if err != nil {
			t.Errorf("%s %s: %v", r.kind, r.what, err)
			continue
		}
		switch r.kind {
		case "cli":
			if err := s.Validate(inst); err != nil {
				t.Errorf("cli %s: %v\n%s", r.what, err, r.raw)
			}
		case "vector":
			// Vector responses have no envelope schema; their error
			// objects are the contract's.
			m, _ := inst.(map[string]any)
			ok, isBool := m["ok"].(bool)
			e, hasErr := m["error"]
			if !isBool || ok == hasErr {
				t.Errorf("vector %s: ok/error inconsistent: %s", r.what, r.raw)
			}
			if hasErr {
				if err := s.ValidateRef("#/$defs/error", e); err != nil {
					t.Errorf("vector %s: %v\n%s", r.what, err, r.raw)
				}
			}
		case "error":
			if err := s.ValidateRef("#/$defs/error", inst); err != nil {
				t.Errorf("error %s: %v\n%s", r.what, err, r.raw)
			}
		}
	}
	for _, k := range []string{"cli", "vector", "error"} {
		if counts[k] == 0 {
			t.Errorf("no %s results were checked", k)
		}
	}
}

func TestOracle_NoInternalCategory(t *testing.T) {
	for _, r := range runAllCases(t) {
		if e := errorOf(t, r); e != nil && e["category"] == CatInternal {
			t.Errorf("%s %s produced category internal:\n%s", r.kind, r.what, r.raw)
		}
	}
}
