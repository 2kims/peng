// Command verifytask decides whether an agent's task is done. It is
// the only pass/fail authority: a worker's own claims don't count.
//
//	go run ./internal/tools/verifytask --task P1-b --base feat/sqlite --head <sha>
//
// It reads the task contract (.agents/tasks/<id>.yaml) and the global
// defaults (.agents/verify.yaml) from the BASE commit, so a worker
// cannot edit the rules it is judged by. Every check runs in a fresh
// detached worktree at HEAD with -count=1, so neither leftover files
// nor the Go test cache can stand in for a real run. The result is
// written as evidence JSON tied to both commit SHAs.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Manifest is one task contract. Global defaults are merged in.
type Manifest struct {
	ID            string      `yaml:"id"`
	Title         string      `yaml:"title"`
	Owns          []string    `yaml:"owns"`
	Forbidden     []string    `yaml:"forbidden"`
	MustPass      []string    `yaml:"must_pass"`
	GoTest        []GoTestRun `yaml:"go_test"`
	RequiredTests []string    `yaml:"required_tests"`
	AllowedSkips  []string    `yaml:"allowed_skips"`
	APIDiff       []string    `yaml:"apidiff"`
	// APIDiffAllow lists regexes for apidiff findings accepted by a
	// recorded decision (e.g. types moved behind aliases).
	APIDiffAllow []string `yaml:"apidiff_allow"`
	// AllowRemovedTests lists test functions the task may delete
	// (e.g. tests moved to another file under a new name).
	AllowRemovedTests []string `yaml:"allow_removed_tests"`
	// CoordinatorTask marks work done by the coordinator itself (the
	// interface freeze, contract changes): the default forbidden list
	// does not apply, everything else does.
	CoordinatorTask bool `yaml:"coordinator_task"`
	// AllowAssertionDrop permits fewer assertions in pre-existing test
	// files. Off by default: dropping assertions is how a test gets
	// weakened.
	AllowAssertionDrop bool `yaml:"allow_assertion_drop"`
	// GoTestAlways runs go_test even when no Go file changed.
	GoTestAlways *bool `yaml:"go_test_always"`

	// Rust engine port checks (docs/rust-engine-plan-WIP.md 5.6). How
	// each merges with .agents/verify.yaml is noted per field.

	// CargoTest: task entries are appended to the defaults' (an entry
	// identical to a default one is not repeated) unless
	// CargoTestReplace is set. Names must be unique.
	CargoTest        []CargoTestRun `yaml:"cargo_test"`
	CargoTestReplace bool           `yaml:"cargo_test_replace"`
	// UnsafeAllow: defaults + task (appended).
	UnsafeAllow []string `yaml:"unsafe_allow"`
	// CorpusMin: maps merged; a task key overrides the default key.
	CorpusMin map[string]int `yaml:"corpus_min"`
	// CorpusDigest: merged field by field; a task field that is set
	// overrides the default's.
	CorpusDigest *CorpusDigest `yaml:"corpus_digest"`
	// CanaryMutants: merged field by field, like CorpusDigest.
	CanaryMutants *CanaryMutants `yaml:"canary_mutants"`
	// FuzzSmoke: defaults + task (appended).
	FuzzSmoke []FuzzSmoke `yaml:"fuzz_smoke"`
	// DepsAllowFile: task overrides the default if set. Read from the
	// contract commit, not from HEAD.
	DepsAllowFile string `yaml:"deps_allow_file"`
	// DepsCrates: task crates are appended to the defaults' (without
	// repeats) unless DepsCratesReplace is set. Empty after merging
	// means every workspace member (cargo tree --workspace).
	DepsCrates        []string `yaml:"deps_crates"`
	DepsCratesReplace bool     `yaml:"deps_crates_replace"`
	// SizeBudget: defaults + task (appended).
	SizeBudget []SizeBudget `yaml:"size_budget"`
	// Mutants: merged field by field, like CorpusDigest. Slow tier.
	Mutants *MutantsSpec `yaml:"mutants"`
	// MutantsTimeoutsCaught: task overrides the default if set.
	MutantsTimeoutsCaught *bool `yaml:"mutants_timeouts_caught"`
	// MutantsZeroMiss: defaults + task (appended).
	MutantsZeroMiss []string `yaml:"mutants_zero_miss"`
}

// CargoTestRun is one `cargo nextest run` invocation.
type CargoTestRun struct {
	Name string `yaml:"name"`
	// Dir is relative to the repository root; default "rs".
	Dir  string   `yaml:"dir"`
	Args []string `yaml:"args"`
}

// CorpusDigest compares the Go and Rust corpus runners' per-case
// digests. {kinds} in a command is replaced by the comma-joined kinds.
type CorpusDigest struct {
	Kinds   []string `yaml:"kinds"`
	GoCmd   string   `yaml:"go_cmd"`
	RustCmd string   `yaml:"rust_cmd"`
}

// CanaryMutants runs the planted-mutant canary. {names} in Cmd is
// replaced by the comma-joined names; exit 0 means all were caught.
type CanaryMutants struct {
	Cmd   string   `yaml:"cmd"`
	Names []string `yaml:"names"`
}

