package main

// cargo nextest: listing, running, reconciling the JUnit report with
// the listing, and comparing the test inventory with the base commit.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// nextestProfile is the profile verifytask adds through
// --tool-config-file.
const nextestProfile = "verifytask"

// nextestToolConfig is the verifier's nextest profile: no retries, no
// fail-fast, JUnit at junitPath (absolute, outside the worktree).
func nextestToolConfig(junitPath string) string {
	return fmt.Sprintf("[profile.verifytask]\nretries = 0\nfail-fast = false\n\n[profile.verifytask.junit]\npath = %q\n", filepath.ToSlash(junitPath))
}

// listedTest is one test case from `cargo nextest list`.
type listedTest struct {
	Binary string // nextest binary-id, e.g. peng-core or peng-core::vectors
	Name   string // test path inside the binary, e.g. validate::bom_is_whitespace
	Status string // filter-match status: matches or mismatch
	Reason string // mismatch reason: ignored, default-filter, string, expression, ...
}

// key is the display ID used in evidence and by required_tests,
// allowed_skips and allow_removed_tests: <binary-id>::<test path>.
func (t listedTest) key() string { return t.Binary + "::" + t.Name }

type nextestListJSON struct {
	Suites map[string]struct {
		BinaryID  string `json:"binary-id"`
		Testcases map[string]struct {
			FilterMatch struct {
				Status string `json:"status"`
				Reason string `json:"reason"`
			} `json:"filter-match"`
		} `json:"testcases"`
	} `json:"rust-suites"`
}

type junitReport struct {
	XMLName xml.Name `xml:"testsuites"`
	Suites  []struct {
		Name  string `xml:"name,attr"`
		Cases []struct {
			Name    string    `xml:"name,attr"`
			Failure *junitMsg `xml:"failure"`
			Error   *junitMsg `xml:"error"`
			Skipped *junitMsg `xml:"skipped"`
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

// cargoEnv is the environment for cargo nextest without any NEXTEST_*
// variable, so the caller's environment cannot change what runs (for
// example NEXTEST_NO_TESTS=pass or NEXTEST_RETRIES).
func cargoEnv() []string {
	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "NEXTEST_") {
			env = append(env, kv)
		}
	}
	return env
}

func cargoTestArgs(r CargoTestRun) (dir string, args []string) {
	dir = r.Dir
	if dir == "" {
		dir = rustWorkspace
	}
	args = append([]string{}, r.Args...)
	if !contains(args, "--locked") {
		args = append(args, "--locked")
	}
	return dir, args
}

// nextestList runs `cargo nextest list <args> --message-format json`.
func nextestList(dir string, args, common []string) ([]listedTest, string, string, error) {
	listArgs := append(append(append([]string{"nextest", "list"}, args...), "--message-format", "json"), common...)
	cmdline := "cargo " + strings.Join(listArgs, " ")
	cmd := exec.Command("cargo", listArgs...)
	cmd.Dir = dir
	cmd.Env = cargoEnv()
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	var lj nextestListJSON
	if err == nil {
		err = json.Unmarshal(out, &lj)
	}
	if err != nil {
		return nil, cmdline, tail(stderr.String()+string(out), 30), err
	}
	var tests []listedTest
	for id, s := range lj.Suites {
		if s.BinaryID != "" {
			id = s.BinaryID
		}
		for name, tc := range s.Testcases {
			tests = append(tests, listedTest{Binary: id, Name: name, Status: tc.FilterMatch.Status, Reason: tc.FilterMatch.Reason})
		}
	}
	sort.Slice(tests, func(i, j int) bool {
		if tests[i].Binary != tests[j].Binary {
			return tests[i].Binary < tests[j].Binary
		}
		return tests[i].Name < tests[j].Name
	})
	return tests, cmdline, "", nil
}

// prepareReport makes sure no file is at the JUnit path before the run,
// so a stale report cannot stand in for this one.
func prepareReport(p string) error {
	if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("cannot remove %s before the run: %w", p, err)
	}
	return nil
}

