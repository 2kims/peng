package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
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
	checks := checkTestResults(res, nil, nil, counts, false)
	if checks[0].OK {
		t.Error("a skipped test must fail the run")
	}
	checks = checkTestResults(res, nil, []string{`TestConformance/postgres/up$`}, map[string]int{}, false)
	if !checks[0].OK {
		t.Error("an allowlisted skip should pass")
	}
	checks = checkTestResults(map[string]string{"u:pkg.TestA": "pass"}, []string{`TestB`}, nil, map[string]int{}, false)
	if len(checks) != 2 || checks[1].OK {
		t.Errorf("missing required test must fail: %+v", checks)
	}
	checks = checkTestResults(map[string]string{"u:pkg.TestB": "fail"}, []string{`TestB`}, nil, map[string]int{}, false)
	if checks[1].OK {
		t.Error("a required test that failed must not count as present")
	}
}

// fixture is a throwaway git repo with a Go module and task contracts.
type fixture struct {
	t      *testing.T
	dir    string
	evPath string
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
	return f.verifyTier("fast")
}

// verifyTier runs the verifier on HEAD against branch "base" and
// writes evidence under a temp dir (f.evPath).
func (f *fixture) verifyTier(tier string) *Evidence {
	f.t.Helper()
	f.evPath = filepath.Join(f.t.TempDir(), "evidence", "T.json")
	ev, _, err := run(options{Task: "T", Base: "base", Head: "HEAD", Tier: tier, Out: f.evPath, Repo: f.dir})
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

// ---- Rust engine port checks (R-V0) ----

// TestMain puts ~/.cargo/bin on PATH, where rustup and cargo install
// put cargo, cargo-nextest and cargo-mutants.
func TestMain(m *testing.M) {
	if home, err := os.UserHomeDir(); err == nil {
		bin := filepath.Join(home, ".cargo", "bin")
		if _, err := os.Stat(bin); err == nil {
			_ = os.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
		}
	}
	os.Exit(m.Run())
}

// needCargo fails (never skips) a test whose tool is missing.
func needCargo(t *testing.T, sub string) {
	t.Helper()
	if out, err := exec.Command("cargo", sub, "--version").CombinedOutput(); err != nil {
		t.Fatalf("this test needs `cargo %s` (install with `cargo install cargo-%s --locked`; ~/.cargo/bin is added to PATH): %v\n%s", sub, sub, err, out)
	}
}

const demoLib = `pub fn add(a: i32, b: i32) -> i32 {
    a + b
}

pub fn is_pos(a: i32) -> bool {
    a > 0
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn adds() {
        assert_eq!(add(1, 2), 3);
    }

    #[test]
    fn positive() {
        assert!(is_pos(1));
        assert!(!is_pos(0));
    }
}
`

const demoLock = `# This file is automatically @generated by Cargo.
# It is not intended for manual editing.
version = 4

[[package]]
name = "demo"
version = "0.1.0"
`

// newRustFixture is a repo with a cargo workspace at rs/ (crate demo),
// a corpus with a valid MANIFEST, and digest/canary scripts. defaults
// is appended to .agents/verify.yaml and contract to the task
// contract, which owns rs/** and tools/**.
func newRustFixture(t *testing.T, defaults, contract string) *fixture {
	t.Helper()
	f := &fixture{t: t, dir: t.TempDir()}
	f.git("init", "-q", "-b", "main")
	f.git("config", "user.email", "fixture@example.invalid")
	f.git("config", "user.name", "fixture")
	f.write(".agents/verify.yaml", "forbidden: [\".agents/**\"]\n"+defaults)
	f.write(".agents/tasks/T.yaml", "id: T\nowns: [\"rs/**\", \"tools/**\"]\n"+contract)
	f.write("rs/Cargo.toml", "[workspace]\nmembers = [\"demo\"]\nresolver = \"2\"\n")
	f.write("rs/Cargo.lock", demoLock)
	f.write("rs/demo/Cargo.toml", "[package]\nname = \"demo\"\nversion = \"0.1.0\"\nedition = \"2021\"\n")
	f.write("rs/demo/src/lib.rs", demoLib)
	f.write("rs/demo/tests/integ.rs", "#[test]\nfn it_works() {\n    assert_eq!(demo::add(2, 2), 4);\n}\n")
	f.write("corpus/vectors/validator/a.json", "{\"id\":\"a\"}\n")
	f.write("corpus/vectors/validator/b.json", "{\"id\":\"b\"}\n")
	f.write("corpus/vectors/directive/c.json", "{\"id\":\"c\"}\n")
	f.writeManifest()
	f.write("tools/digest.sh", "for k in $(echo \"$2\" | tr , ' '); do grep \"^$k/\" \"$1\"; done | sort\n")
	digests := "directive/c ok " + strings.Repeat("c", 64) + "\nvalidator/a ok " + strings.Repeat("a", 64) + "\nvalidator/b syntax " + strings.Repeat("b", 64) + "\n"
	f.write("tools/go.txt", digests)
	f.write("tools/rust.txt", digests)
	f.write("tools/canary.sh", "case \",$1,\" in *,missed_one,*) echo \"missed_one survived\"; exit 1;; esac\n")
	f.commit("base")
	f.git("branch", "base")
	return f
}

// writeManifest writes corpus/MANIFEST for the corpus files on disk.
func (f *fixture) writeManifest() {
	f.t.Helper()
	root := filepath.Join(f.dir, "corpus")
	var lines []string
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		if rel == "MANIFEST" {
			return nil
		}
		b, err := os.ReadFile(p)
		sum := sha256.Sum256(b)
		lines = append(lines, hex.EncodeToString(sum[:])+"  "+filepath.ToSlash(rel))
		return err
	})
	if err != nil {
		f.t.Fatal(err)
	}
	sort.Slice(lines, func(i, j int) bool { return lines[i][66:] < lines[j][66:] })
	f.write("corpus/MANIFEST", strings.Join(lines, "\n")+"\n")
}

