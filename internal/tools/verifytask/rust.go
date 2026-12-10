package main

// Checks for the Rust engine port (docs/rust-engine-plan-WIP.md 5.6):
// cargo nextest runs, Rust weakening regexes, unsafe, the dependency
// allowlist and cargo-mutants.

import (
	"bytes"
	"encoding/json"
	"errors"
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
	rsUnsafeRE   = regexp.MustCompile(`\bunsafe\s*(?:\{|\(|fn\b|impl\b|trait\b|extern\b)`)
	rsToolConfRE = regexp.MustCompile(`\b(?:retries|default-filter)\s*=`)
	// mutantsNameRE splits a cargo-mutants name or a mutants.allow
	// entry: <path>[:line[:col]]: <description>.
	mutantsNameRE  = regexp.MustCompile(`^([^:\s]+)(?::\d+)*: (.+)$`)
	unsafeNameChar = regexp.MustCompile(`[^A-Za-z0-9._-]+`)
)

// rsGap is whitespace and comments between tokens.
const rsGap = `(?:\s|//[^\n]*\n|/\*(?s:.*?)\*/)*`

// rsMutantsSkipRE matches #[mutants::skip] in any spelling (spaces or
// comments between tokens, a leading ::, an inner #![...]) and
// cfg_attr(<any condition>, mutants::skip).
var rsMutantsSkipRE = regexp.MustCompile(
	`#` + rsGap + `!?` + rsGap + `\[` + rsGap + `(?:::` + rsGap + `)?mutants` + rsGap + `::` + rsGap + `skip` + rsGap + `\]` +
		`|cfg_attr` + rsGap + `\([^\]]*?\bmutants` + rsGap + `::` + rsGap + `skip\b`)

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
	{"no new #[mutants::skip]", rsMutantsSkipRE, false},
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
// in allowFile, read from the contract commit. Only the crates listed
// as [workspace] members in rs/Cargo.toml at the base commit are
// exempt (a path crate added under rs/ joins the workspace implicitly
// and is not). Names are compared without versions. An empty tree
// fails.
func checkDeps(repo, contractSHA, baseSHA, wt, allowFile string, crates []string) Check {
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
	members, err := workspaceMembers(repo, baseSHA)
	if err != nil {
		c.Detail = "workspace members at base: " + err.Error()
		return c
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
		names, err := treeCrates(string(out))
		if err != nil {
			c.Command = "cargo " + strings.Join(args, " ")
			c.Detail = err.Error()
			return c
		}
		for _, n := range names {
			if members[n] || allowed[n] {
				continue
			}
			root := strings.Join(sel, " ")
			if !contains(bad[n], root) {
				bad[n] = append(bad[n], root)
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

// treeCrates returns the crate names in `cargo tree --prefix none`
// output; no crates at all is an error.
func treeCrates(out string) ([]string, error) {
	var names []string
	for _, l := range strings.Split(out, "\n") {
		if fs := strings.Fields(l); len(fs) > 0 {
			names = append(names, fs[0])
		}
	}
	if len(names) == 0 {
		return nil, errors.New("cargo tree printed no crates")
	}
	return names, nil
}

var (
	tomlHeaderRE = regexp.MustCompile(`^\s*\[\s*([^\]]+?)\s*\]\s*(?:#.*)?$`)
	tomlStringRE = regexp.MustCompile(`"([^"]*)"|'([^']*)'`)
)

// tomlTableKey returns the raw value of key in [table] of a TOML file,
// including a multi-line array, or "" if absent. It handles the shapes
// Cargo.toml uses, not TOML in general.
func tomlTableKey(src, table, key string) string {
	lines := strings.Split(src, "\n")
	cur := ""
	keyRE := regexp.MustCompile(`^\s*` + regexp.QuoteMeta(key) + `\s*=\s*(.*)$`)
	for i := 0; i < len(lines); i++ {
		if m := tomlHeaderRE.FindStringSubmatch(lines[i]); m != nil {
			cur = m[1]
			continue
		}
		if cur != table {
			continue
		}
		m := keyRE.FindStringSubmatch(lines[i])
		if m == nil {
			continue
		}
		val := m[1]
		if strings.HasPrefix(strings.TrimSpace(val), "[") {
			for !strings.Contains(stripTOMLComment(val), "]") && i+1 < len(lines) {
				i++
				val += "\n" + stripTOMLComment(lines[i])
			}
		}
		return val
	}
	return ""
}

func stripTOMLComment(l string) string {
	if i := strings.Index(l, "#"); i >= 0 {
		return l[:i]
	}
	return l
}

func tomlStrings(val string) []string {
	var out []string
	for _, m := range tomlStringRE.FindAllStringSubmatch(val, -1) {
		out = append(out, m[1]+m[2])
	}
	return out
}

// workspaceMembers returns the package names of the [workspace]
// members of rs/Cargo.toml at rev (member globs are matched against
// directories that hold a Cargo.toml at rev).
func workspaceMembers(repo, rev string) (map[string]bool, error) {
	root := rustWorkspace + "/Cargo.toml"
	src, err := git(repo, "show", rev+":"+root)
	if err != nil {
		return nil, err
	}
	pats := tomlStrings(tomlTableKey(src, "workspace", "members"))
	listing, err := git(repo, "ls-tree", "-r", "--name-only", rev, "--", rustWorkspace+"/")
	if err != nil {
		return nil, err
	}
	members := map[string]bool{}
	for _, f := range strings.Split(listing, "\n") {
		if !strings.HasSuffix(f, "/Cargo.toml") || f == root {
			continue
		}
		dir := strings.TrimSuffix(strings.TrimPrefix(f, rustWorkspace+"/"), "/Cargo.toml")
		if !matchAny(pats, dir) {
			continue
		}
		if names := tomlStrings(tomlTableKey(showFile(repo, rev, f), "package", "name")); len(names) > 0 {
			members[names[0]] = true
		}
	}
	return members, nil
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
// rs/mutants.allow (read from the contract commit) lists it; see
// mutantAllowed for the accepted forms.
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
		if matchAny(zeroMiss, file) && !mutantAllowed(allow, crateDir, s.Mutant.Name) {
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

// mutantAllowed reports whether a cargo-mutants name
// ("<file>:<line>:<col>: <description>", file relative to crateDir) is
// listed in mutants.allow. An entry is "<path>[:line[:col]]: <description>";
// path is relative to crateDir or to the repository (with the crateDir/
// prefix); line and column are optional and ignored, so an entry
// survives code moving within the file.
func mutantAllowed(allow []string, crateDir, name string) bool {
	m := mutantsNameRE.FindStringSubmatch(name)
	if m == nil {
		return contains(allow, name)
	}
	for _, a := range allow {
		e := mutantsNameRE.FindStringSubmatch(strings.TrimSpace(a))
		if e == nil {
			continue
		}
		if strings.TrimPrefix(e[1], crateDir+"/") == m[1] && strings.TrimSpace(e[2]) == m[2] {
			return true
		}
	}
	return false
}
