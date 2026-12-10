package main

// Checks for the Rust engine port (docs/rust-engine-plan-WIP.md 5.6):
// cargo nextest runs, Rust weakening regexes, unsafe, the dependency
// allowlist and cargo-mutants.

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// rustWorkspace is the cargo workspace, relative to the repository root.
const rustWorkspace = "rs"

// nextestProfile is the profile verifytask adds through
// --tool-config-file. JUnit lands in <target>/nextest/<profile>/.
const nextestProfile = "verifytask"

const nextestToolConfig = `[profile.verifytask]
retries = 0
fail-fast = false

[profile.verifytask.junit]
path = "junit.xml"
`

// rustTestAttr matches a test attribute: #[test], #[tokio::test(...)].
const rustTestAttr = `#\[(?:\w+::)*test\b[^\]]*\]`

// rustAttrs matches further attributes and comments between a test
// attribute and its fn.
const rustAttrs = `(?:(?:#\[[^\]]*\]|//[^\n]*)\s*)*`

const rustFnHead = `(?:pub(?:\([^)]*\))?\s+)?(?:async\s+)?(?:unsafe\s+)?fn\s+`

var (
	rsFileRE       = regexp.MustCompile(`\.rs$`)
	rsTestRegionRE = regexp.MustCompile(`#\[cfg\(test\)\]|` + rustTestAttr)
	rsAssertRE     = regexp.MustCompile(`\b(?:assert\w*|debug_assert\w*|prop_assert\w*|panic)!`)
	rsTestFnRE     = regexp.MustCompile(rustTestAttr + `\s*` + rustAttrs + rustFnHead + `(\w+)`)
	rsEarlyRetRE   = regexp.MustCompile(rustTestAttr + `\s*` + rustAttrs + rustFnHead +
		`\w+\s*(?:<[^>]*>)?\s*\([^)]*\)\s*(?:->\s*[^{]+)?\{\s*return\b`)
	rsUnsafeRE     = regexp.MustCompile(`\bunsafe\s*(?:\{|\(|fn\b|impl\b|trait\b|extern\b)`)
	rsToolConfRE   = regexp.MustCompile(`\b(?:retries|default-filter)\s*=`)
	mutantsLocRE   = regexp.MustCompile(`^([^:]+):\d+:\d+: `)
	unsafeNameChar = regexp.MustCompile(`[^A-Za-z0-9._-]+`)
)

// rustAdded are the patterns whose count may not grow in a changed .rs
// file. testOnly patterns are counted in the test region only.
var rustAdded = []struct {
	name     string
	re       *regexp.Regexp
	testOnly bool
}{
	{"no new #[ignore]", regexp.MustCompile(`#\[\s*ignore\b`), false},
	{"no new #[cfg(...)] on test items", regexp.MustCompile(
		`#\[\s*cfg\s*\([^\]]*\]\s*` + rustAttrs + `#\[(?:\w+::)*test\b|` +
			rustTestAttr + `\s*` + rustAttrs + `#\[\s*cfg\s*\(`), false},
	{"no new cfg_attr(..., ignore)", regexp.MustCompile(`cfg_attr\s*\([^\]]*\bignore\b`), false},
	{"no new cfg!( in tests", regexp.MustCompile(`\bcfg!\s*\(`), true},
	{"no new #[allow(...)]", regexp.MustCompile(`#!?\[\s*(?:allow|expect)\s*\(`), false},
	{"no new #[should_panic]", regexp.MustCompile(`#\[\s*should_panic\b`), false},
	{"no new #[mutants::skip]", regexp.MustCompile(`#\[\s*mutants::skip\s*\]`), false},
	{"no new todo!/unimplemented!/dbg!", regexp.MustCompile(`\b(?:todo|unimplemented|dbg)!\s*[(\[{]`), false},
}

// isRustTestPath reports files that are tests as a whole: anything
// under tests/ or benches/, and tests.rs, test.rs, *_test.rs, *_tests.rs.
func isRustTestPath(p string) bool {
	segs := strings.Split(p, "/")
	for _, s := range segs[:len(segs)-1] {
		if s == "tests" || s == "benches" {
			return true
		}
	}
	b := segs[len(segs)-1]
	return b == "tests.rs" || b == "test.rs" || strings.HasSuffix(b, "_test.rs") || strings.HasSuffix(b, "_tests.rs")
}

// rustTestRegion is the part of a file that is test code: the whole
// file for a test path, otherwise everything from the first
// #[cfg(test)] or test attribute on.
func rustTestRegion(p, src string) string {
	if isRustTestPath(p) {
		return src
	}
	if loc := rsTestRegionRE.FindStringIndex(src); loc != nil {
		return src[loc[0]:]
	}
	return ""
}