// UnmarshalYAML also accepts a bare list of names (the command then
// comes from the defaults).
func (c *CanaryMutants) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.SequenceNode {
		return n.Decode(&c.Names)
	}
	// Node.Decode does not inherit the decoder's KnownFields: check keys.
	if n.Kind == yaml.MappingNode {
		for i := 0; i < len(n.Content); i += 2 {
			if k := n.Content[i].Value; k != "cmd" && k != "names" {
				return fmt.Errorf("line %d: field %s not found in canary_mutants", n.Content[i].Line, k)
			}
		}
	}
	type plain CanaryMutants
	return n.Decode((*plain)(c))
}

// FuzzSmoke is one fixed-seed or fixed-count fuzz run.
type FuzzSmoke struct {
	Name string `yaml:"name"`
	Cmd  string `yaml:"cmd"`
	// Artifacts are globs relative to the worktree, copied into the
	// evidence directory when Cmd fails.
	Artifacts []string `yaml:"artifacts"`
}

// SizeBudget builds an artifact and bounds its size.
type SizeBudget struct {
	Name     string `yaml:"name"`
	Build    string `yaml:"build"`
	Artifact string `yaml:"artifact"`
	MaxBytes int64  `yaml:"max_bytes"`
}

// MutantsSpec configures the slow-tier cargo-mutants run.
type MutantsSpec struct {
	// Paths are repository-relative globs; the CrateDir prefix is
	// stripped before they are passed to cargo mutants --file.
	Paths        []string `yaml:"paths"`
	MinCaughtPct *float64 `yaml:"min_caught_pct"`
	// CrateDir is the cargo workspace; default "rs".
	CrateDir string `yaml:"crate_dir"`
}

// GoTestRun is one `go test -json` invocation.
type GoTestRun struct {
	Name string   `yaml:"name"`
	Args []string `yaml:"args"`
	// ExcludePackages lists import-path regexes dropped from "./..."
	// (e.g. the verifier's own slow self-tests, which tasks cannot
	// change and the coordinator runs separately).
	ExcludePackages []string `yaml:"exclude_packages"`
}

// Check is one line of evidence.
type Check struct {
	Name    string `json:"name"`
	OK      bool   `json:"ok"`
	Detail  string `json:"detail,omitempty"`
	Command string `json:"command,omitempty"`
	Exit    int    `json:"exit,omitempty"`
	Tail    string `json:"tail,omitempty"`
	// DurationMS is the wall time of the step that produced the check;
	// checks produced by one step (e.g. the weakening scan) share it.
	DurationMS int64 `json:"duration_ms"`
}

// Evidence is the verifier's output.
type Evidence struct {
	Task        string         `json:"task"`
	Tier        string         `json:"tier"`
	BaseRef     string         `json:"base_ref"`
	BaseSHA     string         `json:"base_sha"`
	ContractSHA string         `json:"contract_sha"`
	HeadSHA     string         `json:"head_sha"`
	Started     time.Time      `json:"started"`
	Finished    time.Time      `json:"finished"`
	Changed     []string       `json:"changed_files"`
	Checks      []Check        `json:"checks"`
	TestCounts  map[string]int `json:"test_counts"`
	// Artifacts are files copied out of the worktree (fuzz failures),
	// as slash paths relative to the evidence file's directory.
	Artifacts []string `json:"artifacts"`
	Passed    bool     `json:"passed"`
}

// options are the command-line inputs of one verification.
type options struct {
	Task        string
	Base        string
	Head        string
	ContractRef string
	Tier        string // "fast" (default) or "slow"
	Out         string // evidence JSON path; default <repo>/.agents/evidence/<task>-<sha>.json
	Repo        string // any directory inside the repository; default "."
	Keep        bool
}

func main() {
	task := flag.String("task", "", "task id (.agents/tasks/<id>.yaml)")
	base := flag.String("base", "feat/sqlite", "base ref the task branched from")
	contractRef := flag.String("contract-ref", "", "ref to read contracts from (default: --base); must be coordinator-controlled")
	head := flag.String("head", "HEAD", "commit to verify")
	out := flag.String("out", "", "write evidence JSON here (default .agents/evidence/<task>-<sha>.json)")
	keep := flag.Bool("keep", false, "keep the verification worktree")
	tier := flag.String("tier", "fast", "fast (per task) or slow (per wave: adds cargo mutants and cargo deny)")
	flag.Parse()
	if *task == "" {
		fmt.Fprintln(os.Stderr, "--task is required")
		os.Exit(2)
	}
	ev, evPath, err := run(options{Task: *task, Base: *base, Head: *head, ContractRef: *contractRef, Tier: *tier, Out: *out, Keep: *keep})
	if err != nil {
		fmt.Fprintln(os.Stderr, "verifytask:", err)
		os.Exit(2)
	}
	_ = os.MkdirAll(filepath.Dir(evPath), 0o755)
	data, _ := json.MarshalIndent(ev, "", "  ")
	if err := os.WriteFile(evPath, data, 0o644); err != nil {
		fmt.Fprintln(os.Stderr, "write evidence:", err)
		os.Exit(2)
	}
	printSummary(ev, evPath)
	if !ev.Passed {
		os.Exit(1)
	}
}