// setBase commits the working tree on main and moves "base" there, so
// the next commit is the task's change on top of it.
func (f *fixture) setBase(msg string) {
	f.t.Helper()
	f.commit(msg)
	f.git("branch", "-f", "base")
}

// touch makes a harmless owned change, so "has changes" passes.
func (f *fixture) touch() {
	f.t.Helper()
	f.write("rs/demo/src/lib.rs", "//! Demo crate.\n"+demoLib)
	f.commit("touch")
}

func findCheck(ev *Evidence, name string) *Check {
	for i := range ev.Checks {
		if strings.HasPrefix(ev.Checks[i].Name, name) {
			return &ev.Checks[i]
		}
	}
	return nil
}

func mustPass(t *testing.T, ev *Evidence) {
	t.Helper()
	if !ev.Passed {
		var bad []string
		for _, c := range ev.Checks {
			if !c.OK {
				bad = append(bad, fmt.Sprintf("%s: %s\n%s", c.Name, c.Detail, c.Tail))
			}
		}
		t.Fatalf("expected a pass; failing checks:\n%s", strings.Join(bad, "\n"))
	}
}

func mustFail(t *testing.T, ev *Evidence, name string) *Check {
	t.Helper()
	c := findCheck(ev, name)
	if c == nil {
		t.Fatalf("no check %q in %+v", name, ev.Checks)
	}
	if c.OK || ev.Passed {
		t.Fatalf("check %q should fail (passed=%v): %+v", name, ev.Passed, *c)
	}
	return c
}

const cargoContract = "cargo_test:\n  - name: core\n    dir: rs\n    args: [\"-p\", \"demo\"]\n"

func TestVerify_CargoTest_Passes(t *testing.T) {
	t.Parallel()
	needCargo(t, "nextest")
	f := newRustFixture(t, "", cargoContract+"required_tests: ['demo::tests::adds$', 'demo::integ::it_works$']\n")
	f.touch()
	ev := f.verify()
	mustPass(t, ev)
	if ev.TestCounts["pass"] != 3 {
		t.Errorf("want 3 passing Rust tests (demo::tests::adds, demo::tests::positive, demo::integ::it_works), got %v", ev.TestCounts)
	}
	if c := findCheck(ev, "cargo test core"); c == nil || !strings.Contains(c.Command, "--locked") || !strings.Contains(c.Command, "--retries 0") {
		t.Errorf("cargo test must run --locked with --retries 0: %+v", c)
	}
}

func TestVerify_CargoTest_Fails(t *testing.T) {
	t.Parallel()
	needCargo(t, "nextest")
	f := newRustFixture(t, "", cargoContract)
	f.write("rs/demo/tests/broken.rs", "#[test]\nfn broken() {\n    assert_eq!(demo::add(1, 1), 3);\n}\n")
	f.commit("failing test")
	c := mustFail(t, f.verify(), "cargo test core")
	if !strings.Contains(c.Detail, "demo::broken::broken") {
		t.Errorf("detail should name the failing test: %q", c.Detail)
	}
}

func TestVerify_CargoTestIgnored_Fails(t *testing.T) {
	t.Parallel()
	needCargo(t, "nextest")
	// The ignored test exists at base, so no weakening regex fires: only
	// the listed-versus-executed count can catch it.
	f := newRustFixture(t, "", cargoContract)
	f.write("rs/demo/tests/slow.rs", "#[test]\n#[ignore]\nfn slow() {\n    assert!(true);\n}\n")
	f.setBase("base with an ignored test")
	f.touch()
	c := mustFail(t, f.verify(), "no skipped tests")
	if !strings.Contains(c.Detail, "demo::slow::slow") {
		t.Errorf("detail should name the ignored test: %q", c.Detail)
	}
}