// reconciled is the JUnit report matched one-to-one with the listing.
type reconciled struct {
	res      map[string]string // display key -> pass, fail or skip
	passed   int
	failed   []string
	notRun   int
	problems []string
	failTail string
}

// reconcileJUnit matches the JUnit report with the listing. Problems
// (each fails the check): a root element other than <testsuites>, a
// duplicate test case, a case that was not listed, a listed test that
// matched the filters but is absent from the report, and two different
// (binary, test) pairs with the same display key. Tests absent from
// the report because they are #[ignore]d or outside a default-filter
// are "skip"; tests excluded by an explicit filter in the contract's
// args are not counted.
func reconcileJUnit(listed []listedTest, raw []byte) reconciled {
	r := reconciled{res: map[string]string{}}
	type pair struct{ bin, name string }
	byPair := map[pair]listedTest{}
	byKey := map[string]pair{}
	for _, t := range listed {
		p := pair{t.Binary, t.Name}
		if o, ok := byKey[t.key()]; ok && o != p {
			r.problems = append(r.problems, fmt.Sprintf("test ID collision: %s is binary %q test %q and binary %q test %q", t.key(), o.bin, o.name, p.bin, p.name))
		}
		byKey[t.key()] = p
		byPair[p] = t
	}
	dec := xml.NewDecoder(bytes.NewReader(raw))
	for {
		tok, err := dec.Token()
		if err != nil {
			r.problems = append(r.problems, "JUnit report has no root element: "+err.Error())
			return r
		}
		if se, ok := tok.(xml.StartElement); ok {
			if se.Name.Local != "testsuites" {
				r.problems = append(r.problems, fmt.Sprintf("JUnit root element is <%s>, want <testsuites>", se.Name.Local))
				return r
			}
			break
		}
	}
	var rep junitReport
	if err := xml.Unmarshal(raw, &rep); err != nil {
		r.problems = append(r.problems, "JUnit report does not parse: "+err.Error())
		return r
	}
	seen := map[pair]bool{}
	var tailB strings.Builder
	for _, s := range rep.Suites {
		for _, tc := range s.Cases {
			p := pair{s.Name, tc.Name}
			key := s.Name + "::" + tc.Name
			if seen[p] {
				r.problems = append(r.problems, "duplicate JUnit test case: "+key)
				continue
			}
			seen[p] = true
			if _, ok := byPair[p]; !ok {
				r.problems = append(r.problems, "JUnit test case not in the listing: "+key)
			}
			switch {
			case tc.Failure != nil || tc.Error != nil:
				r.res[key] = "fail"
				r.failed = append(r.failed, key)
				if len(r.failed) <= 5 {
					msg := tc.Failure
					if msg == nil {
						msg = tc.Error
					}
					tailB.WriteString(key + ":\n" + tail(msg.Body+"\n"+tc.Err, 12) + "\n")
				}
			case tc.Skipped != nil:
				r.res[key] = "skip"
			default:
				r.res[key] = "pass"
				r.passed++
			}
		}
	}
	for _, t := range listed {
		if seen[pair{t.Binary, t.Name}] {
			continue
		}
		switch {
		case t.Status == "matches":
			r.problems = append(r.problems, "listed but missing from JUnit: "+t.key())
			r.res[t.key()] = "fail"
			r.failed = append(r.failed, t.key())
		case t.Reason == "ignored" || t.Reason == "default-filter":
			r.res[t.key()] = "skip"
			r.notRun++
		}
	}
	sort.Strings(r.failed)
	r.failTail = tailB.String()
	return r
}