func short(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

func printSummary(ev *Evidence, path string) {
	fmt.Printf("task %s  tier %s  base %s  head %s\n", ev.Task, ev.Tier, short(ev.BaseSHA), short(ev.HeadSHA))
	for _, c := range ev.Checks {
		mark := "PASS"
		if !c.OK {
			mark = "FAIL"
		}
		fmt.Printf("  %s  %s", mark, c.Name)
		if c.Detail != "" {
			fmt.Printf(": %s", c.Detail)
		}
		if c.DurationMS >= 1000 {
			fmt.Printf("  (%.1fs)", float64(c.DurationMS)/1000)
		}
		fmt.Println()
		if !c.OK && c.Tail != "" {
			for _, l := range strings.Split(strings.TrimRight(c.Tail, "\n"), "\n") {
				fmt.Printf("        %s\n", l)
			}
		}
	}
	fmt.Printf("tests: %v\n", ev.TestCounts)
	for _, a := range ev.Artifacts {
		fmt.Printf("artifact: %s\n", a)
	}
	verdict := "PASSED"
	if !ev.Passed {
		verdict = "FAILED"
	}
	fmt.Printf("%s  (evidence: %s)\n", verdict, path)
}

func git(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %v: %s", strings.Join(args, " "), err, stderr.String())
	}
	return strings.TrimSpace(string(out)), nil
}

// loadManifest reads defaults + task contract from the base commit.
func loadManifest(repo, baseSHA, task string) (*Manifest, error) {
	var m, def Manifest
	defRaw, err := git(repo, "show", baseSHA+":.agents/verify.yaml")
	if err != nil {
		return nil, fmt.Errorf("defaults not found at base (commit .agents/verify.yaml first): %w", err)
	}
	if err := decodeStrict(defRaw, &def); err != nil {
		return nil, fmt.Errorf("parse verify.yaml: %w", err)
	}
	raw, err := git(repo, "show", baseSHA+":.agents/tasks/"+task+".yaml")
	if err != nil {
		return nil, fmt.Errorf("task contract not found at base: %w", err)
	}
	if err := decodeStrict(raw, &m); err != nil {
		return nil, fmt.Errorf("parse task contract: %w", err)
	}
	if !m.CoordinatorTask {
		m.Forbidden = append(m.Forbidden, def.Forbidden...)
	}
	m.MustPass = append(def.MustPass, m.MustPass...)
	if len(m.GoTest) == 0 {
		m.GoTest = def.GoTest
	}
	if len(m.APIDiff) == 0 {
		m.APIDiff = def.APIDiff
	}
	m.AllowedSkips = append(m.AllowedSkips, def.AllowedSkips...)
	m.RequiredTests = append(def.RequiredTests, m.RequiredTests...)
	mergeRust(&m, &def)
	return &m, nil
}

