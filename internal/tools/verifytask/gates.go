package main

// Language-neutral gates for the Rust engine port: the corpus
// (counts, MANIFEST), Go-versus-Rust digest parity, planted-mutant
// canaries, fuzz smoke runs and size budgets.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

const corpusDir = "corpus"

var manifestLineRE = regexp.MustCompile(`^([0-9a-f]{64})  (\S.*)$`)

// checkCorpus runs corpus_min and the MANIFEST check on the fresh
// checkout. It returns nothing when there is no corpus at the merge
// base or at HEAD and no corpus_min.
func checkCorpus(repo, base, wt string, m *Manifest) []Check {
	var checks []Check
	keys := make([]string, 0, len(m.CorpusMin))
	for k := range m.CorpusMin {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		n := countFiles(filepath.Join(wt, corpusDir, filepath.FromSlash(strings.Trim(k, "/"))))
		c := Check{Name: "corpus_min " + k, OK: n >= m.CorpusMin[k], Detail: fmt.Sprintf("%d files (min %d)", n, m.CorpusMin[k])}
		checks = append(checks, c)
	}

	manifest := corpusDir + "/MANIFEST"
	baseManifest, baseErr := gitRaw(repo, "cat-file", "blob", base+":"+manifest)
	_, statErr := os.Stat(filepath.Join(wt, corpusDir))
	if baseErr != nil && statErr != nil {
		return checks
	}
	if matchAny(m.Owns, manifest) && !matchAny(m.Forbidden, manifest) {
		return append(checks, Check{Name: "corpus MANIFEST", OK: true, Detail: "skipped: the task owns corpus/MANIFEST"})
	}
	headManifest, headErr := os.ReadFile(filepath.Join(wt, corpusDir, "MANIFEST"))
	unchanged := Check{Name: "corpus MANIFEST unchanged from base", OK: true}
	switch {
	case baseErr != nil && headErr == nil:
		unchanged.OK, unchanged.Detail = false, "MANIFEST added"
	case baseErr == nil && headErr != nil:
		unchanged.OK, unchanged.Detail = false, "MANIFEST removed"
	case baseErr == nil && !bytes.Equal(baseManifest, headManifest):
		unchanged.OK, unchanged.Detail = false, "MANIFEST edited"
	}
	return append(checks, verifyManifest(wt), unchanged)
}

// verifyManifest requires corpus/MANIFEST to list every other file
// under corpus/ exactly once, sorted by path, with its sha256.
func verifyManifest(wt string) Check {
	c := Check{Name: "corpus MANIFEST"}
	root := filepath.Join(wt, corpusDir)
	raw, err := os.ReadFile(filepath.Join(root, "MANIFEST"))
	if err != nil {
		c.Detail = "corpus/MANIFEST missing"
		return c
	}
	var problems []string
	listed := map[string]string{}
	prev := ""
	for i, l := range strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n") {
		mm := manifestLineRE.FindStringSubmatch(l)
		if mm == nil {
			problems = append(problems, fmt.Sprintf("line %d malformed: %q", i+1, l))
			continue
		}
		p := mm[2]
		if _, dup := listed[p]; dup {
			problems = append(problems, "listed twice: "+p)
		} else if p <= prev {
			problems = append(problems, "not sorted at: "+p)
		}
		listed[p], prev = mm[1], p
	}
	actual := map[string]string{}
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		rel = filepath.ToSlash(rel)
		if rel == "MANIFEST" {
			return nil
		}
		if !d.Type().IsRegular() {
			problems = append(problems, "not a regular file: "+rel)
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			problems = append(problems, rel+": "+err.Error())
			return nil
		}
		sum := sha256.Sum256(b)
		actual[rel] = hex.EncodeToString(sum[:])
		return nil
	})
	for _, p := range sortedKeys(actual) {
		want, ok := listed[p]
		switch {
		case !ok:
			problems = append(problems, "not in MANIFEST: "+p)
		case want != actual[p]:
			problems = append(problems, "hash mismatch: "+p)
		}
	}
	for _, p := range sortedKeys(listed) {
		if _, ok := actual[p]; !ok {
			problems = append(problems, "listed but missing: "+p)
		}
	}
	if len(problems) > 0 {
		c.Detail = fmt.Sprintf("%d problems", len(problems))
		c.Tail = strings.Join(firstN(problems, 20), "\n")
		return c
	}
	c.OK = true
	c.Detail = fmt.Sprintf("%d files match", len(actual))
	return c
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func countFiles(dir string) int {
	n := 0
	_ = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			n++
		}
		return nil
	})
	return n
}

// gitRaw is git without trimming the output.
func gitRaw(dir string, args ...string) ([]byte, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	return cmd.Output()
}

// shellOut runs a shell command and returns its stdout and, on
// failure, a description including stderr.
func shellOut(dir, command string) (string, string) {
	cmd := exec.Command("sh", "-c", command)
	cmd.Dir = dir
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return string(out), fmt.Sprintf("`%s` exited %d: %s", command, exitCode(err), tail(stderr.String(), 10))
	}
	return string(out), ""
}