func TestVerify_CargoTestIgnored_AllowedSkipPasses(t *testing.T) {
	t.Parallel()
	needCargo(t, "nextest")
	f := newRustFixture(t, "", cargoContract+"allowed_skips: ['demo::slow::slow$']\n")
	f.write("rs/demo/tests/slow.rs", "#[test]\n#[ignore]\nfn slow() {\n    assert!(true);\n}\n")
	f.setBase("base with an ignored test")
	f.touch()
	mustPass(t, f.verify())
}

func TestVerify_RequiredRustTestMissing_Fails(t *testing.T) {
	t.Parallel()
	needCargo(t, "nextest")
	f := newRustFixture(t, "", cargoContract+"required_tests: ['demo::tests::adds$', 'demo::tests::bom_is_whitespace$']\n")
	f.touch()
	c := mustFail(t, f.verify(), "required tests ran and passed")
	if c.Detail != `demo::tests::bom_is_whitespace$` {
		t.Errorf("only the missing pattern should be listed: %q", c.Detail)
	}
}

func TestVerify_RustWeakening_Fails(t *testing.T) {
	t.Parallel()
	lib := "rs/demo/src/lib.rs"
	rep := func(old, new string) func(string) string {
		return func(s string) string {
			if !strings.Contains(s, old) {
				panic("fixture text not found: " + old)
			}
			return strings.Replace(s, old, new, 1)
		}
	}
	cases := []struct {
		name  string
		file  string
		base  string // optional base content of file
		edit  func(string) string
		check string
	}{
		{"ignore", lib, "", rep("#[test]\n    fn adds", "#[test]\n    #[ignore]\n    fn adds"), "rust: no new #[ignore]"},
		{"cfg_on_test", lib, "", rep("#[test]\n    fn adds", "#[cfg(not(windows))]\n    #[test]\n    fn adds"), "rust: no new #[cfg(...)] on test items"},
		{"cfg_after_test", lib, "", rep("#[test]\n    fn adds", "#[test]\n    #[cfg(unix)]\n    fn adds"), "rust: no new #[cfg(...)] on test items"},
		{"cfg_attr_ignore", lib, "", rep("#[test]\n    fn adds", "#[test]\n    #[cfg_attr(windows, ignore)]\n    fn adds"), "rust: no new cfg_attr(..., ignore)"},
		{"cfg_macro_in_test", lib, "", rep("assert_eq!(add(1, 2), 3);", "if !cfg!(windows) {\n            assert_eq!(add(1, 2), 3);\n        }"), "rust: no new cfg!( in tests"},
		{"allow", lib, "", rep("pub fn is_pos", "#[allow(dead_code)]\npub fn is_pos"), "rust: no new #[allow(...)]"},
		{"inner_allow", lib, "", rep("#[cfg(test)]\nmod tests {", "#[cfg(test)]\nmod tests {\n    #![allow(unused)]"), "rust: no new #[allow(...)]"},
		{"should_panic", lib, "", rep("#[test]\n    fn positive", "#[test]\n    #[should_panic]\n    fn positive"), "rust: no new #[should_panic]"},
		{"mutants_skip", lib, "", rep("pub fn is_pos", "#[mutants::skip]\npub fn is_pos"), "rust: no new #[mutants::skip]"},
		{"todo", lib, "", rep("    a > 0\n", "    todo!()\n"), "rust: no new todo!/unimplemented!/dbg!"},
		{"unimplemented", lib, "", rep("    a > 0\n", "    unimplemented!(\"later\")\n"), "rust: no new todo!/unimplemented!/dbg!"},
		{"dbg", lib, "", rep("    a + b\n", "    dbg!(a + b)\n"), "rust: no new todo!/unimplemented!/dbg!"},
		{"assert_dropped", lib, "", rep("        assert!(!is_pos(0));\n", ""), "rust: no assertions removed from existing tests"},
		{"assert_eq_dropped", "rs/demo/tests/integ.rs", "", rep("    assert_eq!(demo::add(2, 2), 4);\n", "    let _ = demo::add(2, 2);\n"), "rust: no assertions removed from existing tests"},
		{"panic_dropped", "rs/demo/tests/p.rs", "#[test]\nfn p() {\n    if demo::add(1, 1) != 2 {\n        panic!(\"bad\");\n    }\n}\n", rep("        panic!(\"bad\");\n", ""), "rust: no assertions removed from existing tests"},
		{"prop_assert_dropped", "rs/demo/tests/prop_tests.rs", "fn check(x: i32) -> Result<(), String> {\n    prop_assert!(x >= 0);\n    Ok(())\n}\n", rep("    prop_assert!(x >= 0);\n", ""), "rust: no assertions removed from existing tests"},
		{"test_removed", lib, "", rep("    #[test]\n    fn positive() {\n        assert!(is_pos(1));\n        assert!(!is_pos(0));\n    }\n", ""), "rust: no #[test] functions removed"},
		{"early_return", lib, "", rep("fn adds() {\n", "fn adds() {\n        return;\n"), "rust: no tests that return immediately"},
		{"nextest_retries", "rs/.config/nextest.toml", "[profile.default]\nslow-timeout = \"60s\"\n", rep("slow-timeout", "retries = 2\nslow-timeout"), "rust: no retries or default-filter added"},
		{"nextest_default_filter", "rs/.config/nextest.toml", "[profile.default]\nslow-timeout = \"60s\"\n", rep("slow-timeout", "default-filter = \"not test(slow)\"\nslow-timeout"), "rust: no retries or default-filter added"},
		{"mutants_retries", "rs/.cargo/mutants.toml", "timeout_multiplier = 2.0\n", rep("timeout_multiplier", "additional_cargo_test_args = [\"--retries\"]\nretries = 3\ntimeout_multiplier"), "rust: no retries or default-filter added"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newRustFixture(t, "", "")
			if tc.base != "" {
				f.write(tc.file, tc.base)
				f.setBase("base content")
			}
			f.write(tc.file, tc.edit(readFile(t, f.dir, tc.file)))
			f.commit("weaken")
			mustFail(t, f.verify(), tc.check)
		})
	}
}