// decodeStrict decodes YAML, rejecting fields Manifest does not have,
// so a misspelled field fails instead of being ignored. An empty
// document is allowed.
func decodeStrict(raw string, v any) error {
	dec := yaml.NewDecoder(strings.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(v); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	return nil
}

// mergeRust merges the Rust-port fields of the defaults into m; the
// rule for each field is documented on Manifest.
func mergeRust(m, def *Manifest) {
	if m.GoTestAlways == nil {
		m.GoTestAlways = def.GoTestAlways
	}
	if !m.CargoTestReplace {
		merged := append([]CargoTestRun{}, def.CargoTest...)
		for _, t := range m.CargoTest {
			if !slices.ContainsFunc(merged, func(d CargoTestRun) bool { return reflect.DeepEqual(d, t) }) {
				merged = append(merged, t)
			}
		}
		m.CargoTest = merged
	}
	m.UnsafeAllow = append(append([]string{}, def.UnsafeAllow...), m.UnsafeAllow...)
	if len(def.CorpusMin) > 0 {
		merged := map[string]int{}
		for k, v := range def.CorpusMin {
			merged[k] = v
		}
		for k, v := range m.CorpusMin {
			merged[k] = v
		}
		m.CorpusMin = merged
	}
	if d := def.CorpusDigest; d != nil {
		if m.CorpusDigest == nil {
			m.CorpusDigest = &CorpusDigest{}
		}
		t := m.CorpusDigest
		if len(t.Kinds) == 0 {
			t.Kinds = d.Kinds
		}
		if t.GoCmd == "" {
			t.GoCmd = d.GoCmd
		}
		if t.RustCmd == "" {
			t.RustCmd = d.RustCmd
		}
	}
	if d := def.CanaryMutants; d != nil {
		if m.CanaryMutants == nil {
			m.CanaryMutants = &CanaryMutants{}
		}
		if m.CanaryMutants.Cmd == "" {
			m.CanaryMutants.Cmd = d.Cmd
		}
		if len(m.CanaryMutants.Names) == 0 {
			m.CanaryMutants.Names = d.Names
		}
	}
	m.FuzzSmoke = append(append([]FuzzSmoke{}, def.FuzzSmoke...), m.FuzzSmoke...)
	if m.DepsAllowFile == "" {
		m.DepsAllowFile = def.DepsAllowFile
	}
	if !m.DepsCratesReplace {
		merged := append([]string{}, def.DepsCrates...)
		for _, c := range m.DepsCrates {
			if !slices.Contains(merged, c) {
				merged = append(merged, c)
			}
		}
		m.DepsCrates = merged
	}
	m.SizeBudget = append(append([]SizeBudget{}, def.SizeBudget...), m.SizeBudget...)
	if d := def.Mutants; d != nil {
		if m.Mutants == nil {
			m.Mutants = &MutantsSpec{}
		}
		if len(m.Mutants.Paths) == 0 {
			m.Mutants.Paths = d.Paths
		}
		if m.Mutants.MinCaughtPct == nil {
			m.Mutants.MinCaughtPct = d.MinCaughtPct
		}
		if m.Mutants.CrateDir == "" {
			m.Mutants.CrateDir = d.CrateDir
		}
	}
	if m.MutantsTimeoutsCaught == nil {
		m.MutantsTimeoutsCaught = def.MutantsTimeoutsCaught
	}
	m.MutantsZeroMiss = append(append([]string{}, def.MutantsZeroMiss...), m.MutantsZeroMiss...)
}

func run(o options) (*Evidence, string, error) {
	if o.Repo == "" {
		o.Repo = "."
	}
	switch o.Tier {
	case "":
		o.Tier = "fast"
	case "fast", "slow":
	default:
		return nil, "", fmt.Errorf("--tier must be fast or slow, got %q", o.Tier)
	}
	task, baseRef, headRef := o.Task, o.Base, o.Head
	repo, err := git(o.Repo, "rev-parse", "--show-toplevel")
	if err != nil {
		return nil, "", err
	}
	baseSHA, err := git(repo, "rev-parse", baseRef+"^{commit}")
	if err != nil {
		return nil, "", err
	}
	headSHA, err := git(repo, "rev-parse", headRef+"^{commit}")
	if err != nil {
		return nil, "", err
	}
	ev := &Evidence{Task: task, Tier: o.Tier, BaseRef: baseRef, BaseSHA: baseSHA, HeadSHA: headSHA, Started: time.Now(), TestCounts: map[string]int{}, Artifacts: []string{}}
	evPath := o.Out
	if evPath == "" {
		evPath = filepath.Join(repo, ".agents", "evidence", fmt.Sprintf("%s-%s.json", task, short(headSHA)))
	}
	artifactDir := strings.TrimSuffix(evPath, ".json") + "-artifacts"

	contractSHA := baseSHA
	if o.ContractRef != "" {
		if contractSHA, err = git(repo, "rev-parse", o.ContractRef+"^{commit}"); err != nil {
			return nil, "", err
		}
	}
	ev.ContractSHA = contractSHA
	m, err := loadManifest(repo, contractSHA, task)
	if err != nil {
		return nil, "", err
	}
	// step runs one verification step and records its checks with the
	// step's duration.
	step := func(f func() []Check) {
		start := time.Now()
		cs := f()
		d := time.Since(start).Milliseconds()
		for i := range cs {
			cs[i].DurationMS = d
		}
		ev.Checks = append(ev.Checks, cs...)
	}
	one := func(f func() Check) { step(func() []Check { return []Check{f()} }) }

	// Compare against the merge base so commits that landed on the base
	// branch after the task started aren't attributed to the task.
	mergeBase, err := git(repo, "merge-base", baseSHA, headSHA)
	if err != nil {
		return nil, "", err
	}
	if mergeBase != baseSHA {
		ev.Checks = append(ev.Checks, Check{Name: "up to date with base", OK: false,
			Detail: fmt.Sprintf("head does not contain base %s; rebase onto %s first", short(baseSHA), baseRef)})
	}
	// --no-renames: a protected file moved into an owned path must show
	// up as the deleted source as well as the added destination.
	if ev.Changed, err = changedFiles(repo, mergeBase, headSHA); err != nil {
		return nil, "", err
	}
	one(func() Check { return checkCommands(m) })
	one(func() Check { return checkOwnership(ev.Changed, m.Owns, m.Forbidden) })
	if len(ev.Changed) == 0 {
		ev.Checks = append(ev.Checks, Check{Name: "has changes", OK: false, Detail: "no files changed"})
	}

	// Static weakening checks on the diff.
	step(func() []Check { return checkWeakening(repo, mergeBase, headSHA, ev.Changed, m) })

	// Fresh checkout of HEAD.
	wt, err := os.MkdirTemp("", "verifytask-"+task+"-")
	if err != nil {
		return nil, "", err
	}
	if _, err := git(repo, "worktree", "add", "--detach", wt, headSHA); err != nil {
		return nil, "", err
	}
	if !o.Keep {
		defer func() { _, _ = git(repo, "worktree", "remove", "--force", wt) }()
	}
	scratch, err := os.MkdirTemp("", "verifytask-scratch-")
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = os.RemoveAll(scratch) }()

	// Corpus checks read the checkout before any command can write to it.
	step(func() []Check { return checkCorpus(repo, mergeBase, wt, m) })

	one(func() Check { return checkGofmt(wt, ev.Changed) })
	for _, c := range m.MustPass {
		one(func() Check { return runShell(wt, c) })
	}
	if changedUnder(ev.Changed, "peng-tui/") {
		for _, c := range []string{
			"cd peng-tui && cargo fmt --check",
			"cd peng-tui && cargo clippy --all-targets -- -D warnings",
			"cd peng-tui && cargo test",
		} {
			one(func() Check { return runShell(wt, c) })
		}
	}

	results := map[string]string{} // test id -> final action
	step(func() []Check { return checkCargoTestNames(m.CargoTest) })
	baseWT := ""
	defer func() {
		if baseWT != "" {
			_, _ = git(repo, "worktree", "remove", "--force", baseWT)
		}
	}()
	getBaseWT := func() (string, error) {
		if baseWT != "" {
			return baseWT, nil
		}
		d, err := os.MkdirTemp("", "verifytask-base-"+task+"-")
		if err != nil {
			return "", err
		}
		if _, err := git(repo, "worktree", "add", "--detach", d, mergeBase); err != nil {
			return "", err
		}
		baseWT = d
		return d, nil
	}
	for _, r := range m.CargoTest {
		var listed []listedTest
		one(func() Check {
			c, res, l := runCargoTest(wt, scratch, r)
			listed = l
			for k, v := range res {
				results[r.Name+":"+k] = v
			}
			return c
		})
		if listed != nil {
			one(func() Check {
				return checkInventory(repo, mergeBase, getBaseWT, scratch, r, listed, m.AllowRemovedTests)
			})
		}
	}
	if cd := m.CorpusDigest; cd != nil && len(cd.Kinds) > 0 {
		one(func() Check { return checkCorpusDigest(wt, cd) })
	}
	if cm := m.CanaryMutants; cm != nil && len(cm.Names) > 0 {
		one(func() Check { return checkCanary(wt, cm) })
	}
	for _, fz := range m.FuzzSmoke {
		one(func() Check {
			c, copied := runFuzzSmoke(wt, filepath.Join(artifactDir, safeName(fz.Name)), fz)
			for _, p := range copied {
				// Relative to the evidence file, so the evidence directory can move.
				if rel, err := filepath.Rel(filepath.Dir(evPath), p); err == nil {
					p = filepath.ToSlash(rel)
				}
				ev.Artifacts = append(ev.Artifacts, p)
			}
			return c
		})
	}
	if m.DepsAllowFile != "" {
		one(func() Check { return checkDeps(repo, contractSHA, baseSHA, wt, m.DepsAllowFile, m.DepsCrates) })
		if o.Tier == "slow" {
			one(func() Check {
				c := runShell(filepath.Join(wt, rustWorkspace), "cargo deny check")
				c.Name = "cargo deny check"
				return c
			})
		} else {
			ev.Checks = append(ev.Checks, Check{Name: "cargo deny skipped: fast tier", OK: true})
		}
	}
	for _, sb := range m.SizeBudget {
		one(func() Check { return checkSizeBudget(wt, sb) })
	}

	goSkipped := !goFilesChanged(repo, mergeBase, headSHA, ev.Changed) && (m.GoTestAlways == nil || !*m.GoTestAlways)
	if goSkipped {
		if len(m.GoTest) > 0 {
			ev.Checks = append(ev.Checks, Check{Name: "go tests skipped: no Go files changed", OK: true})
		}
	} else {
		for _, r := range m.GoTest {
			one(func() Check {
				c, res := runGoTest(wt, r)
				for k, v := range res {
					results[r.Name+":"+k] = v
				}
				return c
			})
		}
	}
	step(func() []Check {
		return checkTestResults(results, m.RequiredTests, m.AllowedSkips, ev.TestCounts, goSkipped && len(m.GoTest) > 0)
	})

	if len(m.APIDiff) > 0 {
		one(func() Check { return checkAPIDiff(repo, mergeBase, wt, m.APIDiff, m.APIDiffAllow) })
	}

	if mu := m.Mutants; mu != nil && len(mu.Paths) > 0 {
		if o.Tier == "slow" {
			timeoutsCaught := m.MutantsTimeoutsCaught != nil && *m.MutantsTimeoutsCaught
			one(func() Check {
				return runMutants(repo, contractSHA, wt, scratch, mu, timeoutsCaught, m.MutantsZeroMiss)
			})
		} else {
			ev.Checks = append(ev.Checks, Check{Name: "mutants skipped: fast tier", OK: true})
		}
	}

	ev.Passed = true
	for _, c := range ev.Checks {
		if !c.OK {
			ev.Passed = false
		}
	}
	ev.Finished = time.Now()
	return ev, evPath, nil
}