// digestLineRE is one digest line: <kind>/<id> <outcome> <sha256>,
// single spaces, non-empty kind and id, lower-case hex.
var digestLineRE = regexp.MustCompile(`^([^/\s]+)/(\S+) (\S+) ([0-9a-f]{64})$`)

// digestLines validates a runner's output and returns id -> line.
// Problems: a CR anywhere, a line that is not <kind>/<id> <outcome>
// <64 lower-hex>, an empty line, lines not in strictly increasing byte
// order, a repeated ID, the outcome internal, and no line for a
// requested kind. Output must end with LF unless it is empty.
func digestLines(who, out string, kinds []string) (map[string]string, []string) {
	byID := map[string]string{}
	perKind := map[string]int{}
	var problems []string
	if strings.Contains(out, "\r") {
		problems = append(problems, who+": output contains CR (LF line endings only)")
		out = strings.ReplaceAll(out, "\r", "")
	}
	if out != "" && !strings.HasSuffix(out, "\n") {
		problems = append(problems, who+": last line has no LF")
	}
	prev := ""
	for i, l := range strings.Split(strings.TrimSuffix(out, "\n"), "\n") {
		if out == "" {
			break
		}
		m := digestLineRE.FindStringSubmatch(l)
		if m == nil {
			problems = append(problems, fmt.Sprintf("%s: line %d malformed: %q", who, i+1, l))
			continue
		}
		id := m[1] + "/" + m[2]
		if _, dup := byID[id]; dup {
			problems = append(problems, fmt.Sprintf("%s: duplicate id %s", who, id))
		} else if i > 0 && l <= prev {
			problems = append(problems, fmt.Sprintf("%s: line %d not sorted: %q after %q", who, i+1, l, prev))
		}
		prev = l
		if m[3] == "internal" {
			problems = append(problems, fmt.Sprintf("%s: outcome internal: %s", who, l))
		}
		perKind[m[1]]++
		byID[id] = l
	}
	for _, k := range kinds {
		if perKind[k] == 0 {
			problems = append(problems, fmt.Sprintf("%s: no lines for kind %s", who, k))
		}
	}
	return byID, problems
}

// checkCorpusDigest runs the Go and Rust corpus runners and requires
// identical stdout, no `internal` category and at least one line per
// requested kind from each.
func checkCorpusDigest(wt string, cd *CorpusDigest) Check {
	kinds := strings.Join(cd.Kinds, ",")
	c := Check{Name: "corpus digest parity (" + kinds + ")"}
	if cd.GoCmd == "" || cd.RustCmd == "" {
		c.Detail = "corpus_digest needs go_cmd and rust_cmd"
		return c
	}
	goCmd := strings.ReplaceAll(cd.GoCmd, "{kinds}", kinds)
	rustCmd := strings.ReplaceAll(cd.RustCmd, "{kinds}", kinds)
	c.Command = goCmd + " ; " + rustCmd
	goOut, goFail := shellOut(wt, goCmd)
	rustOut, rustFail := shellOut(wt, rustCmd)
	var problems []string
	for _, f := range []string{goFail, rustFail} {
		if f != "" {
			problems = append(problems, f)
		}
	}
	goIDs, p := digestLines("go", goOut, cd.Kinds)
	problems = append(problems, p...)
	rustIDs, p := digestLines("rust", rustOut, cd.Kinds)
	problems = append(problems, p...)
	if goOut != rustOut {
		ids := map[string]string{}
		for id := range goIDs {
			ids[id] = ""
		}
		for id := range rustIDs {
			ids[id] = ""
		}
		var diffs []string
		for _, id := range sortedKeys(ids) {
			if g, r := goIDs[id], rustIDs[id]; g != r {
				diffs = append(diffs, fmt.Sprintf("go:   %s\nrust: %s", orMissing(g), orMissing(r)))
			}
		}
		if len(diffs) == 0 {
			diffs = append(diffs, "outputs differ in order, duplicates or whitespace")
		}
		problems = append(problems, fmt.Sprintf("%d cases differ", len(diffs)))
		problems = append(problems, firstN(diffs, 20)...)
	}
	if len(problems) > 0 {
		c.Detail = problems[0]
		c.Tail = strings.Join(firstN(problems, 40), "\n")
		return c
	}
	c.OK = true
	c.Detail = fmt.Sprintf("%d cases equal", len(goIDs))
	return c
}

func orMissing(s string) string {
	if s == "" {
		return "(missing)"
	}
	return s
}

// checkCanary runs the planted-mutant canary command; exit 0 means
// every named mutant was caught.
func checkCanary(wt string, cm *CanaryMutants) Check {
	names := strings.Join(cm.Names, ",")
	if cm.Cmd == "" {
		return Check{Name: "canary mutants caught: " + names, Detail: "canary_mutants needs cmd"}
	}
	c := runShell(wt, strings.ReplaceAll(cm.Cmd, "{names}", names))
	c.Name = "canary mutants caught: " + names
	return c
}