func isRustToolConfig(p string) bool {
	b := path.Base(p)
	return b == "nextest.toml" || b == "mutants.toml" ||
		(strings.Contains(p, ".config/nextest") && strings.HasSuffix(b, ".toml"))
}

// checkRustWeakening is checkWeakening for Rust: counted base versus
// head per changed file. It returns nothing when no .rs file or
// nextest/mutants config changed.
func checkRustWeakening(repo, base, head string, changed []string, m *Manifest) []Check {
	added := make([][]string, len(rustAdded))
	var assertDrops, removed, earlyRet, toolConf, unsafeAdded []string
	relevant := false
	for _, f := range changed {
		if isRustToolConfig(f) {
			relevant = true
			if d := countAt(repo, head, f, rsToolConfRE) - countAt(repo, base, f, rsToolConfRE); d > 0 {
				toolConf = append(toolConf, fmt.Sprintf("%s (+%d retries/default-filter)", f, d))
			}
			continue
		}
		if !rsFileRE.MatchString(f) {
			continue
		}
		relevant = true
		baseSrc := showFile(repo, base, f)
		headSrc := showFile(repo, head, f)
		baseTest, headTest := rustTestRegion(f, baseSrc), rustTestRegion(f, headSrc)
		for i, p := range rustAdded {
			b, h := baseSrc, headSrc
			if p.testOnly {
				b, h = baseTest, headTest
			}
			if d := len(p.re.FindAllStringIndex(h, -1)) - len(p.re.FindAllStringIndex(b, -1)); d > 0 {
				added[i] = append(added[i], fmt.Sprintf("%s (+%d)", f, d))
			}
		}
		if !matchAny(m.UnsafeAllow, f) {
			if d := len(rsUnsafeRE.FindAllStringIndex(headSrc, -1)) - len(rsUnsafeRE.FindAllStringIndex(baseSrc, -1)); d > 0 {
				unsafeAdded = append(unsafeAdded, fmt.Sprintf("%s (+%d)", f, d))
			}
		}
		if baseTest != "" && !m.AllowAssertionDrop {
			if b, h := len(rsAssertRE.FindAllStringIndex(baseTest, -1)), len(rsAssertRE.FindAllStringIndex(headTest, -1)); h < b {
				assertDrops = append(assertDrops, fmt.Sprintf("%s (%d -> %d)", f, b, h))
			}
		}
		headFns := map[string]bool{}
		for _, mm := range rsTestFnRE.FindAllStringSubmatch(headSrc, -1) {
			headFns[mm[1]] = true
		}
		for _, mm := range rsTestFnRE.FindAllStringSubmatch(baseSrc, -1) {
			n := mm[1]
			if !headFns[n] && !contains(m.AllowRemovedTests, n) && !contains(m.AllowRemovedTests, f+":"+n) && !rustFnElsewhere(repo, head, n) {
				removed = append(removed, f+":"+n)
			}
		}
		if len(rsEarlyRetRE.FindAllStringIndex(headSrc, -1)) > len(rsEarlyRetRE.FindAllStringIndex(baseSrc, -1)) {
			earlyRet = append(earlyRet, f)
		}
	}
	if !relevant {
		return nil
	}
	mk := func(name string, bad []string) Check {
		if len(bad) == 0 {
			return Check{Name: "rust: " + name, OK: true}
		}
		return Check{Name: "rust: " + name, OK: false, Detail: strings.Join(bad, ", ")}
	}
	var checks []Check
	for i, p := range rustAdded {
		checks = append(checks, mk(p.name, added[i]))
	}
	return append(checks,
		mk("no assertions removed from existing tests", assertDrops),
		mk("no #[test] functions removed", removed),
		mk("no tests that return immediately", earlyRet),
		mk("no retries or default-filter added to nextest/mutants config", toolConf),
		mk("no new unsafe outside unsafe_allow", unsafeAdded),
	)
}

// rustFnElsewhere reports whether a fn of that name exists in any .rs
// file at rev (tests may move between files).
func rustFnElsewhere(repo, rev, name string) bool {
	out, err := git(repo, "grep", "-l", "-E", `fn[[:space:]]+`+name+`[[:space:]]*[(<]`, rev, "--", "*.rs")
	return err == nil && out != ""
}

func safeName(s string) string {
	if s = unsafeNameChar.ReplaceAllString(s, "_"); s == "" {
		return "unnamed"
	}
	return s
}