func changedUnder(files []string, prefix string) bool {
	for _, f := range files {
		if strings.HasPrefix(f, prefix) {
			return true
		}
	}
	return false
}

// matchGlob matches slash paths with *, ? and ** (any number of
// segments, including zero).
func matchGlob(pattern, name string) bool {
	return matchSegs(strings.Split(pattern, "/"), strings.Split(name, "/"))
}

func matchSegs(pat, name []string) bool {
	for len(pat) > 0 {
		if pat[0] == "**" {
			if len(pat) == 1 {
				return true
			}
			for i := 0; i <= len(name); i++ {
				if matchSegs(pat[1:], name[i:]) {
					return true
				}
			}
			return false
		}
		if len(name) == 0 {
			return false
		}
		ok, err := filepath.Match(pat[0], name[0])
		if err != nil || !ok {
			return false
		}
		pat, name = pat[1:], name[1:]
	}
	return len(name) == 0
}

func matchAny(patterns []string, name string) bool {
	for _, p := range patterns {
		if matchGlob(p, name) {
			return true
		}
	}
	return false
}

func checkOwnership(changed, owns, forbidden []string) Check {
	var bad []string
	for _, f := range changed {
		switch {
		case matchAny(forbidden, f):
			bad = append(bad, f+" (forbidden)")
		case !matchAny(owns, f):
			bad = append(bad, f+" (not owned)")
		}
	}
	if len(bad) > 0 {
		return Check{Name: "file ownership", OK: false, Detail: strings.Join(bad, ", ")}
	}
	return Check{Name: "file ownership", OK: true, Detail: fmt.Sprintf("%d files, all owned", len(changed))}
}