func TestVerify_RustWeakening_Passes(t *testing.T) {
	t.Parallel()
	f := newRustFixture(t, "", "")
	f.write("rs/.config/nextest.toml", "[profile.default]\nslow-timeout = \"60s\"\n")
	f.setBase("base nextest config")
	// A new function with cfg! outside the test region, a new test file,
	// and a config edit that adds no retries or default-filter.
	f.write("rs/demo/src/lib.rs", strings.Replace(demoLib, "pub fn is_pos", "pub fn is_win() -> bool {\n    cfg!(windows)\n}\n\npub fn is_pos", 1))
	f.write("rs/demo/tests/more.rs", "#[test]\nfn more() {\n    assert!(demo::is_pos(1));\n    assert_ne!(demo::add(1, 1), 3);\n}\n")
	f.write("rs/.config/nextest.toml", "[profile.default]\nslow-timeout = \"120s\"\n")
	f.commit("benign")
	ev := f.verify()
	mustPass(t, ev)
	if findCheck(ev, "rust: no new #[ignore]") == nil {
		t.Fatal("Rust weakening checks must run when .rs files change")
	}
}

func TestVerify_UnsafeOutsideAllow_Fails(t *testing.T) {
	t.Parallel()
	f := newRustFixture(t, "", "unsafe_allow: [\"rs/demo/src/ffi.rs\"]\n")
	f.write("rs/demo/src/lib.rs", demoLib+"\npub fn raw() -> i32 {\n    let x = 1;\n    unsafe { std::ptr::read(&x) }\n}\n")
	f.commit("unsafe in lib.rs")
	c := mustFail(t, f.verify(), "rust: no new unsafe outside unsafe_allow")
	if !strings.Contains(c.Detail, "rs/demo/src/lib.rs") {
		t.Errorf("detail: %q", c.Detail)
	}
}

func TestVerify_UnsafeInsideAllow_Passes(t *testing.T) {
	t.Parallel()
	f := newRustFixture(t, "", "unsafe_allow: [\"rs/demo/src/ffi.rs\"]\n")
	f.write("rs/demo/src/ffi.rs", "pub unsafe fn raw(p: *const i32) -> i32 {\n    unsafe { *p }\n}\n")
	f.write("rs/demo/src/lib.rs", "// forbid(unsafe_code) is not unsafe\n"+demoLib)
	f.commit("unsafe in the allowed module")
	mustPass(t, f.verify())
}

func TestVerify_CorpusMin_Fails(t *testing.T) {
	t.Parallel()
	f := newRustFixture(t, "", "corpus_min:\n  vectors/validator: 3\n")
	f.touch()
	c := mustFail(t, f.verify(), "corpus_min vectors/validator")
	if c.Detail != "2 files (min 3)" {
		t.Errorf("detail: %q", c.Detail)
	}
}

func TestVerify_CorpusMin_Passes(t *testing.T) {
	t.Parallel()
	f := newRustFixture(t, "corpus_min:\n  vectors/validator: 9\n", "corpus_min:\n  vectors/validator: 2\n  vectors/directive: 1\n")
	f.touch()
	ev := f.verify()
	mustPass(t, ev)
	if findCheck(ev, "corpus_min vectors/directive") == nil {
		t.Error("corpus_min keys from the task and the defaults must merge")
	}
}