// runCargoTest runs `cargo nextest run` with JUnit output and returns
// each test's result keyed by display ID (listedTest.key), plus the
// listing for the inventory comparison.
func runCargoTest(wt, scratch string, r CargoTestRun) (Check, map[string]string, []listedTest) {
	c := Check{Name: "cargo test " + r.Name}
	if msg := cargoToolMissing("nextest", "cargo install cargo-nextest --locked"); msg != "" {
		c.Detail = msg
		return c, nil, nil
	}
	dir, args := cargoTestArgs(r)
	cdir := filepath.Join(wt, filepath.FromSlash(dir))
	reportDir, err := os.MkdirTemp(scratch, "junit-"+safeName(r.Name)+"-")
	if err != nil {
		c.Detail = err.Error()
		return c, nil, nil
	}
	junitPath := filepath.Join(reportDir, "junit.xml")
	cfg := filepath.Join(reportDir, "nextest.toml")
	if err := os.WriteFile(cfg, []byte(nextestToolConfig(junitPath)), 0o644); err != nil {
		c.Detail = err.Error()
		return c, nil, nil
	}
	common := []string{"--tool-config-file", "verifytask:" + cfg, "--profile", nextestProfile}

	listed, listCmd, listTail, err := nextestList(cdir, args, common)
	if err != nil {
		c.Command = listCmd
		c.Exit = exitCode(err)
		c.Detail = "cargo nextest list failed: " + err.Error()
		c.Tail = listTail
		return c, nil, nil
	}
	if err := prepareReport(junitPath); err != nil {
		c.Detail = err.Error()
		return c, nil, nil
	}
	runArgs := append(append(append([]string{"nextest", "run"}, args...), "--no-fail-fast", "--retries", "0", "--no-tests=fail"), common...)
	c.Command = "cargo " + strings.Join(runArgs, " ")
	cmd := exec.Command("cargo", runArgs...)
	cmd.Dir = cdir
	cmd.Env = cargoEnv()
	out, runErr := cmd.CombinedOutput()

	raw, err := os.ReadFile(junitPath)
	if err != nil {
		c.Exit = exitCode(runErr)
		c.Detail = "no JUnit report from cargo nextest run: " + err.Error()
		c.Tail = tail(string(out), 30)
		return c, nil, listed
	}
	rec := reconcileJUnit(listed, raw)
	c.Detail = fmt.Sprintf("%d passed, %d failed, %d listed but not run", rec.passed, len(rec.failed), rec.notRun)
	c.OK = runErr == nil && len(rec.failed) == 0 && len(rec.problems) == 0
	if !c.OK {
		c.Exit = exitCode(runErr)
		var parts []string
		if len(rec.failed) > 0 {
			parts = append(parts, "failed: "+strings.Join(firstN(rec.failed, 8), ", "))
		}
		parts = append(parts, firstN(rec.problems, 8)...)
		if len(parts) > 0 {
			c.Detail += "; " + strings.Join(parts, "; ")
		}
		c.Tail = rec.failTail
		if c.Tail == "" {
			c.Tail = tail(string(out), 30)
		}
	}
	return c, rec.res, listed
}

// checkCargoTestNames requires unique cargo_test names after merging:
// results are keyed by them.
func checkCargoTestNames(runs []CargoTestRun) []Check {
	if len(runs) == 0 {
		return nil
	}
	seen := map[string]bool{}
	var dups []string
	for _, r := range runs {
		if seen[r.Name] && !contains(dups, r.Name) {
			dups = append(dups, r.Name)
		}
		seen[r.Name] = true
	}
	if len(dups) > 0 {
		return []Check{{Name: "cargo_test names unique", Detail: "duplicate names: " + strings.Join(dups, ", ")}}
	}
	return []Check{{Name: "cargo_test names unique", OK: true}}
}

// cacheRoot is where base listings are cached: $VERIFYTASK_CACHE_DIR,
// else <user cache dir>/peng-verifytask.
func cacheRoot() (string, error) {
	if d := os.Getenv("VERIFYTASK_CACHE_DIR"); d != "" {
		return d, nil
	}
	d, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(d, "peng-verifytask"), nil
}