// runFuzzSmoke runs one fuzz smoke command; when it fails, files
// matching its artifact globs are copied to destDir before the
// worktree goes away. It returns the copied paths.
func runFuzzSmoke(wt, destDir string, fz FuzzSmoke) (Check, []string) {
	c := runShell(wt, fz.Cmd)
	c.Name = "fuzz smoke " + fz.Name
	if c.OK {
		return c, nil
	}
	var copied, saveErrs []string
	for _, rel := range globFiles(wt, fz.Artifacts) {
		dst := filepath.Join(destDir, filepath.FromSlash(rel))
		b, err := os.ReadFile(filepath.Join(wt, filepath.FromSlash(rel)))
		if err == nil {
			err = os.MkdirAll(filepath.Dir(dst), 0o755)
		}
		if err == nil {
			err = os.WriteFile(dst, b, 0o644)
		}
		if err != nil {
			saveErrs = append(saveErrs, fmt.Sprintf("could not save %s: %v", rel, err))
			continue
		}
		copied = append(copied, dst)
	}
	c.Detail = strings.Join(append([]string{fmt.Sprintf("%d failing inputs saved to %s", len(copied), destDir)}, saveErrs...), "; ")
	return c, copied
}

// globFiles returns the regular files under root (slash paths relative
// to root) matching any glob. Each glob is walked from its literal
// prefix; .git and target directories below that are not entered.
func globFiles(root string, globs []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, g := range globs {
		segs := strings.Split(g, "/")
		i := 0
		for i < len(segs)-1 && !strings.ContainsAny(segs[i], "*?[") {
			i++
		}
		start := filepath.Join(root, filepath.FromSlash(strings.Join(segs[:i], "/")))
		_ = filepath.WalkDir(start, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.IsDir() {
				if p != start && (d.Name() == ".git" || d.Name() == "target") {
					return filepath.SkipDir
				}
				return nil
			}
			rel, _ := filepath.Rel(root, p)
			rel = filepath.ToSlash(rel)
			if d.Type().IsRegular() && !seen[rel] && matchGlob(g, rel) {
				seen[rel] = true
				out = append(out, rel)
			}
			return nil
		})
	}
	sort.Strings(out)
	return out
}

// checkSizeBudget builds an artifact and requires its size to be at or
// under the budget. The artifact must be a regular file (not a
// directory or symlink) modified after the build started, so a
// committed or stale file cannot stand in. Artifact may hold {a,b,...}
// alternatives (e.g. lib{peng_node.so,peng_node.dylib} or
// libx.{so,dylib,dll}); exactly one expansion must exist.
func checkSizeBudget(wt string, sb SizeBudget) Check {
	name := "size budget " + sb.Name
	started := time.Now()
	if c := runShell(wt, sb.Build); !c.OK {
		c.Name = name
		c.Detail = "build failed"
		return c
	}
	var found []string
	for _, cand := range expandBraces(sb.Artifact) {
		if _, err := os.Lstat(filepath.Join(wt, filepath.FromSlash(cand))); err == nil {
			found = append(found, cand)
		}
	}
	switch len(found) {
	case 0:
		return Check{Name: name, Detail: "artifact missing: " + sb.Artifact}
	case 1:
	default:
		return Check{Name: name, Detail: "ambiguous artifact, several exist: " + strings.Join(found, ", ")}
	}
	art := found[0]
	fi, err := os.Lstat(filepath.Join(wt, filepath.FromSlash(art)))
	if err != nil {
		return Check{Name: name, Detail: err.Error()}
	}
	if !fi.Mode().IsRegular() {
		return Check{Name: name, Detail: fmt.Sprintf("%s is not a regular file (%s)", art, fi.Mode().Type())}
	}
	if !fi.ModTime().After(started) {
		return Check{Name: name, Detail: fmt.Sprintf("%s was not written by the build (modified %s, build started %s)",
			art, fi.ModTime().Format(time.RFC3339Nano), started.Format(time.RFC3339Nano))}
	}
	return Check{Name: name, OK: fi.Size() <= sb.MaxBytes, Detail: fmt.Sprintf("%s: %d bytes (max %d)", art, fi.Size(), sb.MaxBytes)}
}

// expandBraces expands every {a,b,...} group (no nesting).
func expandBraces(s string) []string {
	i := strings.IndexByte(s, '{')
	j := strings.IndexByte(s, '}')
	if i < 0 || j < i {
		return []string{s}
	}
	var out []string
	for _, alt := range strings.Split(s[i+1:j], ",") {
		for _, rest := range expandBraces(s[j+1:]) {
			out = append(out, s[:i]+alt+rest)
		}
	}
	return out
}