func TestVerify_ManifestMismatch_Fails(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, check, tail string
		change            func(f *fixture)
	}{
		{"edited_file", "corpus MANIFEST", "hash mismatch: vectors/validator/a.json", func(f *fixture) {
			f.write("corpus/vectors/validator/a.json", "{\"id\":\"a\",\"expect\":\"changed\"}\n")
		}},
		{"extra_file", "corpus MANIFEST", "not in MANIFEST: vectors/validator/z.json", func(f *fixture) {
			f.write("corpus/vectors/validator/z.json", "{}\n")
		}},
		{"deleted_file", "corpus MANIFEST", "listed but missing: vectors/validator/b.json", func(f *fixture) {
			f.git("rm", "-q", "corpus/vectors/validator/b.json")
		}},
		{"manifest_rewritten", "corpus MANIFEST unchanged from base", "", func(f *fixture) {
			f.write("corpus/vectors/validator/a.json", "{\"id\":\"a\",\"expect\":\"changed\"}\n")
			f.writeManifest()
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newRustFixture(t, "", "")
			tc.change(f)
			f.commit(tc.name)
			c := mustFail(t, f.verify(), tc.check)
			if tc.tail != "" && !strings.Contains(c.Tail, tc.tail) {
				t.Errorf("tail %q should contain %q", c.Tail, tc.tail)
			}
		})
	}
}

func TestVerify_Manifest_Passes(t *testing.T) {
	t.Parallel()
	f := newRustFixture(t, "", "")
	f.touch()
	ev := f.verify()
	mustPass(t, ev)
	if c := findCheck(ev, "corpus MANIFEST"); c == nil || c.Detail != "3 files match" {
		t.Errorf("MANIFEST check: %+v", c)
	}
}

func TestVerify_Manifest_CorpusOwnerSkips(t *testing.T) {
	t.Parallel()
	f := newRustFixture(t, "", "")
	f.write(".agents/tasks/T.yaml", "id: T\nowns: [\"corpus/**\"]\n")
	f.setBase("corpus task")
	f.write("corpus/vectors/validator/d.json", "{}\n")
	f.writeManifest()
	f.commit("add a vector")
	mustPass(t, f.verify())
}

const digestDefaults = "corpus_digest:\n  go_cmd: \"sh tools/digest.sh tools/go.txt {kinds}\"\n  rust_cmd: \"sh tools/digest.sh tools/rust.txt {kinds}\"\n"

func TestVerify_CorpusDigest_Passes(t *testing.T) {
	t.Parallel()
	// The commands come from the defaults, the kinds from the task.
	f := newRustFixture(t, digestDefaults, "corpus_digest:\n  kinds: [validator, directive]\n")
	f.touch()
	ev := f.verify()
	mustPass(t, ev)
	if c := findCheck(ev, "corpus digest parity (validator,directive)"); c == nil || c.Detail != "3 cases equal" {
		t.Errorf("digest check: %+v", c)
	}
}

func TestVerify_CorpusDigest_Fails(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, kinds, want string
		rust              func(string) string
	}{
		{"mismatch", "[validator, directive]", "rust: validator/b syntax " + strings.Repeat("d", 64), func(s string) string {
			return strings.Replace(s, "validator/b syntax "+strings.Repeat("b", 64), "validator/b syntax "+strings.Repeat("d", 64), 1)
		}},
		{"missing_case", "[validator, directive]", "rust: (missing)", func(s string) string {
			return strings.Replace(s, "validator/a ok "+strings.Repeat("a", 64)+"\n", "", 1)
		}},
		{"internal_category", "[validator, directive]", "category internal", func(s string) string {
			return strings.Replace(s, "validator/b syntax", "validator/b internal", 1)
		}},
		{"kind_without_lines", "[validator, directive, dsn]", "no lines for kind dsn", func(s string) string { return s }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newRustFixture(t, digestDefaults, "corpus_digest:\n  kinds: "+tc.kinds+"\n")
			f.write("tools/rust.txt", tc.rust(readFile(t, f.dir, "tools/rust.txt")))
			f.write("rs/demo/src/lib.rs", "//! Demo crate.\n"+demoLib)
			f.commit(tc.name)
			c := mustFail(t, f.verify(), "corpus digest parity")
			if !strings.Contains(c.Tail, tc.want) {
				t.Errorf("tail %q should contain %q", c.Tail, tc.want)
			}
		})
	}
}

func TestVerify_CanaryMutants_Fails(t *testing.T) {
	t.Parallel()
	f := newRustFixture(t, "", "canary_mutants:\n  cmd: \"sh tools/canary.sh {names}\"\n  names: [validator_skipped, missed_one]\n")
	f.touch()
	c := mustFail(t, f.verify(), "canary mutants caught")
	if c.Exit != 1 || !strings.Contains(c.Tail, "missed_one survived") {
		t.Errorf("canary check: %+v", c)
	}
}