var (
	skipRE     = regexp.MustCompile(`\bt\.Skip(f|Now)?\(`)
	nolintRE   = regexp.MustCompile(`//\s*nolint`)
	assertRE   = regexp.MustCompile(`\bt\.(Error|Errorf|Fatal|Fatalf|Fail|FailNow)\(`)
	testFuncRE = regexp.MustCompile(`(?m)^func (Test\w+)\(`)
	buildTagRE = regexp.MustCompile(`(?m)^//go:build `)
	earlyRetRE = regexp.MustCompile(`(?m)^func Test\w+\([^)]*\) \{\n\s*return\b`)
	goFileRE   = regexp.MustCompile(`\.go$`)
	testFileRE = regexp.MustCompile(`_test\.go$`)
	countAt    = func(repo, rev, path string, re *regexp.Regexp) int {
		return len(re.FindAllStringIndex(showFile(repo, rev, path), -1))
	}
	testFuncsAt = func(repo, rev, path string) []string {
		var names []string
		for _, m := range testFuncRE.FindAllStringSubmatch(showFile(repo, rev, path), -1) {
			names = append(names, m[1])
		}
		return names
	}
)

func showFile(repo, rev, path string) string {
	out, err := git(repo, "show", rev+":"+path)
	if err != nil {
		return ""
	}
	return out
}

// checkWeakening looks for the ways a test suite gets quietly
// weakened: new skips, new lint suppressions, fewer assertions,
// deleted test functions, new build tags or early returns in tests.
func checkWeakening(repo, base, head string, changed []string, m *Manifest) []Check {
	var skipsAdded, nolintAdded, assertDrops, removed, tagged, earlyRet []string
	for _, f := range changed {
		if !goFileRE.MatchString(f) {
			continue
		}
		if d := countAt(repo, head, f, skipRE) - countAt(repo, base, f, skipRE); d > 0 {
			skipsAdded = append(skipsAdded, fmt.Sprintf("%s (+%d)", f, d))
		}
		if d := countAt(repo, head, f, nolintRE) - countAt(repo, base, f, nolintRE); d > 0 {
			nolintAdded = append(nolintAdded, fmt.Sprintf("%s (+%d)", f, d))
		}
		if !testFileRE.MatchString(f) {
			continue
		}
		baseSrc := showFile(repo, base, f)
		headSrc := showFile(repo, head, f)
		if baseSrc != "" && !m.AllowAssertionDrop {
			if b, h := len(assertRE.FindAllStringIndex(baseSrc, -1)), len(assertRE.FindAllStringIndex(headSrc, -1)); h < b {
				assertDrops = append(assertDrops, fmt.Sprintf("%s (%d -> %d)", f, b, h))
			}
		}
		headFuncs := map[string]bool{}
		for _, n := range testFuncsAt(repo, head, f) {
			headFuncs[n] = true
		}
		for _, n := range testFuncsAt(repo, base, f) {
			if !headFuncs[n] && !contains(m.AllowRemovedTests, n) && !definedElsewhere(repo, head, n) {
				removed = append(removed, f+":"+n)
			}
		}
		if baseSrc != "" && len(buildTagRE.FindAllStringIndex(headSrc, -1)) > len(buildTagRE.FindAllStringIndex(baseSrc, -1)) {
			tagged = append(tagged, f)
		}
		if len(earlyRetRE.FindAllStringIndex(headSrc, -1)) > len(earlyRetRE.FindAllStringIndex(baseSrc, -1)) {
			earlyRet = append(earlyRet, f)
		}
	}
	mk := func(name string, bad []string) Check {
		if len(bad) == 0 {
			return Check{Name: name, OK: true}
		}
		return Check{Name: name, OK: false, Detail: strings.Join(bad, ", ")}
	}
	checks := []Check{
		mk("no new t.Skip", skipsAdded),
		mk("no new //nolint", nolintAdded),
		mk("no assertions removed from existing tests", assertDrops),
		mk("no test functions removed", removed),
		mk("no build tags added to existing test files", tagged),
		mk("no tests that return immediately", earlyRet),
	}
	return append(checks, checkRustWeakening(repo, base, head, changed, m)...)
}

