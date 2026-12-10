package conformance

import (
	"strings"
	"testing"
)

// TestExclusions_ParseAndApply covers the exclusions.txt format and
// how runCases applies it, without a database.
func TestExclusions_ParseAndApply(t *testing.T) {
	src := `# Conformance cases a dialect does not run
# comment-only lines and blank lines are ignored

sqlite/run_sql_row_limit_truncates   # driver reports no row count
   sqlite/drift_clean_state#no space before the comment
postgres/describer_reports_dialect  # reason with # inside it
`
	ex, err := parseExclusions(strings.NewReader(src))
	if err != nil {
		t.Fatalf("parseExclusions: %v", err)
	}
	if len(ex) != 3 {
		t.Fatalf("parsed %d exclusions, want 3: %+v", len(ex), ex)
	}
	want := []exclusion{
		{dialect: "sqlite", name: "run_sql_row_limit_truncates", reason: "driver reports no row count", line: 4},
		{dialect: "sqlite", name: "drift_clean_state", reason: "no space before the comment", line: 5},
		{dialect: "postgres", name: "describer_reports_dialect", reason: "reason with # inside it", line: 6},
	}
	for i, w := range want {
		if ex[i] != w {
			t.Errorf("exclusion %d = %+v, want %+v", i, ex[i], w)
		}
	}

	cases := []caseDef{
		{name: "drift_clean_state"},
		{name: "run_sql_row_limit_truncates"},
		{name: "describer_reports_dialect"},
		{name: "up_again_is_noop"},
	}
	if err := ex.validate(cases); err != nil {
		t.Errorf("validate: %v", err)
	}

	run, excluded := ex.apply("sqlite", cases)
	if got := caseNames(run); got != "describer_reports_dialect,up_again_is_noop" {
		t.Errorf("sqlite runs %s", got)
	}
	if len(excluded) != 2 || excluded[0].name != "drift_clean_state" || excluded[0].reason != "no space before the comment" ||
		excluded[1].name != "run_sql_row_limit_truncates" {
		t.Errorf("sqlite excluded %+v", excluded)
	}
	run, excluded = ex.apply("postgres", cases)
	if got := caseNames(run); got != "drift_clean_state,run_sql_row_limit_truncates,up_again_is_noop" {
		t.Errorf("postgres runs %s", got)
	}
	if len(excluded) != 1 || excluded[0].name != "describer_reports_dialect" {
		t.Errorf("postgres excluded %+v", excluded)
	}
	run, excluded = ex.apply("mysql", cases)
	if len(run) != len(cases) || len(excluded) != 0 {
		t.Errorf("a dialect with no exclusions: run %d, excluded %d", len(run), len(excluded))
	}

	// An exclusion naming no known case is rejected.
	if err := ex.validate(cases[1:]); err == nil || !strings.Contains(err.Error(), "drift_clean_state") {
		t.Errorf("validate with an unknown case: err = %v", err)
	}

	// Malformed lines are rejected with their line number.
	bad := map[string]string{
		"no slash":        "sqlite_drift_clean_state  # reason",
		"empty dialect":   "/drift_clean_state  # reason",
		"empty case":      "sqlite/  # reason",
		"nested path":     "sqlite/a/b  # reason",
		"two tokens":      "sqlite/a sqlite/b  # reason",
		"missing reason":  "sqlite/drift_clean_state",
		"empty reason":    "sqlite/drift_clean_state   #   ",
		"duplicate entry": "sqlite/a  # one\nsqlite/a  # two",
	}
	for name, line := range bad {
		_, err := parseExclusions(strings.NewReader("# header\n" + line + "\n"))
		if err == nil {
			t.Errorf("%s: %q parsed without error", name, line)
			continue
		}
		if !strings.Contains(err.Error(), "line ") {
			t.Errorf("%s: error %q has no line number", name, err)
		}
	}

	// The real exclusions.txt parses, and names only real cases.
	fromFile, err := parseExclusions(strings.NewReader(exclusionsFile))
	if err != nil {
		t.Fatalf("exclusions.txt: %v", err)
	}
	if err := fromFile.validate(allCases()); err != nil {
		t.Errorf("exclusions.txt: %v", err)
	}
}

// TestAllCases_NamesAreUniqueAndValid guards the case registry: names
// are subtest names and exclusions.txt keys.
func TestAllCases_NamesAreUniqueAndValid(t *testing.T) {
	seen := map[string]bool{}
	cases := allCases()
	if len(cases) < 30 {
		t.Errorf("only %d cases, want at least 30", len(cases))
	}
	for _, c := range cases {
		if c.name == "" || strings.ContainsAny(c.name, "/ #\t") {
			t.Errorf("invalid case name %q", c.name)
		}
		if seen[c.name] {
			t.Errorf("duplicate case name %q", c.name)
		}
		seen[c.name] = true
		if c.fn == nil {
			t.Errorf("case %q has no function", c.name)
		}
	}
	if !seen[concurrentUpCase] {
		t.Errorf("concurrency case %q is not registered", concurrentUpCase)
	}
}

func caseNames(cs []caseDef) string {
	names := make([]string, len(cs))
	for i, c := range cs {
		names[i] = c.name
	}
	return strings.Join(names, ",")
}