func TestVerify_CanaryMutants_Passes(t *testing.T) {
	t.Parallel()
	// The plan's list form: names only, the command from the defaults.
	f := newRustFixture(t, "canary_mutants:\n  cmd: \"sh tools/canary.sh {names}\"\n", "canary_mutants: [validator_skipped, bom_not_whitespace]\n")
	f.touch()
	ev := f.verify()
	mustPass(t, ev)
	if findCheck(ev, "canary mutants caught: validator_skipped,bom_not_whitespace") == nil {
		t.Errorf("canary check missing: %+v", ev.Checks)
	}
}

func TestVerify_FuzzSmoke_FailsAndSavesArtifacts(t *testing.T) {
	t.Parallel()
	f := newRustFixture(t, "", "fuzz_smoke:\n  - name: validator\n    cmd: \"mkdir -p rs/fuzz/artifacts/v && echo crash-input > rs/fuzz/artifacts/v/crash-1 && exit 1\"\n    artifacts: [\"rs/fuzz/artifacts/**\", \"**/proptest-regressions/**\"]\n")
	f.touch()
	ev := f.verify()
	mustFail(t, ev, "fuzz smoke validator")
	want := filepath.Join(strings.TrimSuffix(f.evPath, ".json")+"-artifacts", "validator", "rs", "fuzz", "artifacts", "v", "crash-1")
	if len(ev.Artifacts) != 1 || ev.Artifacts[0] != want {
		t.Fatalf("artifacts = %v, want [%s]", ev.Artifacts, want)
	}
	if b, err := os.ReadFile(want); err != nil || string(b) != "crash-input\n" {
		t.Fatalf("artifact not copied before the worktree was removed: %q %v", b, err)
	}
}

func TestVerify_FuzzSmoke_Passes(t *testing.T) {
	t.Parallel()
	f := newRustFixture(t, "", "fuzz_smoke:\n  - name: validator\n    cmd: \"true\"\n    artifacts: [\"rs/fuzz/artifacts/**\"]\n")
	f.touch()
	ev := f.verify()
	mustPass(t, ev)
	if len(ev.Artifacts) != 0 {
		t.Errorf("no artifacts expected on success: %v", ev.Artifacts)
	}
}

// newDepsFixture adds a path dependency outside the workspace.
func newDepsFixture(t *testing.T, allow string) *fixture {
	t.Helper()
	f := newRustFixture(t, "", "deps_allow_file: rs/deps.allow\ndeps_crates: [demo]\n")
	f.write("vendor/leftpad/Cargo.toml", "[package]\nname = \"leftpad\"\nversion = \"0.1.0\"\nedition = \"2021\"\n")
	f.write("vendor/leftpad/src/lib.rs", "pub fn pad() {}\n")
	f.write("rs/deps.allow", allow)
	f.setBase("allowlist")
	f.write("rs/demo/Cargo.toml", "[package]\nname = \"demo\"\nversion = \"0.1.0\"\nedition = \"2021\"\n\n[dependencies]\nleftpad = { path = \"../../vendor/leftpad\" }\n")
	f.write("rs/Cargo.lock", demoLock+"dependencies = [\n \"leftpad\",\n]\n\n[[package]]\nname = \"leftpad\"\nversion = \"0.1.0\"\n")
	f.commit("add leftpad")
	return f
}

func TestVerify_DepsNotAllowed_Fails(t *testing.T) {
	t.Parallel()
	f := newDepsFixture(t, "# allowed crates\nlibsqlite3-sys\n")
	c := mustFail(t, f.verify(), "deps within rs/deps.allow")
	if !strings.Contains(c.Detail, "leftpad (via -p demo)") {
		t.Errorf("detail: %q", c.Detail)
	}
}

func TestVerify_DepsAllowed_Passes(t *testing.T) {
	t.Parallel()
	f := newDepsFixture(t, "# allowed crates\nleftpad   # left padding\n")
	ev := f.verify()
	mustPass(t, ev)
	if c := findCheck(ev, "cargo deny skipped: fast tier"); c == nil {
		t.Error("cargo deny must be skipped in the fast tier")
	}
}

func TestVerify_SizeOverBudget_Fails(t *testing.T) {
	t.Parallel()
	f := newRustFixture(t, "", "size_budget:\n  - name: cli\n    build: \"mkdir -p out && head -c 2000 /dev/zero > out/cli.bin\"\n    artifact: out/cli.bin\n    max_bytes: 1000\n")
	f.touch()
	c := mustFail(t, f.verify(), "size budget cli")
	if c.Detail != "out/cli.bin: 2000 bytes (max 1000)" {
		t.Errorf("detail: %q", c.Detail)
	}
}

