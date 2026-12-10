package conformance

import (
	"fmt"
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

	testDispatchAppliesExclusions(t)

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

// testDispatchAppliesExclusions runs the real dispatch path (the one
// runCases uses) with an in-memory dialect and a fake suite, and checks
// that an excluded case is logged and never runs.
func testDispatchAppliesExclusions(t *testing.T) {
	t.Helper()
	d := Dialect{Name: "fake", NewDatabase: func(testing.TB) string { return "in-memory" }}
	invoked := map[string]int{}
	mk := func(name string) caseDef {
		return caseDef{name: name, fn: func(e *env) {
			invoked[name]++
			if e.dsn != "in-memory" || e.d.Name != "fake" {
				t.Errorf("case %s got dsn %q, dialect %q", name, e.dsn, e.d.Name)
			}
		}}
	}
	cases := []caseDef{mk("alpha"), mk("beta"), mk("gamma")}
	text := "# header\nfake/beta  # not supported by fake\nother/alpha  # another dialect's exclusion\n"

	fs := newFakeSuite(t)
	dispatch(fs, d, cases, text)
	if got := strings.Join(*fs.ran, ","); got != "fake,fake/alpha,fake/gamma" {
		t.Errorf("subtests run: %s, want fake,fake/alpha,fake/gamma", got)
	}
	if invoked["alpha"] != 1 || invoked["gamma"] != 1 || invoked["beta"] != 0 {
		t.Errorf("case bodies invoked: %v, want alpha and gamma once, beta never", invoked)
	}
	if got := strings.Join(*fs.logs, "\n"); got != "fake: excluded fake/beta: not supported by fake" {
		t.Errorf("logs = %q, want only the exclusion of fake/beta", got)
	}

	// Without exclusions for its dialect, every case runs.
	fs = newFakeSuite(t)
	dispatch(fs, d, cases, "other/beta  # x\n")
	if got := strings.Join(*fs.ran, ","); got != "fake,fake/alpha,fake/beta,fake/gamma" {
		t.Errorf("subtests run with no exclusions for fake: %s", got)
	}

	// An exclusion naming an unknown case stops the run before any case.
	for _, bad := range []string{"fake/no_such_case  # typo\n", "fake/beta\n"} {
		fs = newFakeSuite(t)
		func() {
			defer func() {
				if v := recover(); v != nil {
					if _, ok := v.(stopCase); !ok {
						panic(v)
					}
				}
			}()
			dispatch(fs, d, cases, bad)
		}()
		if len(*fs.fatals) != 1 || len(*fs.ran) != 0 {
			t.Errorf("exclusions %q: fatals %q, subtests run %q; want one fatal and nothing run", bad, *fs.fatals, *fs.ran)
		}
	}
}

// fakeSuite records what dispatch does instead of running real
// subtests. Case setup still uses the real t (for TempDir).
type fakeSuite struct {
	t      *testing.T
	path   string
	ran    *[]string
	logs   *[]string
	fatals *[]string
}

func newFakeSuite(t *testing.T) fakeSuite {
	return fakeSuite{t: t, ran: new([]string), logs: new([]string), fatals: new([]string)}
}

func (f fakeSuite) Logf(format string, args ...any) {
	*f.logs = append(*f.logs, f.path+": "+fmt.Sprintf(format, args...))
}

func (f fakeSuite) Fatalf(format string, args ...any) {
	*f.fatals = append(*f.fatals, fmt.Sprintf(format, args...))
	panic(stopCase{})
}

func (f fakeSuite) Run(name string, fn func(s suite)) bool {
	child := f
	child.path = strings.TrimPrefix(f.path+"/"+name, "/")
	*f.ran = append(*f.ran, child.path)
	fn(child)
	return true
}

func (f fakeSuite) caseTB() testing.TB     { return f.t }
func (f fakeSuite) caseReporter() reporter { return f.t }
