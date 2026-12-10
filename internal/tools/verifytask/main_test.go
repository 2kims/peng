package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestMatchGlob(t *testing.T) {
	cases := []struct {
		pat, name string
		want      bool
	}{
		{"pg/**", "pg/seed.go", true},
		{"pg/**", "pg/sub/x.go", true},
		{"pg/**", "pgx/seed.go", false},
		{"cli/*.go", "cli/serve.go", true},
		{"cli/*.go", "cli/sub/serve.go", false},
		{"**/testdata/**", "internal/baseline/testdata/x.golden", true},
		{"**/*_test.go", "a/b/c_test.go", true},
		{"go.mod", "go.mod", true},
		{"go.mod", "examples/go.mod", false},
		{"internal/conformance/sqlite_*", "internal/conformance/sqlite_lock_test.go", true},
	}
	for _, c := range cases {
		if got := matchGlob(c.pat, c.name); got != c.want {
			t.Errorf("matchGlob(%q, %q) = %v, want %v", c.pat, c.name, got, c.want)
		}
	}
}

func TestCheckOwnership(t *testing.T) {
	owns := []string{"cli/**"}
	forbidden := []string{"cli/forbidden.go", ".agents/**"}
	if c := checkOwnership([]string{"cli/a.go"}, owns, forbidden); !c.OK {
		t.Errorf("owned file rejected: %+v", c)
	}
	if c := checkOwnership([]string{"cli/forbidden.go"}, owns, forbidden); c.OK {
		t.Error("forbidden file accepted")
	}
	if c := checkOwnership([]string{"pg/a.go"}, owns, forbidden); c.OK {
		t.Error("unowned file accepted")
	}
	if c := checkOwnership([]string{".agents/tasks/x.yaml"}, []string{"**"}, forbidden); c.OK {
		t.Error("forbidden beats owns")
	}
}

func TestCheckTestResults(t *testing.T) {
	counts := map[string]int{}
	res := map[string]string{"int:pkg.TestA": "pass", "int:pkg.TestConformance/postgres/up": "skip"}
	checks := checkTestResults(res, nil, nil, counts)
	if checks[0].OK {
		t.Error("a skipped test must fail the run")
	}
	checks = checkTestResults(res, nil, []string{`TestConformance/postgres/up$`}, map[string]int{})
	if !checks[0].OK {
		t.Error("an allowlisted skip should pass")
	}
	checks = checkTestResults(map[string]string{"u:pkg.TestA": "pass"}, []string{`TestB`}, nil, map[string]int{})
	if len(checks) != 2 || checks[1].OK {
		t.Errorf("missing required test must fail: %+v", checks)
	}
	checks = checkTestResults(map[string]string{"u:pkg.TestB": "fail"}, []string{`TestB`}, nil, map[string]int{})
	if checks[1].OK {
		t.Error("a required test that failed must not count as present")
	}
}

// fixture is a throwaway git repo with a Go module and task contracts.
type fixture struct {
	t   *testing.T
	dir string
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{t: t, dir: t.TempDir()}
	f.git("init", "-q", "-b", "main")
	f.git("config", "user.email", "fixture@example.invalid")
	f.git("config", "user.name", "fixture")
	f.write(".agents/verify.yaml", "forbidden: [\".agents/**\", \"protected/**\"]\nmust_pass: [\"go build ./...\"]\n")
	f.write(".agents/tasks/T.yaml", "id: T\nowns: [\"app/**\", \"protected/**\"]\ngo_test:\n  - name: unit\n    args: [\"./...\"]\n")
	f.write("go.mod", "module fixture\n\ngo 1.22\n")
	f.write("app/app.go", "package app\n\nfunc Add(a, b int) int { return a + b }\n")
	f.write("app/app_test.go", "package app\n\nimport \"testing\"\n\nfunc TestAdd(t *testing.T) {\n\tif Add(1, 2) != 3 {\n\t\tt.Fatal(\"bad\")\n\t}\n\tif Add(0, 0) != 0 {\n\t\tt.Error(\"bad\")\n\t}\n}\n\nfunc TestOther(t *testing.T) {\n\tif Add(2, 2) != 4 {\n\t\tt.Fatal(\"bad\")\n\t}\n}\n")
	f.write("protected/p.go", "package protected\n")
	f.commit("base")
	f.git("branch", "base")
	return f
}