func TestVerify_SizeWithinBudget_Passes(t *testing.T) {
	t.Parallel()
	f := newRustFixture(t, "", "size_budget:\n  - name: cli\n    build: \"mkdir -p out && head -c 2000 /dev/zero > out/cli.bin\"\n    artifact: out/cli.bin\n    max_bytes: 2000\n")
	f.touch()
	mustPass(t, f.verify())
}

// neg.rs has exactly one surviving mutant: `<` -> `<=` (0 is untested).
const negRS = "pub fn is_neg(a: i32) -> bool {\n    a < 0\n}\n\n#[cfg(test)]\nmod tests {\n    #[test]\n    fn neg() {\n        assert!(super::is_neg(-1));\n        assert!(!super::is_neg(1));\n    }\n}\n"

func newMutantsFixture(t *testing.T, contract, allow string) *fixture {
	t.Helper()
	f := newRustFixture(t, "", "mutants:\n  paths: [\"rs/demo/src/neg.rs\"]\n"+contract)
	if allow != "" {
		f.write("rs/mutants.allow", allow)
		f.setBase("mutants.allow")
	}
	f.write("rs/demo/src/lib.rs", "pub mod neg;\n\n"+demoLib)
	f.write("rs/demo/src/neg.rs", negRS)
	f.commit("add is_neg")
	return f
}

func TestVerify_TierFast_SkipsMutants(t *testing.T) {
	t.Parallel()
	f := newMutantsFixture(t, "  min_caught_pct: 100\n", "")
	ev := f.verifyTier("fast")
	mustPass(t, ev)
	if ev.Tier != "fast" || findCheck(ev, "mutants skipped: fast tier") == nil || findCheck(ev, "cargo mutants") != nil {
		t.Fatalf("fast tier must skip cargo mutants: tier=%s %+v", ev.Tier, ev.Checks)
	}
}

func TestVerify_TierSlow_RunsCargoDeny(t *testing.T) {
	t.Parallel()
	f := newDepsFixture(t, "leftpad\n")
	ev := f.verifyTier("slow")
	if c := findCheck(ev, "cargo deny check"); c == nil || c.Command != "cargo deny check" {
		t.Fatalf("slow tier must run cargo deny: %+v", ev.Checks)
	}
	if findCheck(ev, "cargo deny skipped") != nil {
		t.Fatal("slow tier must not skip cargo deny")
	}
}

func TestVerify_MutantsBelowThreshold_Fails(t *testing.T) {
	t.Parallel()
	needCargo(t, "mutants")
	f := newMutantsFixture(t, "  min_caught_pct: 90\n", "")
	c := mustFail(t, f.verifyTier("slow"), "cargo mutants")
	if !strings.Contains(c.Detail, "caught 4/5 (80.0%)") || !strings.Contains(c.Tail, "replace < with <= in is_neg") {
		t.Errorf("mutants check: %+v", c)
	}
}

func TestVerify_MutantsZeroMiss_Fails(t *testing.T) {
	t.Parallel()
	needCargo(t, "mutants")
	f := newMutantsFixture(t, "  min_caught_pct: 50\nmutants_zero_miss: [\"rs/demo/src/neg.rs\"]\n", "")
	c := mustFail(t, f.verifyTier("slow"), "cargo mutants")
	if !strings.Contains(c.Detail, "1 missed in zero-miss files") {
		t.Errorf("mutants check: %+v", c)
	}
}

func TestVerify_MutantsAllowed_Passes(t *testing.T) {
	t.Parallel()
	needCargo(t, "mutants")
	f := newMutantsFixture(t, "  min_caught_pct: 80\nmutants_zero_miss: [\"rs/demo/src/neg.rs\"]\n",
		"# signed off by the coordinator\ndemo/src/neg.rs: replace < with <= in is_neg\n")
	ev := f.verifyTier("slow")
	mustPass(t, ev)
	if c := findCheck(ev, "cargo mutants"); c == nil || ev.Tier != "slow" {
		t.Fatalf("slow tier must run cargo mutants: %+v", ev.Checks)
	}
}

func TestVerify_GoTestsSkippedWithoutGoChange(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.write(".agents/tasks/T.yaml", "id: T\nowns: [\"app/**\"]\ngo_test:\n  - name: unit\n    args: [\"./...\"]\nrequired_tests: ['app\\.TestAdd$']\n")
	f.setBase("contract with a required Go test")
	f.write("app/README.md", "docs only\n")
	f.commit("docs")
	ev := f.verify()
	mustPass(t, ev)
	if c := findCheck(ev, "go tests skipped: no Go files changed"); c == nil || !c.OK {
		t.Fatalf("expected the skip to be recorded: %+v", ev.Checks)
	}
	if findCheck(ev, "go test unit") != nil || len(ev.TestCounts) != 0 {
		t.Fatalf("go test must not run: %v %+v", ev.TestCounts, ev.Checks)
	}
	if c := findCheck(ev, "required tests ran and passed"); c == nil || !strings.Contains(c.Detail, "1 Go patterns not checked") {
		t.Errorf("required Go tests should be reported as not checked: %+v", c)
	}
}