type nextestList struct {
	BuildMeta struct {
		TargetDir string `json:"target-directory"`
	} `json:"rust-build-meta"`
	Suites map[string]struct {
		BinaryID  string `json:"binary-id"`
		Testcases map[string]struct {
			Ignored     bool `json:"ignored"`
			FilterMatch struct {
				Status string `json:"status"`
				Reason string `json:"reason"`
			} `json:"filter-match"`
		} `json:"testcases"`
	} `json:"rust-suites"`
}

type junitReport struct {
	Suites []struct {
		Name  string `xml:"name,attr"`
		Cases []struct {
			Name    string    `xml:"name,attr"`
			Failure *junitMsg `xml:"failure"`
			Error   *junitMsg `xml:"error"`
			Skipped *junitMsg `xml:"skipped"`
			Out     string    `xml:"system-out"`
			Err     string    `xml:"system-err"`
		} `xml:"testcase"`
	} `xml:"testsuite"`
}

type junitMsg struct {
	Message string `xml:"message,attr"`
	Body    string `xml:",chardata"`
}

func cargoToolMissing(sub, install string) string {
	if err := exec.Command("cargo", sub, "--version").Run(); err != nil {
		return fmt.Sprintf("cargo-%s is not installed or not on PATH (%v); install it with `%s`", sub, err, install)
	}
	return ""
}

// runCargoTest runs `cargo nextest run` with JUnit output and returns
// each test's result keyed "<binary-id>::<test path>", where binary-id
// is nextest's: "<crate>" for lib unit tests, "<crate>::<file stem>"
// for tests/*.rs, "<crate>::bin/<name>" for binaries. Tests that
// `cargo nextest list` (same args) reports and that did not execute
// (ignored, or excluded by a default-filter) are recorded as "skip";
// tests excluded by an explicit filter in Args are not.
func runCargoTest(wt, scratch string, r CargoTestRun) (Check, map[string]string) {
	c := Check{Name: "cargo test " + r.Name}
	if msg := cargoToolMissing("nextest", "cargo install cargo-nextest --locked"); msg != "" {
		c.Detail = msg
		return c, nil
	}
	dir := r.Dir
	if dir == "" {
		dir = rustWorkspace
	}
	cdir := filepath.Join(wt, filepath.FromSlash(dir))
	args := append([]string{}, r.Args...)
	if !contains(args, "--locked") {
		args = append(args, "--locked")
	}
	cfg := filepath.Join(scratch, "nextest-"+safeName(r.Name)+".toml")
	if err := os.WriteFile(cfg, []byte(nextestToolConfig), 0o644); err != nil {
		c.Detail = err.Error()
		return c, nil
	}
	common := []string{"--tool-config-file", "verifytask:" + cfg, "--profile", nextestProfile}

	listArgs := append(append(append([]string{"nextest", "list"}, args...), "--message-format", "json"), common...)
	list := exec.Command("cargo", listArgs...)
	list.Dir = cdir
	var listErr bytes.Buffer
	list.Stderr = &listErr
	listOut, err := list.Output()
	var listed nextestList
	if err == nil {
		err = json.Unmarshal(listOut, &listed)
	}
	if err != nil {
		c.Command = "cargo " + strings.Join(listArgs, " ")
		c.Exit = exitCode(err)
		c.Detail = "cargo nextest list failed: " + err.Error()
		c.Tail = tail(listErr.String()+string(listOut), 30)
		return c, nil
	}
	junitPath := filepath.Join(listed.BuildMeta.TargetDir, "nextest", nextestProfile, "junit.xml")
	_ = os.Remove(junitPath)

	runArgs := append(append(append([]string{"nextest", "run"}, args...), "--no-fail-fast", "--retries", "0"), common...)
	c.Command = "cargo " + strings.Join(runArgs, " ")
	cmd := exec.Command("cargo", runArgs...)
	cmd.Dir = cdir
	out, runErr := cmd.CombinedOutput()

	res := map[string]string{}
	raw, err := os.ReadFile(junitPath)
	var rep junitReport
	if err == nil {
		err = xml.Unmarshal(raw, &rep)
	}
	if err != nil {
		c.Exit = exitCode(runErr)
		c.Detail = "no JUnit report from cargo nextest run: " + err.Error()
		c.Tail = tail(string(out), 30)
		return c, nil
	}
	var failed []string
	var failTail strings.Builder
	passed := 0
	for _, s := range rep.Suites {
		for _, tc := range s.Cases {
			key := s.Name + "::" + tc.Name
			switch {
			case tc.Failure != nil || tc.Error != nil:
				res[key] = "fail"
				failed = append(failed, key)
				if len(failed) <= 5 {
					msg := tc.Failure
					if msg == nil {
						msg = tc.Error
					}
					failTail.WriteString(key + ":\n" + tail(msg.Body+"\n"+tc.Err, 12) + "\n")
				}
			case tc.Skipped != nil:
				res[key] = "skip"
			default:
				res[key] = "pass"
				passed++
			}
		}
	}
	notRun := 0
	for id, s := range listed.Suites {
		if s.BinaryID != "" {
			id = s.BinaryID
		}
		for name, tc := range s.Testcases {
			fm := tc.FilterMatch
			if fm.Status != "matches" && fm.Reason != "ignored" && fm.Reason != "default-filter" {
				continue // excluded by an explicit filter in the contract's args
			}
			key := id + "::" + name
			if _, ok := res[key]; !ok {
				res[key] = "skip"
				notRun++
			}
		}
	}
	sort.Strings(failed)
	c.Detail = fmt.Sprintf("%d passed, %d failed, %d listed but not run", passed, len(failed), notRun)
	c.OK = runErr == nil && len(failed) == 0
	if !c.OK {
		c.Exit = exitCode(runErr)
		if len(failed) > 0 {
			c.Detail += ": " + strings.Join(firstN(failed, 8), ", ")
			c.Tail = failTail.String()
		} else {
			c.Tail = tail(string(out), 30)
		}
	}
	return c, res
}

