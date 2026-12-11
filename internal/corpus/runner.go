//go:build pengoracle

package corpus

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// Outcomes of a case (corpus/README.md, "Digests").
const (
	OutcomeOK       = "ok"
	OutcomeMismatch = "mismatch"
	OutcomeInternal = "internal"
)

// CaseResult is the result of one vector case or scenario.
type CaseResult struct {
	Kind     string // vector kind, or "scenario"
	ID       string
	Outcome  string
	Hash     string   // sha256 of the canonical encoding of Results
	Results  []any    // projected results, in order
	Failures []string // why the outcome is not ok
}

// Line is the digest line: "<kind>/<id> <outcome> <sha256>".
func (r CaseResult) Line() string {
	return r.Kind + "/" + r.ID + " " + r.Outcome + " " + r.Hash
}

// Name is "<kind>/<id>".
func (r CaseResult) Name() string { return r.Kind + "/" + r.ID }

// finish computes the outcome and the hash.
func (r *CaseResult) finish(internal bool) {
	switch {
	case internal:
		r.Outcome = OutcomeInternal
	case len(r.Failures) == 0:
		r.Outcome = OutcomeOK
	default:
		r.Outcome = OutcomeMismatch
	}
	list := r.Results
	if list == nil {
		list = []any{}
	}
	enc, err := Canonical(list)
	if err != nil {
		// Engine output is decoded with UseNumber; a float in it is
		// itself a contract violation.
		r.Failures = append(r.Failures, "canonical encoding: "+err.Error())
		r.Outcome = OutcomeMismatch
		enc, _ = Canonical([]any{})
	}
	sum := sha256.Sum256(enc)
	r.Hash = hex.EncodeToString(sum[:])
}

func (r *CaseResult) fail(format string, args ...any) {
	r.Failures = append(r.Failures, fmt.Sprintf(format, args...))
}

// Lines returns the sorted digest lines of results.
func Lines(results []CaseResult) []string {
	out := make([]string, len(results))
	for i, r := range results {
		out[i] = r.Line()
	}
	sort.Strings(out)
	return out
}

// Runner runs a corpus against an engine.
type Runner struct {
	Engine *Engine
	// GOOS selects the platform cases run on and the Windows
	// projection rule; empty means runtime.GOOS.
	GOOS string
	// TempDir is where vector and case roots are created; empty means
	// the system temporary directory.
	TempDir string
}

func (r *Runner) goos() string {
	if r.GOOS != "" {
		return r.GOOS
	}
	return runtime.GOOS
}

func (r *Runner) windows() bool { return r.goos() == "windows" }

func isWindows() bool { return runtime.GOOS == "windows" }

// Selection is a parsed -kinds list: vector kinds and "scenario".
type Selection map[string]bool

// ParseKinds parses a comma-separated kinds list; empty selects all.
func ParseKinds(s string) (Selection, error) {
	sel := Selection{}
	if strings.TrimSpace(s) == "" {
		for _, k := range VectorKinds {
			sel[k] = true
		}
		sel["scenario"] = true
		return sel, nil
	}
	valid := map[string]bool{"scenario": true}
	for _, k := range VectorKinds {
		valid[k] = true
	}
	for _, k := range strings.Split(s, ",") {
		k = strings.TrimSpace(k)
		if !valid[k] {
			return nil, fmt.Errorf("unknown kind %q (want vector kinds or scenario)", k)
		}
		sel[k] = true
	}
	return sel, nil
}

// Run runs the selected kinds and returns one result per case that
// runs on this platform, plus the ids of the skipped ones.
func (r *Runner) Run(ctx context.Context, c *Corpus, sel Selection) (results []CaseResult, skipped []string, err error) {
	for _, kind := range VectorKinds {
		if !sel[kind] {
			continue
		}
		res, sk, err := r.RunVectors(ctx, c, kind)
		if err != nil {
			return nil, nil, err
		}
		results = append(results, res...)
		skipped = append(skipped, sk...)
	}
	if sel["scenario"] {
		var run []Scenario
		for _, sc := range c.Scenarios {
			if !RunsOn(sc.Platform, r.goos()) {
				skipped = append(skipped, "scenario/"+sc.ID)
				continue
			}
			run = append(run, sc)
		}
		// Scenarios are independent (each has its own case root), so
		// they run concurrently; results keep corpus order.
		out := make([]CaseResult, len(run))
		sem := make(chan struct{}, ScenarioParallelism)
		var wg sync.WaitGroup
		for i, sc := range run {
			wg.Add(1)
			sem <- struct{}{}
			go func() {
				defer wg.Done()
				defer func() { <-sem }()
				out[i] = r.RunScenario(ctx, sc)
			}()
		}
		wg.Wait()
		results = append(results, out...)
	}
	return results, skipped, nil
}