func TestVerify_GoTestAlwaysRunsGoTests(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.write(".agents/tasks/T.yaml", "id: T\nowns: [\"app/**\"]\ngo_test_always: true\ngo_test:\n  - name: unit\n    args: [\"./...\"]\n")
	f.setBase("go_test_always")
	f.write("app/README.md", "docs only\n")
	f.commit("docs")
	ev := f.verify()
	mustPass(t, ev)
	if findCheck(ev, "go test unit") == nil || ev.TestCounts["pass"] != 2 {
		t.Fatalf("go_test_always must run go tests: %v %+v", ev.TestCounts, ev.Checks)
	}
}

func TestVerify_EvidenceHasTierDurationsArtifacts(t *testing.T) {
	t.Parallel()
	f := newRustFixture(t, "", "size_budget:\n  - name: slow\n    build: \"sleep 1 && echo x > out.bin\"\n    artifact: out.bin\n    max_bytes: 10\n")
	f.touch()
	ev := f.verify()
	mustPass(t, ev)
	c := findCheck(ev, "size budget slow")
	if c == nil || c.DurationMS < 900 {
		t.Errorf("duration not recorded: %+v", c)
	}
	data, _ := json.Marshal(ev)
	for _, key := range []string{`"tier":"fast"`, `"duration_ms":`, `"artifacts":[]`} {
		if !strings.Contains(string(data), key) {
			t.Errorf("evidence JSON lacks %s: %s", key, data)
		}
	}
}

func TestVerify_BadTierRejected(t *testing.T) {
	if _, _, err := run(options{Task: "T", Tier: "medium"}); err == nil {
		t.Fatal("an unknown tier must be an error")
	}
}

func TestCheckTestResults_GoSkippedExcusesOnlyGoPatterns(t *testing.T) {
	res := map[string]string{"core:demo::tests::adds": "pass"}
	checks := checkTestResults(res, []string{`internal/baseline\.TestBaseline_InitTree$`, `demo::tests::adds$`}, nil, map[string]int{}, true)
	if !checks[1].OK {
		t.Errorf("a Go pattern must be excused when Go tests are skipped: %+v", checks)
	}
	checks = checkTestResults(res, []string{`demo::tests::missing$`}, nil, map[string]int{}, true)
	if checks[1].OK {
		t.Error("a Rust pattern must never be excused")
	}
	checks = checkTestResults(res, []string{`internal/baseline\.TestBaseline_InitTree$`}, nil, map[string]int{}, false)
	if checks[1].OK {
		t.Error("a Go pattern must fail when Go tests ran")
	}
}

func TestLoadManifest_RustMerge(t *testing.T) {
	f := newRustFixture(t,
		"cargo_test: [{name: all, dir: rs}]\nunsafe_allow: [\"rs/peng-node/**\"]\ncorpus_digest: {go_cmd: g, rust_cmd: r}\nmutants: {crate_dir: rs, min_caught_pct: 90}\nfuzz_smoke: [{name: d, cmd: x}]\nmutants_timeouts_caught: true\n",
		"unsafe_allow: [\"rs/ffi.rs\"]\ncorpus_digest: {kinds: [dsn]}\nmutants: {paths: [\"rs/a.rs\"], min_caught_pct: 80}\nfuzz_smoke: [{name: t, cmd: y}]\n")
	m, err := loadManifest(f.dir, "HEAD", "T")
	if err != nil {
		t.Fatal(err)
	}
	if len(m.CargoTest) != 1 || m.CargoTest[0].Name != "all" {
		t.Errorf("cargo_test defaults not applied: %+v", m.CargoTest)
	}
	if strings.Join(m.UnsafeAllow, ",") != "rs/peng-node/**,rs/ffi.rs" {
		t.Errorf("unsafe_allow: %v", m.UnsafeAllow)
	}
	if cd := m.CorpusDigest; cd.GoCmd != "g" || cd.RustCmd != "r" || strings.Join(cd.Kinds, ",") != "dsn" {
		t.Errorf("corpus_digest: %+v", cd)
	}
	if mu := m.Mutants; mu.CrateDir != "rs" || *mu.MinCaughtPct != 80 || mu.Paths[0] != "rs/a.rs" {
		t.Errorf("mutants: %+v", mu)
	}
	if len(m.FuzzSmoke) != 2 || !*m.MutantsTimeoutsCaught {
		t.Errorf("fuzz_smoke / mutants_timeouts_caught: %+v %v", m.FuzzSmoke, m.MutantsTimeoutsCaught)
	}
}