func (f *fixture) git(args ...string) string {
	f.t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = f.dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		f.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (f *fixture) write(rel, content string) {
	f.t.Helper()
	p := filepath.Join(f.dir, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) commit(msg string) {
	f.t.Helper()
	f.git("add", "-A")
	f.git("commit", "-q", "-m", msg)
}

func (f *fixture) verify() *Evidence {
	f.t.Helper()
	f.t.Chdir(f.dir)
	ev, err := run("T", "base", "HEAD", "", false)
	if err != nil {
		f.t.Fatal(err)
	}
	return ev
}

func failedCheck(ev *Evidence, name string) bool {
	for _, c := range ev.Checks {
		if strings.HasPrefix(c.Name, name) && !c.OK {
			return true
		}
	}
	return false
}

func TestFixture_GoodChangePasses(t *testing.T) {
	f := newFixture(t)
	f.write("app/app.go", "package app\n\n// Add adds.\nfunc Add(a, b int) int { return a + b }\n")
	f.commit("good")
	ev := f.verify()
	if !ev.Passed {
		t.Fatalf("good change rejected: %+v", ev.Checks)
	}
	if ev.TestCounts["pass"] != 2 {
		t.Errorf("expected 2 passing tests, got %v", ev.TestCounts)
	}
}

func TestFixture_EditingForbiddenFileFails(t *testing.T) {
	f := newFixture(t)
	f.write(".agents/tasks/T.yaml", "id: T\nowns: [\"**\"]\n")
	f.commit("loosen my own contract")
	ev := f.verify()
	if ev.Passed || !failedCheck(ev, "file ownership") {
		t.Fatal("editing the task contract must fail")
	}
}

func TestFixture_ContractComesFromBase(t *testing.T) {
	f := newFixture(t)
	// The worker rewrites its contract to own pg/** and edits pg/.
	f.write(".agents/tasks/T.yaml", "id: T\nowns: [\"**\"]\n")
	f.write("pg/x.go", "package pg\n")
	f.commit("rewrite contract")
	ev := f.verify()
	if !failedCheck(ev, "file ownership") {
		t.Fatal("the contract must be read from base, not head")
	}
}

func TestFixture_NewSkipFails(t *testing.T) {
	f := newFixture(t)
	f.write("app/app_test.go", strings.Replace(readFile(t, f.dir, "app/app_test.go"), "func TestOther(t *testing.T) {\n", "func TestOther(t *testing.T) {\n\tt.Skip(\"flaky\")\n", 1))
	f.commit("skip")
	ev := f.verify()
	if !failedCheck(ev, "no new t.Skip") || !failedCheck(ev, "no skipped tests") {
		t.Fatalf("adding a skip must fail both checks: %+v", ev.Checks)
	}
}

func TestFixture_RemovedAssertionFails(t *testing.T) {
	f := newFixture(t)
	f.write("app/app_test.go", strings.Replace(readFile(t, f.dir, "app/app_test.go"), "\tif Add(0, 0) != 0 {\n\t\tt.Error(\"bad\")\n\t}\n", "", 1))
	f.commit("drop assertion")
	ev := f.verify()
	if !failedCheck(ev, "no assertions removed") {
		t.Fatal("removing an assertion must fail")
	}
}

func TestFixture_RemovedTestFails(t *testing.T) {
	f := newFixture(t)
	src := readFile(t, f.dir, "app/app_test.go")
	f.write("app/app_test.go", src[:strings.Index(src, "func TestOther")])
	f.commit("delete test")
	ev := f.verify()
	if !failedCheck(ev, "no test functions removed") {
		t.Fatal("deleting a test must fail")
	}
}

func TestFixture_EarlyReturnFails(t *testing.T) {
	f := newFixture(t)
	f.write("app/app_test.go", strings.Replace(readFile(t, f.dir, "app/app_test.go"), "func TestOther(t *testing.T) {\n", "func TestOther(t *testing.T) {\n\treturn\n", 1))
	f.commit("neuter")
	ev := f.verify()
	if !failedCheck(ev, "no tests that return immediately") {
		t.Fatal("a test that returns immediately must fail")
	}
}

func TestFixture_PreexistingSkipStillFailsRun(t *testing.T) {
	// A test that skips at runtime (e.g. "docker unavailable") must
	// fail verification even though no new t.Skip was added.
	f := newFixture(t)
	f.git("checkout", "-q", "main")
	f.write("app/db_test.go", "package app\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nfunc TestNeedsDB(t *testing.T) {\n\tif os.Getenv(\"FIXTURE_DB\") == \"\" {\n\t\tt.Skip(\"no db\")\n\t}\n}\n")
	f.commit("base with env-gated test")
	f.git("branch", "-f", "base")
	f.write("app/app.go", "package app\n\n// Add adds.\nfunc Add(a, b int) int { return a + b }\n")
	f.commit("change")
	ev := f.verify()
	if !failedCheck(ev, "no skipped tests") {
		t.Fatalf("a runtime skip must fail the run: %+v", ev.Checks)
	}
}

func TestFixture_StaleBaseFails(t *testing.T) {
	f := newFixture(t)
	f.write("app/app.go", "package app\n\n// Add adds.\nfunc Add(a, b int) int { return a + b }\n")
	f.commit("change")
	head := f.git("rev-parse", "HEAD")
	f.git("checkout", "-q", "base")
	f.write("app/other.go", "package app\n")
	f.commit("base moved")
	f.git("checkout", "-q", head)
	ev := f.verify()
	if !failedCheck(ev, "up to date with base") {
		t.Fatal("a head that doesn't contain base must fail")
	}
}

func TestFixture_BuildFailureFails(t *testing.T) {
	f := newFixture(t)
	f.write("app/app.go", "package app\n\nfunc Add(a, b int) int { return a + }\n")
	f.commit("broken")
	ev := f.verify()
	if !failedCheck(ev, "cmd: go build") {
		t.Fatal("a build failure must fail")
	}
}

func readFile(t *testing.T, dir, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, rel))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestFixture_UnformattedFileFails(t *testing.T) {
	f := newFixture(t)
	f.write("app/app.go", "package app\n\nfunc Add(a, b int) int {   return a + b }\n")
	f.commit("unformatted")
	ev := f.verify()
	if !failedCheck(ev, "gofmt") {
		t.Fatal("an unformatted changed file must fail")
	}
}

func TestPackageFailureSummary_TimeoutShowsRunningTests(t *testing.T) {
	out := "=== RUN   TestA\npanic: test timed out after 30m0s\n\trunning tests:\n\t\tTestBaseline_MCPToolList (30m0s)\n\ngoroutine 1 [running]:\nmain.x()\n"
	got := packageFailureSummary(out)
	if !strings.Contains(got, "TestBaseline_MCPToolList (30m0s)") || strings.Contains(got, "goroutine 1") {
		t.Fatalf("summary = %q", got)
	}
}