// readList reads a coordinator list file (one entry per line, '#'
// starts a comment) from a commit.
func readList(repo, rev, file string) ([]string, error) {
	raw, err := git(repo, "show", rev+":"+file)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, l := range strings.Split(raw, "\n") {
		if i := strings.Index(l, "#"); i >= 0 {
			l = l[:i]
		}
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	return out, nil
}

// checkDeps requires every crate in the normal dependency tree of the
// named crates (all workspace members if none are named) to be listed
// in allowFile, read from the contract commit. Workspace members are
// exempt. Names are compared without versions.
func checkDeps(repo, contractSHA, wt, allowFile string, crates []string) Check {
	c := Check{Name: "deps within " + allowFile}
	allowList, err := readList(repo, contractSHA, allowFile)
	if err != nil {
		c.Detail = "allowlist not found at the contract commit: " + err.Error()
		return c
	}
	allowed := map[string]bool{}
	for _, a := range allowList {
		allowed[strings.Fields(a)[0]] = true
	}
	rsDir := filepath.Join(wt, rustWorkspace)
	meta := exec.Command("cargo", "metadata", "--format-version", "1", "--no-deps", "--locked")
	meta.Dir = rsDir
	metaOut, err := meta.Output()
	var md struct {
		Packages []struct {
			Name string `json:"name"`
		} `json:"packages"`
	}
	if err == nil {
		err = json.Unmarshal(metaOut, &md)
	}
	if err != nil {
		c.Detail = "cargo metadata: " + err.Error()
		return c
	}
	members := map[string]bool{}
	for _, p := range md.Packages {
		members[p.Name] = true
	}
	var selections [][]string
	if len(crates) == 0 {
		selections = [][]string{{"--workspace"}}
	}
	for _, cr := range crates {
		selections = append(selections, []string{"-p", cr})
	}
	bad := map[string][]string{}
	for _, sel := range selections {
		args := append(append([]string{"tree"}, sel...), "-e", "normal", "--prefix", "none", "--locked")
		cmd := exec.Command("cargo", args...)
		cmd.Dir = rsDir
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			c.Command = "cargo " + strings.Join(args, " ")
			c.Exit = exitCode(err)
			c.Detail = "cargo tree failed"
			c.Tail = tail(stderr.String(), 20)
			return c
		}
		for _, l := range strings.Split(string(out), "\n") {
			fs := strings.Fields(l)
			if len(fs) == 0 || members[fs[0]] || allowed[fs[0]] {
				continue
			}
			root := strings.Join(sel, " ")
			if !contains(bad[fs[0]], root) {
				bad[fs[0]] = append(bad[fs[0]], root)
			}
		}
	}
	if len(bad) > 0 {
		var names []string
		for n, roots := range bad {
			names = append(names, fmt.Sprintf("%s (via %s)", n, strings.Join(roots, ", ")))
		}
		sort.Strings(names)
		c.Detail = "not in allowlist: " + strings.Join(names, ", ")
		return c
	}
	c.OK = true
	c.Detail = fmt.Sprintf("%d allowed crates", len(allowed))
	return c
}

type mutantsOutcomes struct {
	Outcomes []struct {
		Scenario json.RawMessage `json:"scenario"`
		Summary  string          `json:"summary"`
	} `json:"outcomes"`
}