// baseInventory returns the display IDs `cargo nextest list` reports
// for r at baseSHA, cached by (base SHA, dir, args). A base without
// <dir>/Cargo.toml has no tests. baseWT creates the base worktree on
// first use.
func baseInventory(repo, baseSHA string, baseWT func() (string, error), scratch string, r CargoTestRun) ([]string, bool, error) {
	dir, args := cargoTestArgs(r)
	if _, err := git(repo, "cat-file", "-e", baseSHA+":"+dir+"/Cargo.toml"); err != nil {
		return nil, false, nil
	}
	h := sha256.New()
	fmt.Fprintf(h, "v1\x00%s\x00%s\x00%s", baseSHA, dir, strings.Join(args, "\x00"))
	var cachePath string
	if root, err := cacheRoot(); err == nil {
		cachePath = filepath.Join(root, "nextest-list", hex.EncodeToString(h.Sum(nil))+".json")
		if b, err := os.ReadFile(cachePath); err == nil {
			var ids []string
			if json.Unmarshal(b, &ids) == nil {
				return ids, true, nil
			}
		}
	}
	wt, err := baseWT()
	if err != nil {
		return nil, false, err
	}
	cfg := filepath.Join(scratch, "nextest-base.toml")
	if err := os.WriteFile(cfg, []byte(nextestToolConfig(filepath.Join(scratch, "junit-base.xml"))), 0o644); err != nil {
		return nil, false, err
	}
	listed, _, listTail, err := nextestList(filepath.Join(wt, filepath.FromSlash(dir)), args, []string{"--tool-config-file", "verifytask:" + cfg, "--profile", nextestProfile})
	if err != nil {
		return nil, false, fmt.Errorf("cargo nextest list at base %s: %v\n%s", short(baseSHA), err, listTail)
	}
	ids := make([]string, 0, len(listed))
	for _, t := range listed {
		ids = append(ids, t.key())
	}
	if cachePath != "" {
		if b, err := json.Marshal(ids); err == nil && os.MkdirAll(filepath.Dir(cachePath), 0o755) == nil {
			_ = os.WriteFile(cachePath, b, 0o644)
		}
	}
	return ids, false, nil
}

// removedAllowed reports whether a removed test ID is covered by
// allow_removed_tests: an entry equal to the ID, or a regex matching
// the whole ID.
func removedAllowed(allow []string, id string) bool {
	for _, a := range allow {
		if a == id {
			return true
		}
		if re, err := regexp.Compile(`^(?:` + a + `)$`); err == nil && re.MatchString(id) {
			return true
		}
	}
	return false
}

// checkInventory fails when a test listed at the base commit is not
// listed at HEAD (deleted, renamed, or compiled out with a cfg).
func checkInventory(repo, baseSHA string, baseWT func() (string, error), scratch string, r CargoTestRun, head []listedTest, allow []string) Check {
	c := Check{Name: "rust tests not removed (" + r.Name + ")"}
	baseIDs, cached, err := baseInventory(repo, baseSHA, baseWT, scratch, r)
	if err != nil {
		c.Detail = err.Error()
		return c
	}
	headIDs := map[string]bool{}
	for _, t := range head {
		headIDs[t.key()] = true
	}
	var removed []string
	for _, id := range baseIDs {
		if !headIDs[id] && !removedAllowed(allow, id) {
			removed = append(removed, id)
		}
	}
	src := "listed"
	if cached {
		src = "cached"
	}
	if len(removed) > 0 {
		c.Detail = fmt.Sprintf("%d tests at base are gone at HEAD: %s", len(removed), strings.Join(firstN(removed, 10), ", "))
		return c
	}
	c.OK = true
	c.Detail = fmt.Sprintf("%d base tests (%s) all present", len(baseIDs), src)
	return c
}