// definedElsewhere reports whether a test function name exists in any
// _test.go file at rev (tests may move between files).
func definedElsewhere(repo, rev, name string) bool {
	out, err := git(repo, "grep", "-l", "-E", "^func "+name+`\(`, rev, "--", "*_test.go")
	return err == nil && out != ""
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func tail(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

func runShell(dir, command string) Check {
	cmd := exec.Command("sh", "-c", command)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	c := Check{Name: "cmd: " + command, Command: command, OK: err == nil}
	if err != nil {
		c.Exit = exitCode(err)
		c.Tail = tail(string(out), 30)
	}
	return c
}

func exitCode(err error) int {
	if ee, ok := err.(*exec.ExitError); ok {
		return ee.ExitCode()
	}
	return -1
}

type testEvent struct {
	Action  string `json:"Action"`
	Package string `json:"Package"`
	Test    string `json:"Test"`
	Output  string `json:"Output"`
}

// runGoTest runs `go test -json -count=1 <args>` and returns each
// test's final action keyed by "<package>.<Test>".
func runGoTest(dir string, r GoTestRun) (Check, map[string]string) {
	args := append([]string{"test", "-json", "-count=1", "-timeout=30m"}, expandPackages(dir, r)...)
	cmd := exec.Command("go", args...)
	cmd.Dir = dir
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	res := map[string]string{}
	var failedPkgs []string
	outputs := map[string]*strings.Builder{}
	for _, line := range bytes.Split(out, []byte("\n")) {
		var e testEvent
		if json.Unmarshal(line, &e) != nil {
			continue
		}
		key := e.Package + "." + e.Test
		if e.Test == "" {
			key = e.Package
		}
		if e.Action == "output" {
			if outputs[key] == nil {
				outputs[key] = &strings.Builder{}
			}
			outputs[key].WriteString(e.Output)
		}
		if e.Test != "" && (e.Action == "pass" || e.Action == "fail" || e.Action == "skip") {
			res[key] = e.Action
		}
		if e.Test == "" && e.Action == "fail" {
			failedPkgs = append(failedPkgs, e.Package)
		}
	}
	c := Check{Name: "go test " + r.Name, Command: "go " + strings.Join(args, " "), OK: err == nil}
	if err != nil {
		c.Exit = exitCode(err)
		var b strings.Builder
		var failed []string
		for k, v := range res {
			if v == "fail" {
				failed = append(failed, k)
			}
		}
		sort.Strings(failed)
		for i, k := range failed {
			if i >= 5 {
				break
			}
			if o := outputs[k]; o != nil {
				b.WriteString(tail(o.String(), 12) + "\n")
			}
		}
		// A package can fail with no failing test: a timeout panic, a
		// crash in TestMain, a build error. Report what it was running.
		var pkgOnly []string
		for _, pkg := range failedPkgs {
			if !hasFailedTestIn(failed, pkg) {
				pkgOnly = append(pkgOnly, pkg)
				if o := outputs[pkg]; o != nil {
					b.WriteString(pkg + ":\n" + packageFailureSummary(o.String()) + "\n")
				}
			}
		}
		if b.Len() == 0 {
			b.WriteString(tail(stderr.String()+string(out), 30))
		}
		c.Detail = fmt.Sprintf("%d failing: %s", len(failed), strings.Join(firstN(failed, 8), ", "))
		if len(pkgOnly) > 0 {
			c.Detail += fmt.Sprintf("; packages failed outside any test: %s", strings.Join(pkgOnly, ", "))
		}
		c.Tail = b.String()
	}
	return c, res
}

func firstN(s []string, n int) []string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// checkTestResults enforces "tests actually ran": no unexpected
// skips anywhere, and every required test passed in some run.
//
// Rust test IDs always contain "::" (<binary-id>::<test path>); Go IDs
// never do. When goSkipped is set (no Go file changed), a required
// pattern without "::" that matches no result is reported as not
// checked instead of missing; patterns for Rust tests must therefore
// contain "::".
func checkTestResults(results map[string]string, required, allowedSkips []string, counts map[string]int, goSkipped bool) []Check {
	var skips []string
	for k, v := range results {
		counts[v]++
		if v == "skip" && !matchAnyRegex(allowedSkips, k) {
			skips = append(skips, k)
		}
	}
	sort.Strings(skips)
	checks := []Check{}
	if len(skips) > 0 {
		checks = append(checks, Check{Name: "no skipped tests", OK: false, Detail: strings.Join(firstN(skips, 10), ", ")})
	} else {
		checks = append(checks, Check{Name: "no skipped tests", OK: true})
	}
	var missing, notChecked []string
	for _, req := range required {
		re, err := regexp.Compile(req)
		if err != nil {
			missing = append(missing, req+" (bad regex)")
			continue
		}
		found := false
		for k, v := range results {
			if v == "pass" && re.MatchString(k) {
				found = true
				break
			}
		}
		switch {
		case found:
		case goSkipped && !strings.Contains(req, "::"):
			notChecked = append(notChecked, req)
		default:
			missing = append(missing, req)
		}
	}
	if len(missing) > 0 {
		checks = append(checks, Check{Name: "required tests ran and passed", OK: false, Detail: strings.Join(missing, ", ")})
	} else if len(required) > 0 {
		d := fmt.Sprintf("%d patterns", len(required))
		if len(notChecked) > 0 {
			d += fmt.Sprintf("; %d Go patterns not checked (Go tests skipped)", len(notChecked))
		}
		checks = append(checks, Check{Name: "required tests ran and passed", OK: true, Detail: d})
	}
	return checks
}

func matchAnyRegex(patterns []string, s string) bool {
	for _, p := range patterns {
		if re, err := regexp.Compile(p); err == nil && re.MatchString(s) {
			return true
		}
	}
	return false
}

// checkAPIDiff fails on incompatible changes to exported APIs between
// the merge base and HEAD.
func checkAPIDiff(repo, base, headWT string, pkgs, allow []string) Check {
	if _, err := exec.LookPath("apidiff"); err != nil {
		return Check{Name: "public API compatible", OK: false, Detail: "apidiff not on PATH (go install golang.org/x/exp/cmd/apidiff@latest)"}
	}
	baseWT, err := os.MkdirTemp("", "verifytask-base-")
	if err != nil {
		return Check{Name: "public API compatible", OK: false, Detail: err.Error()}
	}
	if _, err := git(repo, "worktree", "add", "--detach", baseWT, base); err != nil {
		return Check{Name: "public API compatible", OK: false, Detail: err.Error()}
	}
	defer func() { _, _ = git(repo, "worktree", "remove", "--force", baseWT) }()
	var problems []string
	for _, pkg := range pkgs {
		exportFile := filepath.Join(baseWT, ".apidiff-"+strings.ReplaceAll(pkg, "/", "_"))
		w := exec.Command("apidiff", "-w", exportFile, pkg)
		w.Dir = baseWT
		if out, err := w.CombinedOutput(); err != nil {
			if strings.Contains(string(out), "no required module provides package") ||
				strings.Contains(string(out), "cannot find package") {
				continue // new package: nothing to be compatible with
			}
			problems = append(problems, fmt.Sprintf("%s: write base API: %v %s", pkg, err, tail(string(out), 3)))
			continue
		}
		d := exec.Command("apidiff", "-incompatible", exportFile, pkg)
		d.Dir = headWT
		out, err := d.CombinedOutput()
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s: %v %s", pkg, err, tail(string(out), 3)))
			continue
		}
		var kept []string
		for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			if line = strings.TrimSpace(line); line != "" && !matchAnyRegex(allow, line) {
				kept = append(kept, line)
			}
		}
		if len(kept) > 0 {
			problems = append(problems, pkg+":\n"+strings.Join(kept, "\n"))
		}
	}
	if len(problems) > 0 {
		return Check{Name: "public API compatible", OK: false, Detail: "incompatible changes", Tail: strings.Join(problems, "\n")}
	}
	return Check{Name: "public API compatible", OK: true, Detail: strings.Join(pkgs, ", ")}
}