// runMutants runs cargo-mutants on the contract's paths (slow tier).
// caught% = caught / (caught + missed); unviable mutants are left out;
// a timeout counts as caught only if timeoutsCaught, otherwise as
// missed. A missed mutant in a file matching zeroMiss fails unless
// rs/mutants.allow (read from the contract commit) lists it, as
// cargo-mutants names it, with or without its ":line:col".
func runMutants(repo, contractSHA, wt, scratch string, mu *MutantsSpec, timeoutsCaught bool, zeroMiss []string) Check {
	c := Check{Name: "cargo mutants"}
	if msg := cargoToolMissing("mutants", "cargo install cargo-mutants --locked"); msg != "" {
		c.Detail = msg
		return c
	}
	crateDir := mu.CrateDir
	if crateDir == "" {
		crateDir = rustWorkspace
	}
	outDir := filepath.Join(scratch, "mutants")
	args := []string{"mutants", "--dir", filepath.Join(wt, filepath.FromSlash(crateDir)), "--no-shuffle", "--output", outDir}
	for _, p := range mu.Paths {
		args = append(args, "--file", strings.TrimPrefix(p, crateDir+"/"))
	}
	c.Command = "cargo " + strings.Join(args, " ")
	cmd := exec.Command("cargo", args...)
	cmd.Dir = wt
	out, runErr := cmd.CombinedOutput()
	// 0: all caught; 2: some missed; 3: some timed out.
	if code := exitCode(runErr); runErr != nil && code != 2 && code != 3 {
		c.Exit = code
		c.Detail = "cargo mutants failed"
		c.Tail = tail(string(out), 30)
		return c
	}
	raw, err := os.ReadFile(filepath.Join(outDir, "mutants.out", "outcomes.json"))
	var oc mutantsOutcomes
	if err == nil {
		err = json.Unmarshal(raw, &oc)
	}
	if err != nil {
		c.Detail = "no outcomes.json: " + err.Error()
		c.Tail = tail(string(out), 30)
		return c
	}
	var allow []string
	if a, err := readList(repo, contractSHA, rustWorkspace+"/mutants.allow"); err == nil {
		allow = a
	}
	caught, missedN := 0, 0
	var missed, zeroBad []string
	for _, o := range oc.Outcomes {
		var s struct {
			Mutant struct {
				Name string `json:"name"`
				File string `json:"file"`
			} `json:"Mutant"`
		}
		if json.Unmarshal(o.Scenario, &s) != nil || s.Mutant.Name == "" {
			if o.Summary != "Success" { // the unmutated baseline
				c.Detail = "baseline failed: " + o.Summary
				c.Tail = tail(string(out), 30)
				return c
			}
			continue
		}
		isMissed := false
		switch o.Summary {
		case "CaughtMutant":
			caught++
		case "MissedMutant":
			isMissed = true
		case "Timeout":
			if timeoutsCaught {
				caught++
			} else {
				isMissed = true
			}
		default:
			continue // Unviable
		}
		if !isMissed {
			continue
		}
		missedN++
		missed = append(missed, s.Mutant.Name+" ("+o.Summary+")")
		file := crateDir + "/" + s.Mutant.File
		short := mutantsLocRE.ReplaceAllString(s.Mutant.Name, "$1: ")
		if matchAny(zeroMiss, file) && !contains(allow, s.Mutant.Name) && !contains(allow, short) {
			zeroBad = append(zeroBad, s.Mutant.Name)
		}
	}
	total := caught + missedN
	if total == 0 {
		c.Detail = "no viable mutants for paths " + strings.Join(mu.Paths, ", ")
		return c
	}
	pct := 100 * float64(caught) / float64(total)
	minPct := 0.0
	if mu.MinCaughtPct != nil {
		minPct = *mu.MinCaughtPct
	}
	c.Detail = fmt.Sprintf("caught %d/%d (%.1f%%), min %.1f%%", caught, total, pct, minPct)
	var problems []string
	if pct < minPct {
		problems = append(problems, "below threshold")
	}
	if len(zeroBad) > 0 {
		problems = append(problems, fmt.Sprintf("%d missed in zero-miss files: %s", len(zeroBad), strings.Join(firstN(zeroBad, 8), "; ")))
	}
	if len(missed) > 0 {
		c.Tail = "missed:\n" + strings.Join(firstN(missed, 30), "\n")
	}
	if len(problems) > 0 {
		c.Detail += "; " + strings.Join(problems, "; ")
		return c
	}
	c.OK = true
	return c
}