// ScenarioParallelism is how many scenarios run at once.
var ScenarioParallelism = 8

// RunVectors runs every case of one kind through one `vectors --stdio`
// process whose working directory is a fresh vector root. An error
// means the engine could not be driven.
func (r *Runner) RunVectors(ctx context.Context, c *Corpus, kind string) (results []CaseResult, skipped []string, err error) {
	root, cleanup, err := r.newRoot("vectors-" + kind)
	if err != nil {
		return nil, nil, err
	}
	defer cleanup()
	roots := Roots(root)

	var cases []VectorCase
	var requests []map[string]any
	var setupFailures [][]string
	for _, vc := range c.Vectors[kind] {
		if !RunsOn(vc.Platform, r.goos()) {
			skipped = append(skipped, kind+"/"+vc.ID)
			continue
		}
		var fails []string
		for i, st := range vc.Setup {
			if err := fileStep(root, st); err != nil {
				fails = append(fails, fmt.Sprintf("setup step %d: %v", i+1, err))
			}
		}
		req := make(map[string]any, len(vc.Request)+2)
		for k, v := range vc.Request {
			req[k] = v
		}
		req["kind"] = kind
		req["id"] = vc.ID
		cases = append(cases, vc)
		requests = append(requests, req)
		setupFailures = append(setupFailures, fails)
	}
	if len(requests) == 0 {
		return nil, skipped, nil
	}
	responses, err := r.Engine.Vectors(ctx, requests, root)
	if err != nil {
		return nil, nil, fmt.Errorf("vectors %s: %w", kind, err)
	}
	for i, vc := range cases {
		res := CaseResult{Kind: kind, ID: vc.ID}
		res.Failures = append(res.Failures, setupFailures[i]...)
		projected := Project(responses[i], roots, r.windows())
		res.Results = []any{projected}
		internal := isInternal(responses[i])
		if _, ok := vc.Expect["ok"]; !ok {
			res.fail("expect has no \"ok\" (corpus/README.md, runner rules)")
		}
		if err := SubsetMatch(ProjectExpect(vc.Expect, r.windows()), projected); err != nil {
			res.fail("%v (actual %s)", err, show(projected))
		}
		res.finish(internal)
		results = append(results, res)
	}
	return results, skipped, nil
}

// isInternal reports whether a response carries error category
// internal.
func isInternal(m map[string]any) bool {
	e, ok := m["error"].(map[string]any)
	return ok && e["category"] == "internal"
}

// newRoot creates a fresh empty directory. cleanup removes it even when
// a chmod step left parts of it unreadable.
func (r *Runner) newRoot(pattern string) (string, func(), error) {
	dir, err := os.MkdirTemp(r.TempDir, "peng-corpus-"+pattern+"-")
	if err != nil {
		return "", nil, err
	}
	cleanup := func() {
		_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			if d != nil && d.IsDir() && d.Type()&fs.ModeSymlink == 0 {
				_ = os.Chmod(p, 0o755)
			}
			return nil
		})
		_ = os.RemoveAll(dir)
	}
	return dir, cleanup, nil
}

// fileStep performs a write, delete, mkdir, symlink or chmod step with
// its path relative to root.
func fileStep(root string, st map[string]any) error {
	op, _ := st["op"].(string)
	p, _ := st["path"].(string)
	full := filepath.Join(root, filepath.FromSlash(p))
	switch op {
	case "write":
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			return err
		}
		return os.WriteFile(full, mustB64(st["body_b64"].(string)), 0o644)
	case "delete":
		return os.Remove(full)
	case "mkdir":
		return os.MkdirAll(full, 0o755)
	case "symlink":
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			return err
		}
		return os.Symlink(filepath.FromSlash(st["target"].(string)), full)
	case "chmod":
		mode, err := strconv.ParseUint(st["mode"].(string), 8, 32)
		if err != nil {
			return err
		}
		return os.Chmod(full, os.FileMode(mode))
	}
	return fmt.Errorf("op %q is not a file step", op)
}