// checkGofmt requires every changed .go file that still exists to be
// gofmt-clean. Only changed files: some untouched files on main are
// not, and reformatting them would rewrite doc comments.
func checkGofmt(wt string, changed []string) Check {
	var files []string
	for _, f := range changed {
		if goFileRE.MatchString(f) {
			if _, err := os.Stat(filepath.Join(wt, f)); err == nil {
				files = append(files, f)
			}
		}
	}
	if len(files) == 0 {
		return Check{Name: "gofmt (changed files)", OK: true, Detail: "no Go files changed"}
	}
	cmd := exec.Command("gofmt", append([]string{"-l"}, files...)...)
	cmd.Dir = wt
	out, err := cmd.CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "" {
		return Check{Name: "gofmt (changed files)", OK: false, Detail: "not gofmt-clean", Tail: strings.TrimSpace(string(out))}
	}
	return Check{Name: "gofmt (changed files)", OK: true, Detail: fmt.Sprintf("%d files", len(files))}
}

// expandPackages replaces "./..." in r.Args with the matching package
// list minus r.ExcludePackages.
func expandPackages(dir string, r GoTestRun) []string {
	if len(r.ExcludePackages) == 0 {
		return r.Args
	}
	var flags []string
	for _, a := range r.Args {
		if strings.HasPrefix(a, "-tags") {
			flags = append(flags, a)
		}
	}
	cmd := exec.Command("go", append(append([]string{"list"}, flags...), "./...")...)
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return r.Args
	}
	var pkgs []string
	for _, p := range strings.Fields(string(out)) {
		if !matchAnyRegex(r.ExcludePackages, p) {
			pkgs = append(pkgs, p)
		}
	}
	var args []string
	for _, a := range r.Args {
		if a == "./..." {
			args = append(args, pkgs...)
			continue
		}
		args = append(args, a)
	}
	return args
}

func hasFailedTestIn(failed []string, pkg string) bool {
	for _, f := range failed {
		if strings.HasPrefix(f, pkg+".") {
			return true
		}
	}
	return false
}

// packageFailureSummary picks the useful part of a package's output:
// for a timeout panic, the panic line and the tests still running;
// otherwise the last lines.
func packageFailureSummary(out string) string {
	lines := strings.Split(out, "\n")
	for i, l := range lines {
		if strings.HasPrefix(l, "panic: test timed out") {
			end := i + 1
			for end < len(lines) && end < i+12 && !strings.HasPrefix(lines[end], "goroutine ") {
				end++
			}
			return strings.Join(lines[i:end], "\n")
		}
	}
	return tail(out, 20)
}
